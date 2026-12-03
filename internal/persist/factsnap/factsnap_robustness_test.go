package factsnap

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"codenerd/internal/atomicfile"
	"codenerd/internal/types"
)

// roundTrip writes facts and reads them back from the canonical path.
func roundTrip(t *testing.T, dir, name string, facts []types.Fact, codec Codec) []types.Fact {
	t.Helper()
	path, err := WritePath(filepath.Join(dir, name), facts, Options{Codec: codec})
	if err != nil {
		t.Fatalf("WritePath(%s): %v", name, err)
	}
	got, err := Read(path)
	if err != nil {
		t.Fatalf("Read(%s): %v", path, err)
	}
	return got
}

func TestRead_WhenSuffixStripped_ShouldSniffGzipMagic(t *testing.T) {
	dir := t.TempDir()
	facts := sampleFacts(50)
	path, err := WritePath(filepath.Join(dir, "snap"), facts, Options{Codec: CodecGzip})
	if err != nil {
		t.Fatalf("WritePath: %v", err)
	}

	// Simulate an operator copy that dropped the extension. The sidecar is
	// left behind on purpose so the read exercises only the content sniff.
	bare := filepath.Join(dir, "renamed-no-suffix")
	if err := os.Rename(path, bare); err != nil {
		t.Fatalf("rename: %v", err)
	}
	got, err := Read(bare)
	if err != nil {
		t.Fatalf("Read(bare gzip): %v", err)
	}
	if !equalishFacts(facts, got) {
		t.Fatalf("sniffed gzip read diverged: wrote %d read %d", len(facts), len(got))
	}
}

func TestRead_WhenSuffixStripped_ShouldSniffZstdMagic(t *testing.T) {
	dir := t.TempDir()
	facts := sampleFacts(50)
	path, err := WritePath(filepath.Join(dir, "snap"), facts, Options{Codec: CodecZstd})
	if err != nil {
		t.Fatalf("WritePath: %v", err)
	}
	bare := filepath.Join(dir, "renamed-no-suffix")
	if err := os.Rename(path, bare); err != nil {
		t.Fatalf("rename: %v", err)
	}
	got, err := Read(bare)
	if err != nil {
		t.Fatalf("Read(bare zstd): %v", err)
	}
	if !equalishFacts(facts, got) {
		t.Fatalf("sniffed zstd read diverged")
	}
}

// A file renamed from .sc.zst to .sc.gz used to be a hard decode error even
// though the bytes were perfectly readable; content now wins over the name.
func TestRead_WhenSuffixContradictsContent_ShouldTrustContent(t *testing.T) {
	dir := t.TempDir()
	facts := sampleFacts(30)
	path, err := WritePath(filepath.Join(dir, "snap"), facts, Options{Codec: CodecZstd})
	if err != nil {
		t.Fatalf("WritePath: %v", err)
	}
	lying := filepath.Join(dir, "snap"+ExtGzip)
	if err := os.Rename(path, lying); err != nil {
		t.Fatalf("rename: %v", err)
	}
	got, err := Read(lying)
	if err != nil {
		t.Fatalf("Read(mislabelled): %v", err)
	}
	if !equalishFacts(facts, got) {
		t.Fatalf("mislabelled read diverged")
	}
}

func TestRead_WhenJSONHasNoMagic_ShouldStillUseLegacyPath(t *testing.T) {
	dir := t.TempDir()
	jsonPath := filepath.Join(dir, "legacy.json")
	if err := os.WriteFile(jsonPath, []byte(`[{"Predicate":"p","Args":["a"]}]`), 0o644); err != nil {
		t.Fatalf("write json: %v", err)
	}
	got, err := Read(jsonPath)
	if err != nil {
		t.Fatalf("Read(json): %v", err)
	}
	if len(got) != 1 || got[0].Predicate != "p" {
		t.Fatalf("legacy json decode wrong: %#v", got)
	}
}

func TestWrite_WhenDefaultOptions_ShouldEmitSha256Sidecar(t *testing.T) {
	dir := t.TempDir()
	path, err := WritePath(filepath.Join(dir, "snap"), sampleFacts(10), Options{})
	if err != nil {
		t.Fatalf("WritePath: %v", err)
	}
	if !HasSidecar(path) {
		t.Fatalf("expected sidecar at %s", path+ExtSHA256)
	}
	raw, err := os.ReadFile(path + ExtSHA256)
	if err != nil {
		t.Fatalf("read sidecar: %v", err)
	}
	// sha256sum(1) format: "<64 hex>  <basename>\n" so `sha256sum -c` works.
	fields := strings.Fields(string(raw))
	if len(fields) != 2 || len(fields[0]) != 64 || fields[1] != filepath.Base(path) {
		t.Fatalf("sidecar not sha256sum-shaped: %q", string(raw))
	}
	if present, err := VerifyWithSidecar(path); err != nil || !present {
		t.Fatalf("VerifyWithSidecar = %v, %v; want true, nil", present, err)
	}
}

func TestRead_WhenSnapshotTruncated_ShouldFailIntegrityCheck(t *testing.T) {
	dir := t.TempDir()
	path, err := WritePath(filepath.Join(dir, "snap"), sampleFacts(200), Options{})
	if err != nil {
		t.Fatalf("WritePath: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	// A partially flushed file is the realistic corruption: gzip may still
	// decode a prefix, so without the sidecar this returns a short, plausible
	// fact set that a caller would happily assert into the kernel.
	if err := os.WriteFile(path, data[:len(data)/2], 0o644); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	if _, err := Read(path); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("expected ErrIntegrity, got %v", err)
	}
}

func TestWrite_WhenNoSidecarRequested_ShouldRemoveStaleSidecar(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "snap")
	path, err := WritePath(base, sampleFacts(10), Options{})
	if err != nil {
		t.Fatalf("first write: %v", err)
	}
	if _, err := WritePath(base, sampleFacts(20), Options{NoSidecar: true}); err != nil {
		t.Fatalf("second write: %v", err)
	}
	if HasSidecar(path) {
		// Keeping the old digest would make every subsequent Read fail.
		t.Fatalf("stale sidecar survived a NoSidecar write")
	}
	if _, err := Read(path); err != nil {
		t.Fatalf("Read after NoSidecar rewrite: %v", err)
	}
}

func TestWrite_WhenWritersRaceOnOnePath_ShouldLeaveOneReadableSnapshot(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "contended")

	var wg sync.WaitGroup
	for i := 1; i <= 8; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			if err := Write(base, sampleFacts(n*40)); err != nil {
				t.Errorf("concurrent write %d: %v", n, err)
			}
		}(i)
	}
	wg.Wait()

	// The point of temp+fsync+rename plus the per-path lock: whoever lost the
	// race must not have left a half-written file or a digest describing some
	// other writer's bytes.
	got, err := Read(CanonicalPath(base, CodecGzip))
	if err != nil {
		t.Fatalf("Read after contention: %v", err)
	}
	if len(got)%40 != 0 || len(got) == 0 {
		t.Fatalf("contended snapshot is not any single writer's fact set: %d facts", len(got))
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

// TestWrite_ShouldReplaceTheInodeRatherThanWriteThrough is the guard that holds
// writeFileAtomic to its name.
//
// Every other test in this file passes with writeFileAtomic replaced by a
// plain O_TRUNC write, because they all read the snapshot back after the write
// returned — at which point a truncating write and an atomic one have produced
// identical bytes. The difference only exists mid-write, so the assertion has
// to be about the file's identity rather than its contents.
//
// A rename swaps the directory entry to a new inode: the previous snapshot
// stays whole and readable through a descriptor opened before the write. An
// O_TRUNC write reuses the inode, so the reader's descriptor watches the only
// good copy get emptied — and for a fact snapshot that means the kernel state
// it was exported to protect is gone the moment a second export starts.
//
// The sidecar is checked the same way and for a sharper reason: data and
// digest are two files that must agree. If the digest is written through in
// place, a crash between the two leaves a sidecar describing bytes that are
// not there, and Read then rejects a perfectly good snapshot with ErrIntegrity
// forever.
func TestWrite_ShouldReplaceTheInodeRatherThanWriteThrough(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "snap")

	path, err := WritePath(base, sampleFacts(200), Options{})
	if err != nil {
		t.Fatalf("first WritePath: %v", err)
	}
	sidecar := path + ExtSHA256

	for _, f := range []struct {
		name string
		path string
	}{{"snapshot", path}, {"sidecar", sidecar}} {
		f := f
		t.Run(f.name, func(t *testing.T) {
			original, err := os.ReadFile(f.path)
			if err != nil {
				t.Fatalf("read before: %v", err)
			}
			handle, err := atomicfile.Open(f.path)
			if err != nil {
				t.Fatalf("open before: %v", err)
			}
			defer handle.Close()
			// Stat the open reader so its identity still names the original file after publication.
			before, err := handle.Stat()
			if err != nil {
				t.Fatalf("stat before: %v", err)
			}

			// A much smaller fact set, so a write-through is destructive in the
			// obvious way as well as the subtle one.
			if _, err := WritePath(base, sampleFacts(3), Options{}); err != nil {
				t.Fatalf("second WritePath: %v", err)
			}

			after, err := os.Stat(f.path)
			if err != nil {
				t.Fatalf("stat after: %v", err)
			}
			if os.SameFile(before, after) {
				t.Errorf("the %s was written through in place; a torn write would have "+
					"destroyed the previous snapshot before the replacement existed", f.name)
			}

			survived, err := io.ReadAll(handle)
			if err != nil {
				t.Fatalf("read through the pre-write handle: %v", err)
			}
			if !bytes.Equal(survived, original) {
				t.Errorf("the previous %s was mutated underneath an open reader: "+
					"%d bytes before, %d after", f.name, len(original), len(survived))
			}
		})
	}

	// And the surviving pair must still verify against each other — an atomic
	// data write paired with an in-place digest write would pass the identity
	// check above on the data file alone while still producing a snapshot that
	// no longer matches its sidecar.
	got, err := Read(path)
	if err != nil {
		t.Fatalf("Read after rewrite: %v", err)
	}
	if len(got) != 3 {
		t.Errorf("Read returned %d facts, want the 3 from the second write", len(got))
	}
}

func TestWrite_WhenFactsEmpty_ShouldRoundTripToEmpty(t *testing.T) {
	dir := t.TempDir()
	for _, codec := range []Codec{CodecGzip, CodecZstd} {
		got := roundTrip(t, dir, "empty-"+CodecName(codec), []types.Fact{}, codec)
		if len(got) != 0 {
			t.Fatalf("%s: expected empty read, got %d facts", CodecName(codec), len(got))
		}
	}
	// nil must behave like an empty slice, not panic or write a broken header.
	got := roundTrip(t, dir, "nilfacts", nil, CodecGzip)
	if len(got) != 0 {
		t.Fatalf("nil facts: expected empty read, got %d", len(got))
	}
}

// Booleans are not a Mangle constant type: types.Fact.ToAtom encodes them as
// the /true and /false name constants, so a snapshot round trip returns
// MangleAtom, not bool. That is lossy on the first hop and stable afterwards;
// callers that need a Go bool back must map it themselves.
func TestBool_WhenRoundTripped_ShouldBecomeNameConstantAndThenStayStable(t *testing.T) {
	dir := t.TempDir()
	facts := []types.Fact{{Predicate: "flagged", Args: []any{"target", true, false}}}

	hop1 := roundTrip(t, dir, "bool1", facts, CodecGzip)
	if len(hop1) != 1 || len(hop1[0].Args) != 3 {
		t.Fatalf("unexpected shape: %#v", hop1)
	}
	if got, want := hop1[0].Args[1], types.MangleAtom("/true"); got != want {
		t.Fatalf("true became %#v (%T), want %#v", got, got, want)
	}
	if got, want := hop1[0].Args[2], types.MangleAtom("/false"); got != want {
		t.Fatalf("false became %#v (%T), want %#v", got, got, want)
	}

	hop2 := roundTrip(t, dir, "bool2", hop1, CodecGzip)
	if !equalishFacts(hop1, hop2) {
		t.Fatalf("bool encoding not stable across a second hop: %#v vs %#v", hop1, hop2)
	}
}

func TestFloat_WhenRoundTrippedTwice_ShouldRetainFloatType(t *testing.T) {
	dir := t.TempDir()
	facts := []types.Fact{
		{Predicate: "score", Args: []any{"a", 0.1}},
		{Predicate: "score", Args: []any{"b", -1.5}},
		{Predicate: "score", Args: []any{"c", 2.0}},
		{Predicate: "score", Args: []any{"d", 0.0}},
	}

	hop1 := roundTrip(t, dir, "float1", facts, CodecGzip)
	byKey := map[string]any{}
	for _, f := range hop1 {
		byKey[normalizeArg(f.Args[0]).(string)] = f.Args[1]
	}
	if got := byKey["a"]; got != any(0.1) {
		t.Fatalf("0.1 became %#v (%T)", got, got)
	}
	if got := byKey["b"]; got != any(-1.5) {
		t.Fatalf("-1.5 became %#v (%T)", got, got)
	}
	if got := byKey["c"]; got != any(float64(2)) {
		t.Fatalf("whole float 2.0 became %#v (%T)", got, got)
	}
	if got := byKey["d"]; got != any(float64(0)) {
		t.Fatalf("whole float 0.0 became %#v (%T)", got, got)
	}

	hop2 := roundTrip(t, dir, "float2", hop1, CodecGzip)
	if !equalishFacts(hop1, hop2) {
		t.Fatalf("float encoding not stable across a second hop")
	}
	hop3 := roundTrip(t, dir, "float3", hop2, CodecZstd)
	if !equalishFacts(hop2, hop3) {
		t.Fatalf("float encoding not stable across a codec change")
	}
}

func TestLegacySimpleColumnReadsIntegerAndDecimalSpellings(t *testing.T) {
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	// Original SimpleColumn uses the literal spelling for type identity.
	const legacy = "1\nlegacy_numeric 2 2\n\"integer\"\n\"decimal\"\n2\n2.0\n"
	if _, err := io.WriteString(writer, legacy); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "legacy"+ExtGzip)
	if err := os.WriteFile(path, compressed.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	facts, err := Read(path)
	if err != nil || len(facts) != 2 {
		t.Fatalf("Read = %v, %v; want both legacy rows", facts, err)
	}
	if integer, decimal := facts[0].Args[1], facts[1].Args[1]; integer != int64(2) || decimal != float64(2) {
		t.Errorf("decoded integer %v (%T) and decimal %v (%T)", integer, integer, decimal, decimal)
	}
}

// Pins the deliberate divergence from core.baseTermToValue documented on
// factsnap.baseTermToValue: names come back as MangleAtom so deep paths do not
// silently degrade to string constants on the next hop.
func TestNameConstant_WhenRoundTripped_ShouldStayMangleAtom(t *testing.T) {
	dir := t.TempDir()
	facts := []types.Fact{
		{Predicate: "role", Args: []any{types.MangleAtom("/coder")}},
		{Predicate: "role", Args: []any{types.MangleAtom("/a/b/c.go")}},
	}
	hop1 := roundTrip(t, dir, "names1", facts, CodecGzip)
	for _, f := range hop1 {
		if _, ok := f.Args[0].(types.MangleAtom); !ok {
			t.Fatalf("name constant came back as %#v (%T), want types.MangleAtom", f.Args[0], f.Args[0])
		}
	}
	hop2 := roundTrip(t, dir, "names2", hop1, CodecGzip)
	if !equalishFacts(hop1, hop2) {
		t.Fatalf("name constants not stable across a second hop: %#v vs %#v", hop1, hop2)
	}
	for _, f := range hop2 {
		if _, ok := f.Args[0].(types.MangleAtom); !ok {
			t.Fatalf("hop 2 lost the name constant: %#v (%T)", f.Args[0], f.Args[0])
		}
	}
}

func TestVerifyWithSidecar_WhenNoSidecar_ShouldReportAbsent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snap.gz")

	// Create dummy snapshot without sidecar
	if err := os.WriteFile(path, []byte("data"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	if present, err := VerifyWithSidecar(path); err != nil || present {
		t.Errorf("VerifyWithSidecar = %v, %v; want false, nil", present, err)
	}
}

func TestVerifyWithSidecar_WhenSidecarMatches_ShouldReportPresent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snap.gz")
	data := []byte("test data")

	// Create snapshot
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Create matching sidecar
	sum := sha256.Sum256(data)
	hashStr := hex.EncodeToString(sum[:])
	if err := os.WriteFile(path+ExtSHA256, []byte(hashStr), 0o644); err != nil {
		t.Fatalf("WriteFile sidecar: %v", err)
	}

	if present, err := VerifyWithSidecar(path); err != nil || !present {
		t.Errorf("VerifyWithSidecar = %v, %v; want true, nil", present, err)
	}
}

func TestVerifyWithSidecar_WhenSidecarMismatch_ShouldReturnErrIntegrity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snap.gz")

	// Create snapshot
	if err := os.WriteFile(path, []byte("actual data"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Create mismatched sidecar
	if err := os.WriteFile(path+ExtSHA256, []byte("badhash"), 0o644); err != nil {
		t.Fatalf("WriteFile sidecar: %v", err)
	}

	_, err := VerifyWithSidecar(path)
	if !errors.Is(err, ErrIntegrity) {
		t.Errorf("Expected ErrIntegrity, got %v", err)
	}
}

func TestVerifyWithSidecar_WhenFileMissing_ShouldReturnError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "missing.gz")

	_, err := VerifyWithSidecar(path)
	if err == nil {
		t.Errorf("Expected error for missing file, got nil")
	}
}

func TestCodecName_WhenAllCodecs_ShouldRenderExpectedStrings(t *testing.T) {
	cases := []struct {
		codec Codec
		want  string
	}{
		{CodecGzip, "gzip"},
		{CodecZstd, "zstd"},
		{CodecAuto, "auto"},
		{Codec(999), "json"},
		{Codec(-1), "json"},
	}
	for _, tc := range cases {
		if got := CodecName(tc.codec); got != tc.want {
			t.Errorf("CodecName(%d) = %q, want %q", int(tc.codec), got, tc.want)
		}
	}
}

func TestCollectFacts_WhenStoreNil_ShouldReturnError(t *testing.T) {
	if _, err := collectFacts(nil); err == nil {
		t.Fatal("expected error for nil store, got nil")
	} else if !strings.Contains(err.Error(), "nil store") {
		t.Fatalf("expected nil store error, got %v", err)
	}
}

func TestVerifyWithSidecar_WhenSidecarEmpty_ShouldReturnErrIntegrity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snap.sc.gz")
	if err := os.WriteFile(path, []byte("data"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.WriteFile(path+ExtSHA256, []byte{}, 0o644); err != nil {
		t.Fatalf("WriteFile sidecar: %v", err)
	}
	if _, err := VerifyWithSidecar(path); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("expected ErrIntegrity for empty sidecar, got %v", err)
	}
}

func TestVerifyWithSidecar_WhenSidecarIsDirectory_ShouldReturnReadError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snap.sc.gz")
	if err := os.WriteFile(path, []byte("data"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.Mkdir(path+ExtSHA256, 0o755); err != nil {
		t.Fatalf("Mkdir sidecar: %v", err)
	}
	_, err := VerifyWithSidecar(path)
	if err == nil {
		t.Fatal("expected error when sidecar is a directory, got nil")
	}
	if errors.Is(err, ErrIntegrity) {
		t.Fatalf("directory sidecar should be a read error, not ErrIntegrity: %v", err)
	}
}

func TestRead_WhenMagicCorruptWithoutSidecar_ShouldReturnDecodeError(t *testing.T) {
	dir := t.TempDir()
	gzPath := filepath.Join(dir, "corrupt.sc.gz")
	if err := os.WriteFile(gzPath, []byte{0x1f, 0x8b, 0x00, 0x01, 0x02, 0x03}, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := Read(gzPath); err == nil {
		t.Fatal("expected gzip decode error, got nil")
	} else if errors.Is(err, ErrIntegrity) {
		t.Fatalf("corrupt gzip without sidecar should decode-fail, not integrity-fail: %v", err)
	} else if !strings.Contains(err.Error(), "gzip decode") {
		t.Fatalf("expected gzip decode error, got %v", err)
	}
	zstPath := filepath.Join(dir, "corrupt.sc.zst")
	if err := os.WriteFile(zstPath, []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x01, 0x02}, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := Read(zstPath); err == nil {
		t.Fatal("expected zstd decode error, got nil")
	} else if errors.Is(err, ErrIntegrity) {
		t.Fatalf("corrupt zstd without sidecar should decode-fail, not integrity-fail: %v", err)
	} else if !strings.Contains(err.Error(), "zstd decode") {
		t.Fatalf("expected zstd decode error, got %v", err)
	}
}

func TestRead_WhenFileMissing_ShouldReturnReadError(t *testing.T) {
	dir := t.TempDir()
	if _, err := Read(filepath.Join(dir, "missing.sc.gz")); err == nil {
		t.Fatal("expected error for missing snapshot, got nil")
	} else if !strings.Contains(err.Error(), "read") {
		t.Fatalf("expected read error, got %v", err)
	}
}

func TestWritePath_WhenFactToAtomFails_ShouldReturnErrorAndLeaveNoFile(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "bad")
	facts := []types.Fact{{Predicate: "", Args: []any{"a"}}}
	if _, err := WritePath(base, facts, Options{}); err == nil {
		t.Fatal("expected ToAtom error for empty predicate, got nil")
	} else if !strings.Contains(err.Error(), "to atom") {
		t.Fatalf("expected to-atom error, got %v", err)
	}
	if _, statErr := os.Stat(CanonicalPath(base, CodecGzip)); statErr == nil {
		t.Fatal("no snapshot file should remain after a ToAtom failure")
	}
}

func TestWriteFileAtomic_WhenWriterFails_ShouldReturnErrorAndLeaveNoFile(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "dest.sc.gz")
	err := writeFileAtomic(dest, func(w io.Writer) error {
		return errors.New("boom")
	})
	if err == nil {
		t.Fatal("expected writer error, got nil")
	} else if !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected boom error, got %v", err)
	}
	if _, statErr := os.Stat(dest); statErr == nil {
		t.Fatal("destination should not exist after writer failure")
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		t.Fatalf("readdir: %v", readErr)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

func TestSnapshotRetainsBothQuotedStringAndSameSpellingName(t *testing.T) {
	want := types.Fact{Predicate: "typed", Args: []any{types.MangleAtom("/same"), types.MangleString("/same")}}
	wantAtom, err := want.ToAtom()
	if err != nil {
		t.Fatal(err)
	}
	for name, codec := range map[string]Codec{"gzip": CodecGzip, "zstd": CodecZstd} {
		t.Run(name, func(t *testing.T) {
			path, err := WritePath(filepath.Join(t.TempDir(), "typed"), []types.Fact{want}, Options{Codec: codec})
			if err != nil {
				t.Fatal(err)
			}
			got, err := Read(path)
			if err != nil || len(got) != 1 {
				t.Fatalf("read returned %v, %v", got, err)
			}
			atom, err := got[0].ToAtom()
			if err != nil || !atom.Equals(wantAtom) {
				t.Fatalf("round trip changed %s to %s (%v)", wantAtom, atom, err)
			}
		})
	}
}

func TestReadAndVerifyWaitForSnapshotChecksumPublication(t *testing.T) {
	oldPath, err := WritePath(filepath.Join(t.TempDir(), "target"), sampleFacts(1), Options{})
	if err != nil {
		t.Fatal(err)
	}
	newPath, err := WritePath(filepath.Join(t.TempDir(), "replace"), sampleFacts(2), Options{})
	if err != nil {
		t.Fatal(err)
	}
	newBytes, err := os.ReadFile(newPath)
	if err != nil {
		t.Fatal(err)
	}
	newSum, err := os.ReadFile(newPath + ExtSHA256)
	if err != nil {
		t.Fatal(err)
	}

	// Pause an in-process publication between its two atomic file updates.
	release := lockPath(oldPath)
	defer func() {
		if release != nil {
			release()
		}
	}()
	if err := os.WriteFile(oldPath, newBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	readDone := make(chan error, 1)
	verifyDone := make(chan error, 1)
	go func() {
		_, err := Read(oldPath)
		readDone <- err
	}()
	go func() {
		present, err := VerifyWithSidecar(oldPath)
		if err == nil && !present {
			err = errors.New("missing checksum after publication")
		}
		verifyDone <- err
	}()
	select {
	case err := <-readDone:
		t.Fatalf("reader finished during publication: %v", err)
	case err := <-verifyDone:
		t.Fatalf("verifier finished during publication: %v", err)
	case <-time.After(10 * time.Millisecond):
	}
	if err := os.WriteFile(oldPath+ExtSHA256, newSum, 0o644); err != nil {
		t.Fatal(err)
	}
	release()
	release = nil
	if err := <-readDone; err != nil {
		t.Errorf("read after publication: %v", err)
	}
	if err := <-verifyDone; err != nil {
		t.Errorf("verify after publication: %v", err)
	}
}

func BenchmarkVerifyWithSidecar16MiB(b *testing.B) {
	// The checksum-only entry point intentionally treats the payload as bytes.
	path := filepath.Join(b.TempDir(), "fixture.sc.gz")
	data := bytes.Repeat([]byte("fixture!"), 2<<20)
	if err := os.WriteFile(path, data, 0600); err != nil {
		b.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if err := os.WriteFile(path+ExtSHA256, []byte(hex.EncodeToString(sum[:])), 0600); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		if present, err := VerifyWithSidecar(path); err != nil || !present {
			b.Fatalf("VerifyWithSidecar = %t, %v", present, err)
		}
	}
}

func TestSnapshotScalarSourcePreservesOrRejectsBeforePublication(t *testing.T) {
	for name, codec := range map[string]Codec{"gzip": CodecGzip, "zstd": CodecZstd} {
		t.Run(name, func(t *testing.T) {
			base := filepath.Join(t.TempDir(), "retained")
			args := []any{types.MangleString("a\rb\r\nc"), types.MangleAtom("/a/b/c"), time.Unix(0, -1)}
			previous := types.Fact{Predicate: "observed", Args: args}
			path, err := WritePath(base, []types.Fact{previous}, Options{Codec: codec})
			if err != nil {
				t.Fatal(err)
			}
			for _, bad := range []any{types.MangleAtom("/a,b"), types.MangleString(string([]byte{0xff})), time.Time{}} {
				next := types.Fact{Predicate: "observed", Args: []any{bad}}
				if _, err := WritePath(base, []types.Fact{next}, Options{Codec: codec}); err == nil {
					t.Fatalf("published unrepresentable %T(%v)", bad, bad)
				}
			}
			got, err := Read(path)
			if err != nil || len(got) != 1 {
				t.Fatalf("read previous snapshot: %v, %v", got, err)
			}
			wantAtom, err := previous.ToAtom()
			if err != nil {
				t.Fatal(err)
			}
			gotAtom, err := got[0].ToAtom()
			if err != nil || !gotAtom.Equals(wantAtom) {
				t.Fatalf("original typed snapshot changed: %v, %v", gotAtom, err)
			}
		})
	}
}
