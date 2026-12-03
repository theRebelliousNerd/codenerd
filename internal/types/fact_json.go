//go:build goexperiment.jsonv2

package types

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"reflect"
	"slices"
	"sync"
	"unicode/utf8"
)

// MarshalFactJSON gives JSON-backed fact arguments the same bytes at
// admission, lookup and fingerprinting. It retains encoding/json defaults,
// except for ties when distinct keys of a Go map emit the same member name.
func MarshalFactJSON(value any) ([]byte, error) {
	budget := 512
	if ordinaryFactJSON(value, 16, &budget) || !factJSONMayContainMap(reflect.TypeOf(value)) {
		return json.Marshal(value)
	}

	// Record the wire positions of reflected maps. A standard map has an
	// encoder callback at the next depth for its first member. A custom
	// MarshalJSON writes its chosen representation without that callback.
	var offsets []int
	pendingOffset, pendingDepth := -1, -1
	observe := jsonv2.MarshalToFunc(func(enc *jsontext.Encoder, v any) error {
		offset, depth := int(enc.OutputOffset()), enc.StackDepth()
		if pendingOffset >= 0 && depth == pendingDepth+1 && offset > pendingOffset {
			offsets = append(offsets, pendingOffset)
		}
		pendingOffset = -1
		if factJSONMapCanAlias(v) {
			if _, streamsItsOwnJSON := v.(jsonv2.MarshalerTo); !streamsItsOwnJSON {
				pendingOffset, pendingDepth = offset, depth
			}
		}
		return errors.ErrUnsupported // continue the standard encoder
	})
	data, err := jsonv2.Marshal(value, json.DefaultOptionsV1(), jsonv2.WithMarshalers(observe))
	if err != nil || len(offsets) == 0 {
		return data, err
	}
	return stabilizeFactJSONMaps(data, offsets)
}

// Certify the common built-in JSON shapes before installing an encoder
// observer. The bounds only select the encoding path. Deeper values, cycles,
// custom marshalers and invalid key bytes still go through the full encoder.
func ordinaryFactJSON(value any, depth int, budget *int) bool {
	if depth == 0 || *budget == 0 {
		return false
	}
	*budget--
	switch v := value.(type) {
	case nil, string, bool, int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64, float32, float64,
		json.Number, json.RawMessage, []string, []int, []int64, []float64, []byte:
		return true
	case []any:
		for _, child := range v {
			if !ordinaryFactJSON(child, depth-1, budget) {
				return false
			}
		}
		return true
	case map[string]any:
		for name, child := range v {
			if !utf8.ValidString(name) || !ordinaryFactJSON(child, depth-1, budget) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func factJSONMapCanAlias(v any) bool {
	value := reflect.ValueOf(v)
	if !value.IsValid() || value.Kind() != reflect.Pointer || value.IsNil() || value.Type().Elem().Kind() != reflect.Map {
		return false
	}
	m := value.Elem()
	if m.Len() < 2 {
		return false
	}
	if m.Type().Key() != reflect.TypeFor[string]() {
		return true
	}
	keys := m.MapRange()
	for keys.Next() {
		if !utf8.ValidString(keys.Key().String()) {
			return true // multiple invalid keys can encode the same replacement rune
		}
	}
	return false
}

var factJSONMapTypes sync.Map // reflect.Type -> whether a reflected map is reachable

func factJSONMayContainMap(typ reflect.Type) bool {
	if typ == nil {
		return false
	}
	if known, ok := factJSONMapTypes.Load(typ); ok {
		return known.(bool)
	}
	seen := make(map[reflect.Type]bool)
	stack := []reflect.Type{typ}
	for len(stack) != 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[current] {
			continue
		}
		seen[current] = true
		switch current.Kind() {
		case reflect.Interface, reflect.Map:
			factJSONMapTypes.Store(typ, true)
			return true
		case reflect.Pointer, reflect.Array, reflect.Slice:
			stack = append(stack, current.Elem())
		case reflect.Struct:
			for i := range current.NumField() {
				field := current.Field(i)
				if field.IsExported() || field.Anonymous {
					stack = append(stack, field.Type)
				}
			}
		}
	}
	factJSONMapTypes.Store(typ, false)
	return false
}

func skipFactJSONSeparators(data []byte, offset int) int {
	for offset < len(data) {
		switch data[offset] {
		case ' ', '\t', '\r', '\n', ':', ',':
			offset++
		default:
			return offset
		}
	}
	return offset
}

func stabilizeFactJSONMaps(data []byte, offsets []int) ([]byte, error) {
	maps := make(map[int]struct{}, len(offsets))
	for _, offset := range offsets {
		maps[skipFactJSONSeparators(data, offset)] = struct{}{}
	}
	type frame struct {
		keys      map[string]bool
		expectKey bool
		duplicate bool
		start     int
	}
	var stack []frame
	var duplicates []int
	decoder := jsontext.NewDecoder(bytes.NewReader(data), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	for {
		token, err := decoder.ReadToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		kind := token.Kind()
		if kind == '}' || kind == ']' {
			stack = stack[:len(stack)-1]
			continue
		}
		if len(stack) > 0 {
			parent := &stack[len(stack)-1]
			if parent.keys != nil {
				if parent.expectKey {
					key := token.String()
					if parent.keys[key] && !parent.duplicate {
						duplicates = append(duplicates, parent.start)
						parent.duplicate = true
					}
					parent.keys[key] = true
					parent.expectKey = false
					continue
				}
				parent.expectKey = true
			}
		}
		switch kind {
		case '{':
			start := int(decoder.InputOffset()) - 1
			var f frame
			if _, observed := maps[start]; observed {
				f = frame{keys: make(map[string]bool), start: start, expectKey: true}
			}
			stack = append(stack, f)
		case '[':
			stack = append(stack, frame{})
		}
	}

	// Repair children before their parents. Reading raw members preserves
	// their values and the original spelling of each key, even for invalid
	// UTF-8 replaced by the encoder.
	slices.Sort(duplicates)
	for _, start := range slices.Backward(duplicates) {
		object, length, err := sortFactJSONMap(data[start:])
		if err != nil {
			return nil, err
		}
		data = slices.Replace(data, start, start+length, object...)
	}
	return data, nil
}

func sortFactJSONMap(data []byte) ([]byte, int, error) {
	type member struct {
		key   []byte
		value json.RawMessage
	}
	var members []member
	positions := make(map[string][]int)
	decoder := json.NewDecoder(bytes.NewReader(data))
	if _, err := decoder.Token(); err != nil {
		return nil, 0, err
	}
	for decoder.More() {
		start := skipFactJSONSeparators(data, int(decoder.InputOffset()))
		token, err := decoder.Token()
		if err != nil {
			return nil, 0, err
		}
		key := data[start:decoder.InputOffset()]
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, 0, err
		}
		name := token.(string)
		positions[name] = append(positions[name], len(members))
		members = append(members, member{key, value})
	}
	if _, err := decoder.Token(); err != nil {
		return nil, 0, err
	}
	length := int(decoder.InputOffset())
	for _, indices := range positions {
		if len(indices) < 2 {
			continue
		}
		tied := make([]member, len(indices))
		for i, index := range indices {
			tied[i] = members[index]
		}
		slices.SortFunc(tied, func(a, b member) int {
			if order := bytes.Compare(a.value, b.value); order != 0 {
				return order
			}
			return bytes.Compare(a.key, b.key)
		})
		for i, index := range indices {
			members[index] = tied[i]
		}
	}
	out := make([]byte, 0, length)
	out = append(out, '{')
	for i, item := range members {
		if i != 0 {
			out = append(out, ',')
		}
		out = append(out, item.key...)
		out = append(out, ':')
		out = append(out, item.value...)
	}
	return append(out, '}'), length, nil
}
