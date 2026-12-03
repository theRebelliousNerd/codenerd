package retain

import (
	"encoding/binary"
	"testing"
	"time"
)

func BenchmarkRetentionMint(b *testing.B) {
	for _, shape := range []struct {
		name             string
		maxEntries, fill int
		sparse           bool
	}{
		{"DefaultSaturated", DefaultConfig().MaxEntries, DefaultConfig().MaxEntries, false},
		{"LargeSparse", 4096, 128, true},
		{"LargeSaturated", 4096, 4096, false},
	} {
		b.Run(shape.name, func(b *testing.B) {
			var payload [96]byte
			var counter uint64
			fill := func() *Store {
				store := New(Config{MaxEntries: shape.maxEntries})
				for range shape.fill {
					binary.LittleEndian.PutUint64(payload[:], counter)
					counter++
					store.Mint("code_search", payload[:])
				}
				return store
			}
			store := fill()
			run := 0
			b.ReportAllocs()
			for b.Loop() {
				if shape.sparse && run == 128 {
					b.StopTimer()
					store = fill()
					b.StartTimer()
					run = 0
				}
				binary.LittleEndian.PutUint64(payload[:], counter)
				counter++
				if store.Mint("code_search", payload[:]) == "" {
					b.Fatal("no handle")
				}
				run++
			}
		})
	}
}

func BenchmarkRetentionExpiresOneAtATime(b *testing.B) {
	const count = 4096
	store := New(Config{MaxEntries: count, TTL: count * time.Second})
	now := time.Now()
	// Exercise the ordinary nondecreasing-clock branch without sleeping.
	store.now = func() time.Time { return now }
	var payload [96]byte
	for i := range count {
		binary.LittleEndian.PutUint64(payload[:], uint64(i))
		store.Mint("code_search", payload[:])
		now = now.Add(time.Second)
	}
	b.ReportAllocs()
	i := uint64(count)
	for b.Loop() {
		now = now.Add(time.Second)
		binary.LittleEndian.PutUint64(payload[:], i)
		i++
		if store.Mint("code_search", payload[:]) == "" {
			b.Fatal("no handle")
		}
	}
}

func BenchmarkRetentionOversize(b *testing.B) {
	store := New(Config{MaxBytes: 64 << 10})
	payload := make([]byte, 4<<20)
	b.ReportAllocs()
	for b.Loop() {
		if store.Mint("knowledge_row", payload) != "" {
			b.Fatal("oversize produced a handle")
		}
	}
}

func BenchmarkRetentionReadAndRemint(b *testing.B) {
	for _, operation := range []string{"Get", "Remint"} {
		b.Run(operation, func(b *testing.B) {
			store := New(Config{})
			payload := make([]byte, 4096)
			keys := make([]string, DefaultConfig().MaxEntries)
			for i := range keys {
				binary.LittleEndian.PutUint64(payload, uint64(i))
				keys[i] = store.Mint("server/read", payload)
			}
			i := 0
			b.ReportAllocs()
			for b.Loop() {
				index := i % len(keys)
				if operation == "Get" {
					if _, _, err := store.Get(keys[index]); err != nil {
						b.Fatal(err)
					}
				} else {
					binary.LittleEndian.PutUint64(payload, uint64(index))
					if store.Mint("server/read", payload) != keys[index] {
						b.Fatal("remint changed ID")
					}
				}
				i++
			}
		})
	}
}
