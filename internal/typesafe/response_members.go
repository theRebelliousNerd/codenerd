package typesafe

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// checkUniqueMembers checks only the object levels that carry protocol
// evidence. Fixed struct fields match encoding/json's case-insensitive field
// names. A nil fields slice describes case-sensitive question or label keys.
// Values outside nested are opaque, including unknown response metadata.
func checkUniqueMembers(raw []byte, fields []string, nested map[string][]string) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	start, err := dec.Token()
	if err != nil {
		return err
	}
	if start == nil {
		return nil // null is handled by the caller's required-field checks
	}
	if start != json.Delim('{') {
		return fmt.Errorf("expected a JSON object")
	}
	seen := make(map[string]bool)
	var value json.RawMessage
	for dec.More() {
		field, err := dec.Token()
		if err != nil {
			return err
		}
		name := field.(string) // the decoder is positioned at an object name
		if fields != nil {
			canonical := ""
			for _, known := range fields {
				if strings.EqualFold(name, known) {
					canonical = known
					break
				}
			}
			name = canonical
		}
		if name != "" || fields == nil {
			if seen[name] {
				return fmt.Errorf("duplicate JSON member %q", name)
			}
			seen[name] = true
		}
		if err := dec.Decode(&value); err != nil {
			return err
		}
		if childFields, ok := nested[name]; ok {
			if err := checkUniqueMembers(value, childFields, nil); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
	}
	_, err = dec.Token()
	return err
}
