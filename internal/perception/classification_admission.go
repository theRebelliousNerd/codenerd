package perception

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
)

// Wire keys of the classification answer. The envelope nests the
// understanding under understandingKey; the bare compatibility profile is the
// understanding object itself.
const understandingKey = "understanding"

// requiredClassificationFields are the keys the routing decision cannot do
// without: the action becomes the verb, and the confidence gates clarification
// and delegation. An answer that omits one has not classified the turn:
// decoding it anyway yields an empty action that maps to /explain and a zero
// confidence indistinguishable from an uncertain reading.
//
// primary_intent, semantic_type and domain are deliberately not required:
// primary_intent is a one-word summary nothing reads, semantic_type only
// refines a category the action already fixes (it adds "instruction" and a
// question signal), and an unset domain maps like "general". The vocabulary of
// the values is the kernel's (understanding_vocab_miss, perception_routing.mg),
// not a Go allowlist; this list asks only whether the field is present.
var requiredClassificationFields = []string{"action_type", "confidence"}

// maxConfidencePercent bounds the documented percentage form of confidence.
const maxConfidencePercent = 100

// parseResponse admits a model's answer as a classification, or reports the
// structural fault that makes it not one.
//
// The shape is chosen from the top-level wire keys before either variant is
// decoded. An object with an "understanding" key is an envelope, and an
// envelope that cannot be decoded is an error: it is never re-read as a bare
// understanding, because the bare decode ignores the nested object and returns
// an all-zero understanding with a nil error -- an empty interpretation that
// looks like a success. The bare form (the understanding object itself) stays
// supported as the documented compatibility profile.
func (t *LLMTransducer) parseResponse(response string) (*Understanding, error) {
	jsonStr, err := classificationRoot(response)
	if err != nil {
		return nil, err
	}

	top, ambiguous, err := decodeEnvelopeFields(jsonStr)
	if err != nil {
		return nil, &ClassificationError{Stage: StageDecode, Code: "not_an_object", Cause: err}
	}
	if ambiguous {
		return nil, &ClassificationError{Stage: StageDecode, Code: "duplicate_root_member"}
	}

	var understanding Understanding
	fields := top
	if nested, isEnvelope := top[understandingKey]; isEnvelope {
		if !isJSONObject(nested.value) {
			return nil, &ClassificationError{Stage: StageDecode, Code: "envelope_understanding_not_object"}
		}
		fields, ambiguous, err = decodeEnvelopeFields(string(nested.value))
		if err != nil {
			return nil, &ClassificationError{Stage: StageDecode, Code: "envelope_" + decodeFaultCode(err), Cause: err}
		}
		if ambiguous {
			return nil, &ClassificationError{Stage: StageDecode, Code: "duplicate_understanding_member"}
		}
		var envelope UnderstandingEnvelope
		if err := json.Unmarshal([]byte(jsonStr), &envelope); err != nil {
			return nil, &ClassificationError{Stage: StageDecode, Code: "envelope_" + decodeFaultCode(err), Cause: err}
		}
		understanding = envelope.Understanding
		understanding.SurfaceResponse = envelope.SurfaceResponse
		if envelope.Brief != nil {
			understanding.Brief = envelope.Brief
		}
	} else if err := json.Unmarshal([]byte(jsonStr), &understanding); err != nil {
		return nil, &ClassificationError{Stage: StageDecode, Code: "bare_" + decodeFaultCode(err), Cause: err}
	}

	if err := admitUnderstanding(&understanding, fields); err != nil {
		return nil, err
	}
	normalizeLLMFields(&understanding)
	return &understanding, nil
}

// classificationRoot selects the final attempted root, whether it is valid or
// malformed. A child of an unfinished root cannot be a standalone answer.
func classificationRoot(response string) (string, error) {
	start, end, depth := -1, 0, 0
	quoted, escaped := false, false
	for i := 0; i < len(response); i++ {
		b := response[i]
		if quoted {
			if escaped {
				escaped = false
			} else if b == '\\' {
				escaped = true
			} else if b == '"' {
				quoted = false
			}
			continue
		}
		switch b {
		case '"':
			quoted = true
		case '{', '[':
			if depth == 0 {
				start, end = i, 0
			}
			depth++
		case '}', ']':
			if depth > 0 {
				depth--
				if depth == 0 {
					end = i + 1
				}
			}
		}
	}
	if start < 0 {
		return "", &ClassificationError{Stage: StageOutput, Code: "no_json"}
	}
	if end == 0 {
		return "", &ClassificationError{Stage: StageOutput, Code: "incomplete_json_root"}
	}
	return response[start:end], nil
}

// admitUnderstanding checks what the wire shape alone cannot: that the fields
// the routing decision reads were supplied (presence, not value, so an
// explicit confidence of 0 stays distinct from an omitted one), and that the
// confidence is a number the gates can compare.
func admitUnderstanding(u *Understanding, fields map[string]envelopeField) error {
	var missing []string
	for _, key := range requiredClassificationFields {
		field, present := fields[key]
		if !present || strings.TrimSpace(string(field.value)) == "null" {
			missing = append(missing, key)
			continue
		}
		if key == "action_type" && strings.TrimSpace(u.ActionType) == "" {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		return &ClassificationError{Stage: StageRequiredFields, Code: "missing:" + strings.Join(missing, ",")}
	}
	// Confidence is a ratio, or the documented percentage form (above 1 up to
	// 100, converted by normalizeLLMFields). Anything else is not a confidence:
	// accepting it clamped would read a malformed number as a stronger or
	// weaker opinion than the model gave.
	if math.IsNaN(u.Confidence) || math.IsInf(u.Confidence, 0) || u.Confidence < 0 || u.Confidence > maxConfidencePercent {
		return &ClassificationError{Stage: StageRequiredFields, Code: "confidence_out_of_range"}
	}
	return nil
}

// decodeFaultCode reduces a decoder error to a safe code: the field and the
// wire type that failed, never the value.
func decodeFaultCode(err error) string {
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		return fmt.Sprintf("field_type:%s", typeErr.Field)
	}
	return "decode"
}
