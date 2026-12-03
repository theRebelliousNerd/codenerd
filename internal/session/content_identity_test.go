package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func expectedFileIdentity(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func TestContentIdentityKeepsExactBytesAndReadOutcomes(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "attachment.bin")
	if id, ok := contentIdentity(path); id != identityAbsent || !ok {
		t.Fatalf("missing path identity = %q, %v", id, ok)
	}
	if id, ok := contentIdentity(root); id != "" || ok {
		t.Fatalf("unreadable directory data yielded %q, %v", id, ok)
	}
	for _, size := range []int{0, 1, 32767, 32768, 32769, (1 << 20) + 3} {
		data := bytes.Repeat([]byte{0xd1, 0, 0x7f}, size/3+1)[:size]
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		want := expectedFileIdentity(data)
		if got, ok := contentIdentity(path); !ok || got != want {
			t.Fatalf("%d bytes = %q, %v, want %s", size, got, ok, want)
		}
	}
}

func TestConcurrentContentIdentityReadsRemainIndependent(t *testing.T) {
	for i := 0; i < 8; i++ {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			data := bytes.Repeat([]byte{byte(i), 177}, 60_000+i*271)
			path := filepath.Join(t.TempDir(), "data")
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			want := expectedFileIdentity(data)
			for range 12 {
				if got, ok := contentIdentity(path); !ok || got != want {
					t.Fatalf("identity %q, %v, want %s", got, ok, want)
				}
			}
		})
	}
}

func BenchmarkSessionContentIdentity(b *testing.B) {
	for _, size := range []int{128, 4096, 1 << 20, 8 << 20} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			data := bytes.Repeat([]byte{'A', 0, 127}, size/3+1)[:size]
			path := filepath.Join(b.TempDir(), "data")
			if err := os.WriteFile(path, data, 0o600); err != nil {
				b.Fatal(err)
			}
			want := expectedFileIdentity(data)
			b.SetBytes(int64(size))
			b.ReportAllocs()
			for b.Loop() {
				if got, ok := contentIdentity(path); !ok || got != want {
					b.Fatalf("received %q, %v, want %s", got, ok, want)
				}
			}
		})
	}
}
