package retain

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestStableOrdinaryRetainedHandle(t *testing.T) {
	for _, tc := range []struct{ prefix, kind, payload, id string }{
		{"mcp:h:", "server/read", `{"line":"hello"}`, "mcp:h:7509b3f3a7cf"},
		{"obs:kn:", "knowledge_row", "line one\x00line two", "obs:kn:1f1ab8fff51f"},
	} {
		store := New(Config{Prefix: tc.prefix})
		id := store.Mint(tc.kind, []byte(tc.payload))
		if id != tc.id {
			t.Fatalf("%s handle = %q, want %q", tc.kind, id, tc.id)
		}
		kind, read, err := store.Get(id)
		if err != nil || kind != tc.kind || !bytes.Equal(read, []byte(tc.payload)) {
			t.Fatalf("%s reopened as %q %q, %v", id, kind, read, err)
		}
	}
}

func TestExpiryThenCapacityKeepsCallbackOrderAndAllowsMutatingStore(t *testing.T) {
	for _, nondecreasing := range []bool{false, true} {
		store := New(Config{MaxEntries: 6, MaxBytes: 10, TTL: time.Minute})
		now := time.Now()
		clock := func() time.Time { return now }
		if nondecreasing {
			store.now = clock // exercise the ordinary ordering with a controlled advancing clock
		} else {
			store.SetClock(clock)
		}
		staleA := store.Mint("k", []byte("a"))
		staleB := store.Mint("k", []byte("b"))
		now = now.Add(time.Second)
		old := store.Mint("k", []byte("old"))
		now = now.Add(time.Minute - 2*time.Second)
		live := store.Mint("k", []byte("live"))
		now = now.Add(time.Second)
		if _, _, err := store.Get(staleA); err != nil {
			t.Fatal("exactly one TTL old was expired", err)
		}
		now = now.Add(time.Nanosecond)
		want := []string{staleA, staleB}
		slices.Sort(want)
		want = append(want, old)
		var dropped []string
		store.SetEvictionHook(func(id string) {
			dropped = append(dropped, id)
			if _, _, err := store.Get(id); !errors.Is(err, ErrNotFound) {
				t.Fatalf("hook ran before %s was removed: %v", id, err)
			}
			if got := store.Mint("k", []byte("live")); got != live {
				t.Fatalf("re-entrant refresh minted %q, want %q", got, live)
			}
		})
		store.Mint("k", []byte("latest"))
		if !reflect.DeepEqual(dropped, want) {
			t.Fatalf("nondecreasing %t: notifications %v, want %v", nondecreasing, dropped, want)
		}
	}
}

func TestInjectedClockMayMoveBackwardBeforeExpiry(t *testing.T) {
	store := New(Config{TTL: time.Minute})
	now := time.Now()
	store.SetClock(func() time.Time { return now })
	late := store.Mint("k", []byte("late"))
	now = now.Add(-2 * time.Minute)
	early := store.Mint("k", []byte("early"))
	now = now.Add(time.Minute + time.Second)
	fresh := store.Mint("k", []byte("fresh"))
	if _, _, err := store.Get(early); !errors.Is(err, ErrNotFound) {
		t.Fatalf("older timestamp survived batch expiry: %v", err)
	}
	for _, id := range []string{late, fresh} {
		if _, _, err := store.Get(id); err != nil {
			t.Fatalf("unexpected expiry of %s: %v", id, err)
		}
	}
}

func TestRefreshChangesExpiryOrderWhileGetOnlyChangesUseOrder(t *testing.T) {
	store := New(Config{TTL: time.Minute})
	now := time.Now()
	store.now = func() time.Time { return now }
	first := store.Mint("k", []byte("first"))
	now = now.Add(20 * time.Second)
	second := store.Mint("k", []byte("second"))
	now = now.Add(20 * time.Second)
	if refreshed := store.Mint("k", []byte("first")); refreshed != first {
		t.Fatalf("refresh minted %q, want %q", refreshed, first)
	}
	now = now.Add(40 * time.Second)
	if _, _, err := store.Get(second); err != nil {
		t.Fatalf("entry exactly one TTL old: %v", err)
	}
	now = now.Add(time.Nanosecond)
	store.Mint("k", []byte("third"))
	if _, _, err := store.Get(second); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get should not refresh lifetime: %v", err)
	}
	if _, _, err := store.Get(first); err != nil {
		t.Fatalf("refreshed entry expired: %v", err)
	}
}

func TestRetainedKindAndBinaryContentStayDistinct(t *testing.T) {
	store := New(Config{})
	observations := []struct{ kind, payload string }{
		{"note", "short\x00section"},
		{"note\x00short", "section"},
	}
	ids := make([]string, len(observations))
	for i, observation := range observations {
		ids[i] = store.Mint(observation.kind, []byte(observation.payload))
	}
	if ids[0] == "" || ids[1] == "" || ids[0] == ids[1] {
		t.Fatalf("distinct binary observations minted %q", ids)
	}
	for i, observation := range observations {
		kind, payload, err := store.Get(ids[i])
		if err != nil || kind != observation.kind || string(payload) != observation.payload {
			t.Fatalf("read %q: %q %q, %v", ids[i], kind, payload, err)
		}
	}
}

func TestOccupiedIDCannotRefreshDistinctObservation(t *testing.T) {
	store, now := testStore(t, Config{TTL: time.Minute})
	id := store.Mint("note", []byte("first"))
	*now = now.Add(40 * time.Second)

	got, evicted, hook := store.mintLocked("note", []byte("second"), id)
	if got != "" || len(evicted) != 0 || hook != nil {
		t.Fatalf("occupied key changed retention: id %q, evicted %v", got, evicted)
	}
	kind, payload, err := store.Get(id)
	if err != nil || kind != "note" || string(payload) != "first" {
		t.Fatalf("occupied key did not retain the original: %q %q, %v", kind, payload, err)
	}
	*now = now.Add(21 * time.Second)
	if _, _, err := store.Get(id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("distinct observation refreshed the original: %v", err)
	}
}
