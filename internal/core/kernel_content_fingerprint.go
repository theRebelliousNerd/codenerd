package core

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"hash/fnv"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"time"

	"codenerd/internal/types"
)

// digestBufPool reuses the per-fact digest scratch buffer. edbDigest runs
// once per inserted fact (150k per boot); the old make([]byte,0,64+len)
// paid one backing-array alloc per fact.
var digestBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 256)
		return &b
	},
}

// digestHashPool reuses the FNV-128a hasher. fnv.New128a allocates a fresh
// hasher struct per call; Reset lets one hasher serve the whole boot.
var digestHashPool = sync.Pool{
	New: func() any {
		return fnv.New128a()
	},
}

// =============================================================================
// CONTENT FINGERPRINT
// =============================================================================
// The JIT prompt compiler keys its compile cache on the content of the kernel
// a compile reads, not on which write produced it. It used to compute that by
// listing every fact (QueryAll) and JSON-encoding each one: on a 345k-fact
// world kernel ~1 s of every ~1.5 s compile (measured 2026-10-29).
//
// The kernel's derived facts are a function of its program and its EDB, so
// those two name its content. The program is named by the hash of its text
// (the compiled-program cache key). The EDB is named by a multiset hash its
// index keeps current on every insert and remove: the sum of a 128-bit digest
// of each held fact's typed host value. Equal EDBs under equal programs have
// equal fingerprints whatever order or route their facts arrived by; any
// added or removed fact changes the sum.
//
// The digest reads the typed value, not the deduplication key, which can
// collapse host aliases by design. Admission is a function of the held host
// value and the program, so equal typed values under one program
// admit equal atoms; host values that differ but admit alike (int and int64
// under a /number bound) only cost a cache miss, never a false hit.
//
// Held facts are immutable after admission (the kernel's fact list, atom
// cache and atom memo already rely on it), so the digest a removal subtracts
// is the one its insertion added.
//
// One input is not in the EDB: an external predicate's answers. A program
// with a rule over one (a volatile head) gets a fingerprint unique to this
// state instead, which never matches another: no false reuse, no reuse.

// edbDigest is one held fact's contribution to the EDB content sum.
func edbDigest(f Fact) [2]uint64 {
	bufPtr := digestBufPool.Get().(*[]byte)
	buf := (*bufPtr)[:0]
	if cap(buf) < len(f.Predicate)+64 {
		buf = make([]byte, 0, len(f.Predicate)+256)
	}
	buf = append(buf, f.Predicate...)
	buf = append(buf, 0)
	for _, arg := range f.Args {
		buf = appendTypedValue(buf, arg)
		buf = append(buf, 0)
	}
	h := digestHashPool.Get().(hash.Hash)
	h.Reset()
	_, _ = h.Write(buf)
	// Write has consumed the input, so reuse its buffer for the digest.
	sum := h.Sum(buf[:0])
	result := [2]uint64{binary.BigEndian.Uint64(sum[:8]), binary.BigEndian.Uint64(sum[8:])}
	digestHashPool.Put(h)
	*bufPtr = buf[:0]
	digestBufPool.Put(bufPtr)
	return result
}

// appendTypedValue encodes native values by type and JSON-backed values by
// the text they can admit. Strings are quoted so they are self-delimiting.
func appendTypedValue(buf []byte, v any) []byte {
	return appendTypedValueInJSON(buf, v, false)
}

// enclosingJSON is true when the complete admitted JSON of a parent
// container is already encoded. Nested built-in lists and objects still
// contribute their typed structure but need no separate JSON serialization.
func appendTypedValueInJSON(buf []byte, v any, enclosingJSON bool) []byte {
	switch t := v.(type) {
	case nil:
		return append(buf, "nil"...)
	case string:
		return strconv.AppendQuote(append(buf, 's'), t)
	case MangleAtom:
		return strconv.AppendQuote(append(buf, 'a'), string(t))
	case types.MangleString:
		return strconv.AppendQuote(append(buf, "text:"...), string(t))
	case bool:
		if t {
			return append(buf, "b1"...)
		}
		return append(buf, "b0"...)
	case int64:
		return strconv.AppendInt(append(buf, "i64:"...), t, 10)
	case int:
		return strconv.AppendInt(append(buf, "int:"...), int64(t), 10)
	case float32:
		return appendFloatIdentity(append(buf, "f32:"...), float64(t))
	case float64:
		return appendFloatIdentity(append(buf, "f64:"...), t)
	case time.Time:
		return strconv.AppendInt(append(buf, "time:"...), t.UnixNano(), 10)
	case time.Duration:
		return strconv.AppendInt(append(buf, "duration:"...), int64(t), 10)
	case json.Number:
		// Inside a JSON container the original numeric spelling is visible.
		return strconv.AppendQuote(append(buf, "jn"...), string(t))
	case []any:
		if t == nil {
			return append(buf, "[]any:nil"...)
		}
		if !enclosingJSON {
			if data, ok := admittedFactJSON(t, true); ok {
				buf = strconv.AppendQuote(append(buf, "json:"...), string(data))
				enclosingJSON = true
			}
		}
		buf = append(buf, "[]any["...)
		for _, e := range t {
			buf = append(appendTypedValueInJSON(buf, e, enclosingJSON), ',')
		}
		return append(buf, ']')
	case map[string]any:
		if t == nil {
			return append(buf, "map[string]any:nil"...)
		}
		if !enclosingJSON {
			if data, ok := admittedFactJSON(t, true); ok {
				buf = strconv.AppendQuote(append(buf, "json:"...), string(data))
				enclosingJSON = true
			}
		}
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		buf = append(buf, "map[string]any{"...)
		for _, k := range keys {
			buf = append(strconv.AppendQuote(buf, k), ':')
			buf = append(appendTypedValueInJSON(buf, t[k], enclosingJSON), ',')
		}
		return append(buf, '}')
	case []string, []int, []int64, []float64:
		if data, ok := admittedFactJSON(t, true); ok {
			return strconv.AppendQuote(append(buf, "container-json:"...), string(data))
		}
		return appendTypedReflect(buf, reflect.ValueOf(v))
	default:
		// Hash what Fact.ToAtom exposes, even when a marshaler's output
		// differs from the reflected fields (or has no exported fields).
		if data, ok := admittedFactJSON(v, true); ok {
			return strconv.AppendQuote(appendJSONHostType(buf, reflect.TypeOf(v)), string(data))
		}
		return appendTypedReflect(buf, reflect.ValueOf(v))
	}
}

// appendTypedReflect covers every other host type: its full type name, then
// the elements of a slice, array or map (map entries sorted by their own
// typed encoding, which is unique per key, so the order is deterministic),
// or the canonical value of a scalar, which is lossless within one type.
func appendTypedReflect(buf []byte, rv reflect.Value) []byte {
	if !rv.IsValid() {
		return append(buf, "nil"...)
	}
	typ := rv.Type()
	buf = strconv.AppendQuote(buf, typ.PkgPath()+" "+typ.String())
	if (rv.Kind() == reflect.Slice || rv.Kind() == reflect.Map) && rv.IsNil() {
		return append(buf, ":nil"...)
	}
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		buf = append(buf, '[')
		for i := 0; i < rv.Len(); i++ {
			buf = append(appendTypedValue(buf, rv.Index(i).Interface()), ',')
		}
		return append(buf, ']')
	case reflect.Map:
		entries := make([]string, 0, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			e := appendTypedValue(nil, iter.Key().Interface())
			e = appendTypedValue(append(e, ':'), iter.Value().Interface())
			entries = append(entries, string(e))
		}
		slices.Sort(entries)
		buf = append(buf, '{')
		for _, e := range entries {
			buf = append(append(buf, e...), ',')
		}
		return append(buf, '}')
	default:
		return strconv.AppendQuote(buf, canonValue(rv.Interface()))
	}
}

func (x *edbIndex) addContent(f Fact) {
	d := edbDigest(f)
	x.content[0] += d[0]
	x.content[1] += d[1]
}

func (x *edbIndex) subtractContent(f Fact) {
	d := edbDigest(f)
	x.content[0] -= d[0]
	x.content[1] -= d[1]
}

// ContentFingerprint names the kernel's complete fact content, base and
// derived, after evaluating any pending write. Two kernels with equal
// fingerprints answer every query alike. It fails exactly when QueryAll
// would: a failed evaluation is not a snapshot.
func (k *RealKernel) ContentFingerprint() (string, error) {
	if k == nil {
		return "", fmt.Errorf("content fingerprint: kernel is nil")
	}
	if err := k.ensureEvaluated(); err != nil {
		return "", err
	}
	k.mu.RLock()
	defer k.mu.RUnlock()
	if err := k.readableLocked(); err != nil {
		return "", err
	}
	h := sha256.New()
	_, _ = h.Write(k.programKey[:])
	var buf [8]byte
	write := func(v uint64) {
		binary.BigEndian.PutUint64(buf[:], v)
		_, _ = h.Write(buf[:])
	}
	if k.factIndex != nil {
		write(k.factIndex.content[0])
		write(k.factIndex.content[1])
		write(uint64(k.factIndex.size))
	}
	if k.cone == nil || len(k.cone.volatile) > 0 {
		id := k.snapshotIdentityLocked()
		write(id.Instance)
		write(id.Generation)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
