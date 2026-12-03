//go:build !goexperiment.jsonv2

package types

import (
	"bytes"
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var legacyTextMarshaler = reflect.TypeFor[encoding.TextMarshaler]()
var legacyJSONMarshaler = reflect.TypeFor[json.Marshaler]()

// MarshalFactJSON retains legacy JSON bytes. The legacy encoder can emit
// differently ordered members when custom map keys collide. Reject those
// instead of admitting multiple strings for one fact. Inspect the already
// encoded bytes so neither custom value nor key marshalers run again.
func MarshalFactJSON(value any) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if value == nil || !legacyMayHaveCustomKey(reflect.TypeOf(value), make(map[reflect.Type]bool)) {
		return data, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := checkLegacyFactJSON(dec, reflect.ValueOf(value), false); err != nil {
		return nil, err
	}
	return data, nil
}

func checkLegacyFactJSON(dec *json.Decoder, v reflect.Value, uncertain bool) error {
	for v.IsValid() {
		if v.Type().Implements(legacyJSONMarshaler) ||
			(v.CanAddr() && v.Addr().Type().Implements(legacyJSONMarshaler)) {
			// The custom receiver owns the whole fragment, including duplicates.
			v = reflect.Value{}
			break
		}
		if v.Kind() != reflect.Pointer && v.Kind() != reflect.Interface {
			break
		}
		v = v.Elem()
	}
	if !v.IsValid() && !uncertain {
		var opaque json.RawMessage
		return dec.Decode(&opaque)
	}
	token, err := dec.Token()
	if err != nil {
		return err
	}
	switch token {
	case json.Delim('{'):
		var names map[string]bool
		if uncertain || (v.Kind() == reflect.Map && legacyCustomKey(v.Type().Key())) {
			names = make(map[string]bool)
		}
		var fields map[string]legacyJSONField
		if v.Kind() == reflect.Struct {
			fields = legacyJSONFields(v.Type())
		}
		var ambiguousChildren bool
		if v.Kind() == reflect.Map && names != nil {
			// Legacy JSON exposes no link from encoded names back to a
			// custom key without executing its marshaler again.
			iter := v.MapRange()
			for iter.Next() {
				child := iter.Value()
				for child.IsValid() && child.Kind() == reflect.Interface {
					child = child.Elem()
				}
				if child.IsValid() && legacyMayHaveCustomKey(child.Type(), make(map[reflect.Type]bool)) {
					ambiguousChildren = true
					break
				}
			}
		}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			name := key.(string)
			if names != nil {
				if names[name] {
					if uncertain {
						return fmt.Errorf("legacy fact JSON: cannot attribute duplicate member %q below custom map keys", name)
					}
					return fmt.Errorf("legacy fact JSON: TextMarshaler map keys emit duplicate member %q", name)
				}
				names[name] = true
			}
			var child reflect.Value
			unknown := uncertain || ambiguousChildren
			switch v.Kind() {
			case reflect.Map:
				if names == nil {
					child, unknown = legacyJSONMapValue(v, name)
				}
			case reflect.Struct:
				if field, ok := fields[name]; ok && !field.ambiguous {
					child, _ = v.FieldByIndexErr(field.index)
				}
			}
			if err := checkLegacyFactJSON(dec, child, unknown); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for i := 0; dec.More(); i++ {
			var child reflect.Value
			if (v.Kind() == reflect.Array || v.Kind() == reflect.Slice) && i < v.Len() {
				child = v.Index(i)
			}
			if err := checkLegacyFactJSON(dec, child, uncertain); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = dec.Token()
	return err
}

func legacyCustomKey(t reflect.Type) bool {
	// encoding/json resolves string-kind keys before checking MarshalText.
	return t.Kind() != reflect.String && t.Implements(legacyTextMarshaler)
}

func legacyJSONMapValue(v reflect.Value, name string) (reflect.Value, bool) {
	key := reflect.New(v.Type().Key()).Elem()
	switch key.Kind() {
	case reflect.String:
		if strings.ContainsRune(name, utf8.RuneError) {
			// Match the legacy replacement of each invalid byte. Varying
			// Go keys can spell one member, leaving its value ambiguous.
			var child reflect.Value
			iter := v.MapRange()
			for iter.Next() {
				if string([]rune(iter.Key().String())) != name {
					continue
				}
				if child.IsValid() {
					return reflect.Value{}, legacyMayHaveCustomKey(v.Type().Elem(), make(map[reflect.Type]bool))
				}
				child = iter.Value()
			}
			return child, false
		}
		key.SetString(name)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		i, err := strconv.ParseInt(name, 10, key.Type().Bits())
		if err != nil {
			return reflect.Value{}, false
		}
		key.SetInt(i)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		u, err := strconv.ParseUint(name, 10, key.Type().Bits())
		if err != nil {
			return reflect.Value{}, false
		}
		key.SetUint(u)
	default:
		return reflect.Value{}, false
	}
	return v.MapIndex(key), false
}

type legacyJSONField struct {
	index             []int
	tagged, ambiguous bool
}

func legacyJSONFields(t reflect.Type) map[string]legacyJSONField {
	fields := make(map[string]legacyJSONField)
	var visit func(reflect.Type, []int, map[reflect.Type]bool)
	visit = func(t reflect.Type, base []int, active map[reflect.Type]bool) {
		if active[t] {
			return
		}
		active[t] = true
		defer delete(active, t)
		for i := 0; i < t.NumField(); i++ {
			field := t.Field(i)
			tag := field.Tag.Get("json")
			if tag == "-" {
				continue
			}
			name, _, _ := strings.Cut(tag, ",")
			if strings.ContainsFunc(name, func(r rune) bool {
				return !strings.ContainsRune("!#$%&()*+-./:;<=>?@[]^_{|}~ ", r) && !unicode.IsLetter(r) && !unicode.IsDigit(r)
			}) {
				name = ""
			}
			embedded := field.Type
			if embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			index := append(append([]int(nil), base...), i)
			if field.Anonymous && name == "" && embedded.Kind() == reflect.Struct {
				visit(embedded, index, active)
				continue
			}
			if !field.IsExported() {
				continue
			}
			tagged := name != ""
			if !tagged {
				name = field.Name
			}
			old, found := fields[name]
			switch {
			case !found || len(index) < len(old.index) || (len(index) == len(old.index) && tagged && !old.tagged):
				fields[name] = legacyJSONField{index: index, tagged: tagged}
			case len(index) == len(old.index) && tagged == old.tagged:
				old.ambiguous = true
				fields[name] = old
			}
		}
	}
	visit(t, nil, make(map[reflect.Type]bool))
	return fields
}

func legacyMayHaveCustomKey(t reflect.Type, seen map[reflect.Type]bool) bool {
	if seen[t] || t.Implements(legacyJSONMarshaler) {
		return false
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Map:
		return legacyCustomKey(t.Key()) || legacyMayHaveCustomKey(t.Elem(), seen)
	case reflect.Interface:
		return true
	case reflect.Pointer, reflect.Array, reflect.Slice:
		return legacyMayHaveCustomKey(t.Elem(), seen)
	case reflect.Struct:
		for _, field := range legacyJSONFields(t) {
			if !field.ambiguous && legacyMayHaveCustomKey(t.FieldByIndex(field.index).Type, seen) {
				return true
			}
		}
	}
	return false
}
