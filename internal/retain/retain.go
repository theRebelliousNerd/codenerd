// Package retain holds recent observation payloads so an elided result can be
// reopened exactly, without re-running the operation that produced it.
//
// It exists as its own package because the MCP control plane already solved
// this problem well and the answer is not MCP-specific. A code-search result
// shown as symbols and dependency edges, a file read shown as the lines around
// an edit, a subagent's return shown as findings rather than a transcript --
// each wants to hand back a shaped view and keep the rest reachable. Building a
// second retention layer beside this one is how two mechanisms end up with two
// eviction policies and two ways to expire a citation.
//
// The payload is RETAINED rather than re-derived, and that is the whole point.
// Re-running an observation to expand it is defensible only when the operation
// is a pure read of live state. It is not defensible in general: the call
// behind a handle may have created a pull request, charged a card, or deleted a
// branch. "Show me the rest of what you already told me" must never be a second
// side effect, and the only way to guarantee that is to keep the bytes.
//
// Re-running is also wrong for a subtler reason that survives even for pure
// reads: the expansion would show a different world from the one the reasoning
// was built on. An agent that cited line 40 of a file and then expanded to find
// different content has been handed a contradiction it cannot diagnose.
package retain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Config bounds retention. All three limits apply at once, because they fail
// differently: entries bound a flood of tiny results, bytes bound one enormous
// result, and TTL bounds a long session that touches neither ceiling.
type Config struct {
	MaxEntries int
	MaxBytes   int
	TTL        time.Duration

	// Prefix marks a minted id as redeemable, so a model can recognise one in a
	// result without being told what it is. Each caller uses its own, which
	// also means an id from one store is visibly not an id from another.
	Prefix string
}

// DefaultConfig sizes retention for a working session.
//
// 8 MB is roughly the largest total a long agent session plausibly needs to
// hold open at once, and is small enough that it never competes with the
// process for memory that matters.
func DefaultConfig() Config {
	return Config{
		MaxEntries: 256,
		MaxBytes:   8 << 20,
		TTL:        6 * time.Hour,
		Prefix:     "h:",
	}
}

// ErrNotFound is returned for an unknown or expired id. It is distinct because
// the caller's correct response differs from every other failure: re-run the
// original operation, do not retry the expansion.
var ErrNotFound = errors.New("retained payload not found or expired")

type entry struct {
	id      string
	kind    string
	payload []byte
	created time.Time
	links   [orderCount]entryLinks
}

type entryLinks struct {
	prev, next *entry
}

const (
	useOrder = iota
	creationOrder
	orderCount
)

// An entry belongs to both orders independently. Each index stores the
// same entries without allocating separate list nodes.
type entryOrder struct {
	first, last *entry
}

func (o *entryOrder) append(e *entry, order int) {
	e.links[order] = entryLinks{prev: o.last}
	if o.last == nil {
		o.first = e
	} else {
		o.last.links[order].next = e
	}
	o.last = e
}

func (o *entryOrder) remove(e *entry, order int) {
	links := e.links[order]
	if links.prev == nil {
		o.first = links.next
	} else {
		links.prev.links[order].next = links.next
	}
	if links.next == nil {
		o.last = links.prev
	} else {
		links.next.links[order].prev = links.prev
	}
	e.links[order] = entryLinks{}
}

func (o *entryOrder) promote(e *entry, order int) {
	if e != o.last {
		o.remove(e, order)
		o.append(e, order)
	}
}

// Store retains recent payloads under content-addressed ids.
type Store struct {
	mu       sync.Mutex
	cfg      Config
	entries  map[string]*entry
	curBytes int
	order    [orderCount]entryOrder

	// onEvict is called for every id the store drops. Eviction is the one
	// moment a published handle becomes a lie: a caller would go on offering an
	// expansion of bytes that no longer exist, and the agent would spend a turn
	// discovering that.
	onEvict func(id string)

	// now is injectable so TTL behaviour is testable without sleeping.
	now func() time.Time
	// An injected clock need not advance monotonically, unlike time.Now.
	clockInjected bool
}

// New creates a store. A zero or negative limit falls back to the default for
// that axis rather than meaning "unbounded": an unbounded retention store is a
// memory leak with a friendly name.
func New(cfg Config) *Store {
	def := DefaultConfig()
	if cfg.MaxEntries <= 0 {
		cfg.MaxEntries = def.MaxEntries
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = def.MaxBytes
	}
	if cfg.TTL <= 0 {
		cfg.TTL = def.TTL
	}
	if cfg.Prefix == "" {
		cfg.Prefix = def.Prefix
	}
	return &Store{cfg: cfg, entries: make(map[string]*entry), now: time.Now}
}

// SetEvictionHook installs the callback fired when an id is dropped.
func (s *Store) SetEvictionHook(fn func(id string)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onEvict = fn
}

// SetClock replaces the time source. For tests only.
func (s *Store) SetClock(now func() time.Time) {
	if s == nil || now == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
	s.clockInjected = true
}

// Mint stores a payload and returns its id, or "" when nothing was stored.
//
// The id is content-addressed over (kind, payload), so an operation repeated
// with the same answer yields the same id and is stored once. That is not only
// a saving: an id quoted back from an earlier turn still resolves if the same
// result is still live, which is exactly the case where an agent would
// otherwise be told its own citation had expired.
func (s *Store) Mint(kind string, payload []byte) string {
	// An oversized result must leave existing citations alone. Check before
	// hashing: callers can have much larger blobs than the retention limit.
	if s == nil || len(payload) == 0 || len(payload) > s.cfg.MaxBytes {
		return ""
	}
	id := retainedID(s.cfg.Prefix, kind, payload)

	// The eviction hook can reach arbitrary caller code, so it is collected
	// under the lock and fired after it. Calling out while holding a store
	// mutex is how a deadlock gets built.
	minted, evicted, hook := s.mintLocked(kind, payload, id)
	notify(hook, evicted)
	return minted
}

func retainedID(prefix, kind string, payload []byte) string {
	var digest [sha256.Size]byte
	if strings.IndexByte(kind, 0) < 0 {
		sum := sha256.New()
		sum.Write([]byte(kind))
		sum.Write([]byte{0})
		sum.Write(payload)
		sum.Sum(digest[:0])
	} else {
		digest = binaryKindDigest(kind, payload)
	}
	var id [12]byte
	hex.Encode(id[:], digest[:6])
	return prefix + string(id[:])
}

func binaryKindDigest(kind string, payload []byte) [sha256.Size]byte {
	// The legacy framing always has a NUL. Hex pairs separated by a
	// colon form a disjoint encoding for kinds containing that delimiter.
	sum := sha256.New()
	sum.Write([]byte("retain:"))
	encoder := hex.NewEncoder(sum)
	encoder.Write([]byte(kind))
	sum.Write([]byte{':'})
	encoder.Write(payload)
	var digest [sha256.Size]byte
	sum.Sum(digest[:0])
	return digest
}

func (s *Store) mintLocked(kind string, payload []byte, id string) (string, []string, func(string)) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	if existing, ok := s.entries[id]; ok {
		// A shortened digest is a handle spelling, not proof of identity.
		// A distinct observation may not refresh or replace an issued handle.
		if existing.kind != kind || !bytes.Equal(existing.payload, payload) {
			return "", nil, nil
		}
		// A re-mint hands the id out again, so its lifetime starts again:
		// Get expires by created, and a handle printed now that expired on
		// its first recall -- the entry being older than the TTL -- is a
		// lie told at the moment of printing.
		existing.created = now
		s.order[useOrder].promote(existing, useOrder)
		s.order[creationOrder].promote(existing, creationOrder)
		return id, nil, nil
	}

	// Copy: the caller's buffer may be reused or truncated after this returns,
	// and a handle that silently rots is worse than no handle.
	stored := bytes.Clone(payload)
	e := &entry{id: id, kind: kind, payload: stored, created: now}
	s.entries[id] = e
	s.order[useOrder].append(e, useOrder)
	s.order[creationOrder].append(e, creationOrder)
	s.curBytes += len(stored)
	return id, s.evictLocked(now), s.onEvict
}

// Get returns the retained payload and the kind it was minted under.
//
// A read promotes the entry, so a repeatedly reopened result survives a burst
// of one-off ones -- which is exactly the entry worth keeping.
func (s *Store) Get(id string) (kind string, payload []byte, err error) {
	if s == nil {
		return "", nil, ErrNotFound
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return "", nil, fmt.Errorf("%w: empty id", ErrNotFound)
	}

	s.mu.Lock()
	expired := false
	e, ok := s.entries[id]
	if ok {
		now := s.now()
		if now.Sub(e.created) > s.cfg.TTL {
			s.removeLocked(e)
			expired = true
			ok = false
		} else {
			s.order[useOrder].promote(e, useOrder)
		}
	}
	if ok {
		kind = e.kind
		// Copy: Mint copies on the way in, and Get must copy on the way
		// out, or a caller that mutates the returned slice silently rots
		// every future expansion of the same id.
		payload = make([]byte, len(e.payload))
		copy(payload, e.payload)
	}
	hook := s.onEvict
	s.mu.Unlock()

	if expired {
		notify(hook, []string{id})
	}
	if !ok {
		return "", nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return kind, payload, nil
}

// evictLocked enforces TTL first, then the byte and entry ceilings by least
// recently used. TTL first because an expired entry is worthless at any size,
// so dropping it may make the other two ceilings moot.
func (s *Store) evictLocked(now time.Time) []string {
	var evicted []string
	if s.clockInjected {
		for _, e := range s.entries {
			if now.Sub(e.created) > s.cfg.TTL {
				s.removeLocked(e)
				evicted = append(evicted, e.id)
			}
		}
	} else {
		for e := s.order[creationOrder].first; e != nil && now.Sub(e.created) > s.cfg.TTL; e = s.order[creationOrder].first {
			s.removeLocked(e)
			evicted = append(evicted, e.id)
		}
	}
	// Hook order is lexical within the TTL batch, regardless of detection
	// order, followed by size evictions from least to most recently used.
	sort.Strings(evicted)
	for len(s.entries) > s.cfg.MaxEntries || s.curBytes > s.cfg.MaxBytes {
		e := s.order[useOrder].first
		s.removeLocked(e)
		evicted = append(evicted, e.id)
	}
	return evicted
}

func (s *Store) removeLocked(e *entry) {
	delete(s.entries, e.id)
	s.curBytes -= len(e.payload)
	s.order[useOrder].remove(e, useOrder)
	s.order[creationOrder].remove(e, creationOrder)
}

func notify(hook func(string), ids []string) {
	if hook == nil {
		return
	}
	for _, id := range ids {
		hook(id)
	}
}

// Stats reports retention, for observability and status surfaces.
type Stats struct {
	Entries    int `json:"entries"`
	Bytes      int `json:"bytes"`
	MaxBytes   int `json:"max_bytes"`
	MaxEntries int `json:"max_entries"`
}

// Stats returns a snapshot of retention.
func (s *Store) Stats() Stats {
	if s == nil {
		return Stats{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return Stats{
		Entries:    len(s.entries),
		Bytes:      s.curBytes,
		MaxBytes:   s.cfg.MaxBytes,
		MaxEntries: s.cfg.MaxEntries,
	}
}
