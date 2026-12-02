package autopoiesis

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestHashGeneratedBinary_ReadErrorsHaveNoDigest(t *testing.T) {
	dir := t.TempDir()
	if digest, err := hashGeneratedBinary(filepath.Join(dir, "missing")); digest != "" || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing artifact: got digest %q, error %v", digest, err)
	}
	if digest, err := hashGeneratedBinary(dir); digest != "" || err == nil {
		t.Errorf("directory artifact: got digest %q, error %v", digest, err)
	}
}

func BenchmarkHashGeneratedBinary(b *testing.B) {
	for _, size := range []struct {
		name  string
		bytes int64
	}{
		{name: "1MiB", bytes: 1 << 20},
		{name: "32MiB", bytes: 32 << 20},
	} {
		path := filepath.Join(b.TempDir(), "artifact")
		if err := os.WriteFile(path, nil, 0600); err != nil {
			b.Fatal(err)
		}
		if err := os.Truncate(path, size.bytes); err != nil {
			b.Fatal(err)
		}
		b.Run(size.name+"/ReadFile", func(b *testing.B) {
			b.SetBytes(size.bytes)
			b.ReportAllocs()
			for b.Loop() {
				data, err := os.ReadFile(path)
				if err != nil {
					b.Fatal(err)
				}
				digest := sha256.Sum256(data)
				_ = hex.EncodeToString(digest[:])
			}
		})
		b.Run(size.name+"/Streaming", func(b *testing.B) {
			b.SetBytes(size.bytes)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := hashGeneratedBinary(path); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
