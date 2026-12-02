package articulation

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// partialDisplay carries only the named display fields of a malformed reply.
// Typed admission and control cannot depend on this fallback scan.
type partialDisplay struct {
	envelope       bool
	surface        string
	controlSummary string
	legacySummary  string
}

func (d partialDisplay) summary() string {
	if d.controlSummary != "" {
		return d.controlSummary
	}
	return d.legacySummary
}

func readPartialDisplay(raw string) partialDisplay {
	raw = strings.TrimSpace(raw)
	if tail, fenced := strings.CutPrefix(raw, "```"); fenced {
		if strings.HasPrefix(tail, "json") || strings.HasPrefix(tail, "JSON") {
			tail = tail[4:]
		}
		raw = strings.TrimSpace(tail)
	}
	if !strings.HasPrefix(raw, "{") {
		return partialDisplay{}
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return partialDisplay{}
	}
	var display partialDisplay
	display.readMembers(dec, raw, true)
	return display
}

func (d *partialDisplay) readMembers(dec *json.Decoder, raw string, root bool) bool {
	for dec.More() {
		token, err := dec.Token()
		name, ok := token.(string)
		if err != nil || !ok {
			return false
		}
		name = foldKey(name)
		var field *string
		switch {
		case root && name == surfaceKeyName:
			d.envelope, field = true, &d.surface
		case root && name == "decision_summary":
			d.envelope, field = true, &d.legacySummary
		case !root && name == "decision_summary":
			field = &d.controlSummary
		case root && (name == "control_packet" || name == "intent_classification"):
			d.envelope = true
		}

		afterKey := int(dec.InputOffset())
		value, err := dec.Token()
		if err != nil {
			if field != nil {
				prefix := partialStringAfterColon(raw[afterKey:])
				if field == &d.surface {
					if utf8.RuneCountInString(prefix) >= 8 {
						*field = prefix + " […truncated]"
					}
				} else {
					*field = prefix
				}
			}
			return false
		}
		if text, stringValue := value.(string); field != nil && stringValue {
			*field = strings.TrimSpace(text)
		}
		if root && name == "control_packet" && value == json.Delim('{') {
			if !d.readMembers(dec, raw, false) {
				return false
			}
		} else if !skipPartialContainer(dec, value) {
			return false
		}
	}
	_, err := dec.Token()
	return err == nil
}

func partialStringAfterColon(afterKey string) string {
	afterKey = strings.TrimLeft(afterKey, " \t\r\n")
	afterColon, ok := strings.CutPrefix(afterKey, ":")
	if !ok {
		return ""
	}
	value := strings.TrimLeft(afterColon, " \t\r\n")
	if !strings.HasPrefix(value, `"`) {
		return ""
	}
	prefix, _ := scanJSONStringPrefix(value, 0)
	return strings.TrimSpace(prefix)
}

func skipPartialContainer(dec *json.Decoder, value json.Token) bool {
	if value != json.Delim('{') && value != json.Delim('[') {
		return true
	}
	for depth := 1; depth > 0; {
		token, err := dec.Token()
		if err != nil {
			return false
		}
		switch token {
		case json.Delim('{'), json.Delim('['):
			depth++
			if depth > maxJSONDepth {
				return false
			}
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
	}
	return true
}
