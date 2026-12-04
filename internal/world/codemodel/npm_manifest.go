package codemodel

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

const LangNPMManifest = "npm_manifest"

const (
	MaxNPMManifestBytes     = 1 << 20
	maxNPMManifestEntries   = 512
	maxNPMManifestNameBytes = 256
)

// parseNPMManifest models written string members of the five npm maps. It
// validates the entire JSON document before collecting declarations, and keeps
// duplicate keys as separate source locations.
func parseNPMManifest(path, src string, structure bool) *File {
	if len(src) > MaxNPMManifestBytes {
		f := newFile(path, LangNPMManifest, "")
		return npmManifestError(f, 0, fmt.Errorf("package.json exceeds the %d-byte evidence limit", MaxNPMManifestBytes))
	}
	f := newFile(path, LangNPMManifest, Normalize(src))
	if structure && f.Source != src {
		f.compiledSource = newCompiledFingerprintSource(src)
	}
	if !utf8.ValidString(f.Source) {
		return npmManifestError(f, 0, errors.New("package.json must contain valid UTF-8"))
	}
	dec := json.NewDecoder(strings.NewReader(f.Source))
	var document json.RawMessage
	if err := dec.Decode(&document); err != nil {
		return npmManifestJSONError(f, err)
	}
	if rest := strings.TrimLeft(f.Source[dec.InputOffset():], " \t\n"); rest != "" {
		return npmManifestError(f, len(f.Source)-len(rest), errors.New("unexpected data after the package.json object"))
	}
	if len(document) == 0 || document[0] != '{' {
		return npmManifestError(f, 0, errors.New("package.json must contain a JSON object"))
	}

	dec = json.NewDecoder(strings.NewReader(f.Source))
	// Decode validated the whole document, so member reads below cannot fail.
	_, _ = dec.Token()
	counts := make(map[string]int)
	for dec.More() {
		field, _ := dec.Token()
		var section json.RawMessage
		_ = dec.Decode(&section)
		sectionName := field.(string)
		kind := npmManifestKind(sectionName)
		if kind == "" || len(section) == 0 || section[0] != '{' {
			continue
		}
		offset := int(dec.InputOffset()) - len(section)
		members := json.NewDecoder(strings.NewReader(f.Source[offset:int(dec.InputOffset())]))
		_, _ = members.Token()
		for members.More() {
			start := offset + int(members.InputOffset())
			for strings.ContainsRune(" \t\n,", rune(f.Source[start])) {
				start++
			}
			token, _ := members.Token()
			name := token.(string)
			nameEnd := offset + int(members.InputOffset())
			var value json.RawMessage
			_ = members.Decode(&value)
			if name == "" || len(value) == 0 || value[0] != '"' {
				continue
			}
			if len(name) > maxNPMManifestNameBytes {
				f.Elements = nil
				return npmManifestError(f, start, fmt.Errorf("package.json entry name exceeds the %d-byte evidence limit", maxNPMManifestNameBytes))
			}
			if len(f.Elements) == maxNPMManifestEntries {
				f.Elements = nil
				return npmManifestError(f, start, fmt.Errorf("package.json exceeds the %d-entry evidence limit", maxNPMManifestEntries))
			}
			end := offset + int(members.InputOffset())
			key := sectionName + "." + url.QueryEscape(name)
			counts[key]++
			f.Elements = append(f.Elements, Element{
				Key: key, Name: name, Kind: kind, Signature: key,
				Start: start, End: end, NameStart: start, NameEnd: nameEnd,
				StartLine: f.LineOf(start), EndLine: f.LineOf(end - 1), DeclLine: f.LineOf(start),
				Revision: Revision(f.Source[start:end]),
			})
		}
	}
	ordinals := make(map[string]int)
	for i := range f.Elements {
		e := &f.Elements[i]
		if counts[e.Key] > 1 {
			ordinals[e.Key]++
			e.Key += "#" + strconv.Itoa(ordinals[e.Key])
		}
	}
	f.Parsed = true
	return f
}

func npmManifestKind(field string) Kind {
	switch field {
	case "scripts":
		return KindNPMScript
	case "dependencies", "devDependencies", "peerDependencies", "optionalDependencies":
		return KindNPMDependency
	}
	return ""
}

func npmManifestJSONError(f *File, err error) *File {
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) {
		return npmManifestError(f, int(syntax.Offset)-1, errors.New("invalid JSON in package.json"))
	}
	return npmManifestError(f, len(f.Source), errors.New("incomplete JSON in package.json"))
}

func npmManifestError(f *File, offset int, err error) *File {
	line := f.LineOf(offset)
	f.Err = err
	f.Errors = []SyntaxError{{Line: line, Column: offset - f.LineStart(line) + 1, Msg: err.Error()}}
	return f
}
