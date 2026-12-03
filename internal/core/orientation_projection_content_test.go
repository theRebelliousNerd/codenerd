package core

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"codenerd/internal/atomicfile"
)

func TestOrientationProjectionReadsCurrentBytesWithIdenticalStat(t *testing.T) {
	const old = "Decl oriented_head(Head) bound [/string].\noriented_head(\"old\").\n"
	updated := strings.Replace(old, `"old"`, `"new"`, 1)
	for _, change := range []string{"in_place", "replace"} {
		t.Run(change, func(t *testing.T) {
			ws := t.TempDir()
			path := writeProjection(t, ws, old)
			when := time.Unix(1_700_000_000, 0)
			if err := os.Chtimes(path, when, when); err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			_, rows, err := loadOrientationProjection(path)
			if err != nil || !reflect.DeepEqual(rows, []Fact{{Predicate: "oriented_head", Args: []any{"old"}}}) {
				t.Fatalf("initial projection = %v, %v", rows, err)
			}
			write := os.WriteFile
			if change == "replace" {
				write = atomicfile.WriteFile
			}
			if err := write(path, []byte(updated), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, when, when); err != nil {
				t.Fatal(err)
			}
			after, err := os.Stat(path)
			if err != nil || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
				t.Fatalf("size and time must match the original projection: %v", err)
			}
			k, err := NewRealKernelWithWorkspace(ws)
			if err != nil {
				t.Fatal(err)
			}
			got, err := k.Query("oriented_head")
			want := []Fact{{Predicate: "oriented_head", Args: []any{"new"}}}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("booted orientation = %v, %v; want %v", got, err, want)
			}
		})
	}
}

func TestOrientationProjectionReparsesDamagedCachedRow(t *testing.T) {
	path := writeProjection(t, t.TempDir(), projectionFixture)
	decls, want, err := loadOrientationProjection(path)
	if err != nil {
		t.Fatal(err)
	}
	cache := projectionCachePath(path)
	data, err := os.ReadFile(cache)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(data, []byte("abc123")) != 1 {
		t.Fatal("expected one cached head value")
	}
	changed := bytes.Replace(data, []byte("abc123"), []byte("abc124"), 1)
	if err := os.WriteFile(cache, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	orientationProjectionCacheMu.Lock()
	delete(orientationProjectionCache, path)
	orientationProjectionCacheMu.Unlock()
	d, got, err := loadOrientationProjection(path)
	if err != nil || d != decls || !reflect.DeepEqual(got, want) {
		t.Fatalf("reopened projection = %q %v, %v; original rows %v", d, got, err, want)
	}
	repaired, err := os.ReadFile(cache)
	if err != nil || !bytes.Equal(repaired, data) {
		t.Fatalf("cache was not rebuilt from the unchanged source: %v", err)
	}
}

// The v1 writer stored this source digest and a single oriented_head row
// without an integrity check on the parsed result.
func TestOrientationProjectionRebuildsPreviousCacheFormat(t *testing.T) {
	const source = "Decl oriented_head(Head) bound [/string].\noriented_head(\"old\").\n"
	const previousCache = "434e4f5250524a314d8f453ef12c2bb7f581f99eb8948020cf48e29edd036ea7e5a03cab9223b1042a4465636c206f7269656e7465645f6865616428486561642920626f756e64205b2f737472696e675d2e0a010d6f7269656e7465645f68656164060102036f6c64"
	path := writeProjection(t, t.TempDir(), source)
	legacy, err := hex.DecodeString(previousCache)
	if err != nil {
		t.Fatal(err)
	}
	cache := projectionCachePath(path)
	if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cache, legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	_, got, err := loadOrientationProjection(path)
	want := []Fact{{Predicate: "oriented_head", Args: []any{"old"}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("legacy cache reload = %v, %v; want %v", got, err, want)
	}
	data, err := os.ReadFile(cache)
	if err != nil || !bytes.HasPrefix(data, projectionCacheMagic) || bytes.Equal(data, legacy) {
		t.Fatalf("expected a rebuilt projection cache: %v", err)
	}
}

func TestOrientationProjectionConcurrentCallersOwnTheirRows(t *testing.T) {
	path := writeProjection(t, t.TempDir(), projectionFixture)
	want, err := parseProjectionText(path, []byte(projectionFixture))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Go(func() {
			<-start
			_, got, err := loadOrientationProjection(path)
			if err != nil || !reflect.DeepEqual(got, want.facts) {
				t.Errorf("initial rows = %v, %v", got, err)
				return
			}
			got[0].Args[0] = "changed-head"
			got[0].Args = append(got[0].Args, "extra")
			if !reflect.DeepEqual(got[1], want.facts[1]) {
				t.Errorf("append changed neighboring row: %v", got[1])
			}
		})
	}
	close(start)
	wg.Wait()
	_, got, err := loadOrientationProjection(path)
	if err != nil || !reflect.DeepEqual(got, want.facts) {
		t.Fatalf("cached source rows = %v, %v", got, err)
	}
}

func BenchmarkOrientationProjectionWarmLoad(b *testing.B) {
	dir := filepath.Join(b.TempDir(), ".nerd", "orientation")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		b.Fatal(err)
	}
	var input strings.Builder
	for i := range 12000 {
		input.WriteString(`oriented_document("Docs/source_` + strconv.Itoa(i) + `.md", "fixed-digest-for-this-file").` + "\n")
	}
	path := filepath.Join(dir, "orientation.mg")
	if err := os.WriteFile(path, []byte(input.String()), 0o644); err != nil {
		b.Fatal(err)
	}
	if _, _, err := loadOrientationProjection(path); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.SetBytes(int64(input.Len()))
	for b.Loop() {
		if _, facts, err := loadOrientationProjection(path); err != nil || len(facts) != 12000 {
			b.Fatalf("warm projection rows = %d, %v", len(facts), err)
		}
	}
}
