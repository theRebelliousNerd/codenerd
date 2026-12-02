package sessionlog

import (
	"encoding/json"
	"fmt"
	"strings"
)

// WireBody restores the body of one captured provider round trip from an
// exchange file's bytes: the request body, or the response body when
// response is set. attempt selects the round trip by its Wire.Attempt
// number; 0 is the last one, the attempt whose answer the call kept.
//
// An exchange stores a JSON body as ordered JSON with every multi-line string
// split into its lines and listed in lines_paths (SplitLines); RestoreTree
// joins them back, so the body comes out with the provider's key order and
// exact strings, ready to diff against another call or send again. A text
// body is stored as its lines and is joined. A body the capture did not keep
// (binary, a streamed response) is an error that carries the file's own note.
func WireBody(exchange []byte, attempt int, response bool) ([]byte, error) {
	tree, err := DecodeOrdered(exchange)
	if err != nil {
		return nil, fmt.Errorf("exchange file does not parse: %w", err)
	}
	root, ok := tree.(*Object)
	if !ok {
		return nil, fmt.Errorf("exchange file is not a JSON object")
	}
	wires, _ := memberArray(root, "wire")
	if len(wires) == 0 {
		return nil, fmt.Errorf("the exchange holds no wire capture (the client sent nothing through a captured transport; see logical_request)")
	}
	round, err := pickAttempt(wires, attempt)
	if err != nil {
		return nil, err
	}
	side := "request"
	if response {
		side = "response"
	}
	sideVal, ok := round.Get(side)
	sideObj, isObj := sideVal.(*Object)
	if !ok || !isObj {
		return nil, fmt.Errorf("round trip has no %s recorded", side)
	}
	note, err := optionalString(sideObj, "body_note")
	if err != nil {
		return nil, err
	}
	if incomplete, exists := sideObj.Get("body_incomplete"); exists {
		flag, ok := incomplete.(bool)
		if !ok {
			return nil, fmt.Errorf("body_incomplete must be a boolean")
		}
		if flag {
			return nil, fmt.Errorf("the %s body is incomplete: %s", side, note)
		}
	}
	if response {
		werr, _ := round.Get("error")
		if message, ok := werr.(string); ok && strings.HasPrefix(message, "reading response body: ") {
			return nil, fmt.Errorf("the response body is incomplete: %s", message)
		}
	}
	body, present := sideObj.Get("body")
	if !present || (body == nil && note != "") {
		if note != "" {
			return nil, fmt.Errorf("the %s body was not recorded: %s", side, note)
		}
		return nil, fmt.Errorf("the %s had no body", side)
	}
	paths, err := stringList(sideObj, "lines_paths")
	if err != nil {
		return nil, err
	}
	var restored []byte
	switch note {
	case wireTextNote, wireJSONTextNote:
		if len(paths) != 0 {
			return nil, fmt.Errorf("the %s text body cannot have lines_paths", side)
		}
		lines, ok := body.([]any)
		if !ok {
			return nil, fmt.Errorf("the %s text body is not stored as lines", side)
		}
		out := make([]string, 0, len(lines))
		for i, l := range lines {
			s, ok := l.(string)
			if !ok {
				return nil, fmt.Errorf("the %s text body line %d is not a string", side, i)
			}
			out = append(out, s)
		}
		restored = []byte(Join(out))
	case "", "argument vector and stdin; environment not recorded", "status is the exit code":
		value, err := RestoreTree(body, paths)
		if err != nil {
			return nil, err
		}
		restored, err = marshalPlain(value)
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("the %s body was not recorded: %s", side, note)
	}
	digest, err := optionalString(sideObj, "body_sha256")
	if err != nil {
		return nil, err
	}
	if digest != "" && bodyDigest(restored) != digest {
		return nil, fmt.Errorf("the %s body does not match its recorded digest", side)
	}
	return restored, nil
}

func memberArray(o *Object, key string) ([]any, bool) {
	v, ok := o.Get(key)
	if !ok {
		return nil, false
	}
	arr, ok := v.([]any)
	return arr, ok
}

func optionalString(o *Object, key string) (string, error) {
	v, present := o.Get(key)
	if !present {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string", key)
	}
	return s, nil
}

func stringList(o *Object, key string) ([]string, error) {
	v, present := o.Get(key)
	if !present {
		return nil, nil
	}
	arr, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be an array of strings", key)
	}
	out := make([]string, len(arr))
	for i, v := range arr {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("%s element %d is not a string", key, i)
		}
		out[i] = s
	}
	return out, nil
}

func pickAttempt(wires []any, attempt int) (*Object, error) {
	if attempt == 0 {
		last, ok := wires[len(wires)-1].(*Object)
		if !ok {
			return nil, fmt.Errorf("round trip %d is not an object", len(wires))
		}
		return last, nil
	}
	for _, w := range wires {
		o, ok := w.(*Object)
		if !ok {
			continue
		}
		if n, ok := o.Get("attempt"); ok {
			if num, ok := n.(json.Number); ok && num.String() == fmt.Sprint(attempt) {
				return o, nil
			}
		}
	}
	return nil, fmt.Errorf("the exchange has no round trip with attempt %d (it has %d)", attempt, len(wires))
}
