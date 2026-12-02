package sessionlog

import (
	"encoding/json"
	"strings"
	"testing"
)

// An exchange file stores a wire body with its multi-line strings split into
// lines (SplitLines); nothing read one back, so RestoreTree had no caller and
// a captured call could not be reproduced. WireBody restores it exactly.
func TestWireBody_RestoresTheCapturedBody(t *testing.T) {
	original := `{"model":"m","messages":[{"role":"user","content":"line one\nline two"}],"stop":["a","b"],"temperature":0.2}`
	body, paths, note := encodeBody("application/json", []byte(original))
	textBody, _, textNote := encodeBody("text/plain", []byte("plain\nanswer"))
	ex := Exchange{Schema: ExchangeSchema, Wire: []Wire{
		{Attempt: 1, Request: WireRequest{Body: body, LinesPaths: paths, BodyNote: note}},
		{Attempt: 2, Request: WireRequest{Body: body, LinesPaths: paths, BodyNote: note}, Response: &WireResponse{Body: textBody, BodyNote: textNote}},
	}}
	data, err := json.Marshal(ex)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"line one","line two"`) {
		t.Fatalf("the fixture did not store the string as lines: %s", data)
	}

	got, err := WireBody(data, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != original {
		t.Fatalf("restored body\n%s\nwant\n%s", got, original)
	}
	if got, err := WireBody(data, 1, false); err != nil || string(got) != original {
		t.Fatalf("attempt 1 = %s (%v)", got, err)
	}
	if got, err := WireBody(data, 2, true); err != nil || string(got) != "plain\nanswer" {
		t.Fatalf("text response = %q (%v)", got, err)
	}
	if _, err := WireBody(data, 3, false); err == nil {
		t.Fatal("a missing attempt was not an error")
	}
	if _, err := WireBody(data, 1, true); err == nil {
		t.Fatal("a round trip with no response recorded was not an error")
	}
}

func TestWireBodyDistinguishesNullAndChecksLineMetadata(t *testing.T) {
	for _, tc := range []struct{ name, fields, want, problem string }{
		{"null", `"body":null`, "null", ""},
		{"absent", `"body_bytes":4`, "", "had no body"},
		{"original array", `"body":{"value":["one","two"]}`, `{"value":["one","two"]}`, ""},
		{"valid pointer", `"body":{"value":["one","two"]},"lines_paths":["/value"]`, `{"value":"one\ntwo"}`, ""},
		{"absent pointer target", `"body":{"value":["one","two"]},"lines_paths":["/missing"]`, "", "does not identify"},
		{"invalid escape", `"body":{"x~2":["one","two"]},"lines_paths":["/x~2"]`, "", "does not identify"},
		{"invalid pointer type", `"body":{"value":["one","two"]},"lines_paths":["/value",4]`, "", "is not a string"},
		{"invalid path list", `"body":{"value":["one","two"]},"lines_paths":"/value"`, "", "must be an array"},
		{"duplicate pointer", `"body":{"value":["one","two"]},"lines_paths":["/value","/value"]`, "", "duplicate lines path"},
		{"root pointer", `"body":["one","two"],"lines_paths":[""]`, `"one\ntwo"`, ""},
		{"missing digest-protected paths", `"body":{"value":["one","two"]},"body_sha256":"` + bodyDigest([]byte(`{"value":"one\ntwo"}`)) + `"`, "", "recorded digest"},
		{"legacy exec", `"body":{"stdin":["one","two"]},"lines_paths":["/stdin"],"body_note":"argument vector and stdin; environment not recorded"`, `{"stdin":"one\ntwo"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte(`{"wire":[{"request":{` + tc.fields + `}}]}`)
			got, err := WireBody(data, 0, false)
			if tc.problem != "" {
				if err == nil || !strings.Contains(err.Error(), tc.problem) {
					t.Fatalf("replay returned %q, err %v, want %q", got, err, tc.problem)
				}
				return
			}
			if err != nil || string(got) != tc.want {
				t.Fatalf("replay returned %q, err %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestWireBodyRoundTripsOriginalJSONBytes(t *testing.T) {
	for _, original := range []string{
		"null",
		`{"value":"one\ntwo","name":"x<y"}`,
		" {\n \"value\": \"first\", \"value\": \"\\u003c\"\n }\n",
	} {
		t.Run(original, func(t *testing.T) {
			captured := describeBody("application/json", []byte(original), "")
			wire := WireResponse{Body: captured.value, LinesPaths: captured.paths, BodyNote: captured.note,
				BodyBytes: captured.size, BodySHA256: captured.digest}
			if wire.BodySHA256 == "" {
				t.Fatal("replayable body has no integrity digest")
			}
			data, err := MarshalFile(Exchange{Wire: []Wire{{Response: &wire}}})
			if err != nil {
				t.Fatal(err)
			}
			got, err := WireBody(data, 0, true)
			if err != nil || string(got) != original {
				t.Fatalf("replay returned %q, err %v, want %q", got, err, original)
			}
		})
	}
}
