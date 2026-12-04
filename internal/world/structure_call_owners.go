package world

import (
	"cmp"
	"math"
	"slices"
	"sort"

	"codenerd/internal/world/codemodel"
)

const (
	callOwnerSweepSymbols = 32
	callOwnerSweepCalls   = 8
)

type callOwnerQuery struct {
	start, end int
	call       int
}

type callOwnerRange struct {
	start, end int
	symbol     int
}

func (f *structFile) addCall(call StructCall, start, end int, pending *[]callOwnerQuery) {
	if pending == nil {
		call.Caller, call.callerKey = f.callOwner(start, end)
	} else {
		if len(*pending) == callOwnerSweepCalls {
			*pending = slices.Grow(*pending, len(f.symbols))
		}
		*pending = append(*pending, callOwnerQuery{start: start, end: end, call: len(f.calls)})
	}
	f.calls = append(f.calls, call)
}

func (f *structFile) assignCallOwners(queries []callOwnerQuery) {
	if len(queries) <= callOwnerSweepCalls {
		for _, q := range queries {
			f.calls[q.call].Caller, f.calls[q.call].callerKey = f.callOwner(q.start, q.end)
		}
		return
	}

	owners := make([]callOwnerRange, 0, len(f.symbols))
	ends := make([]int, 0, len(f.symbols))
	for i := range f.symbols {
		sym := &f.symbols[i]
		if sym.Kind == string(codemodel.KindSyntaxError) || sym.endByte-sym.startByte == math.MaxInt {
			continue
		}
		owners = append(owners, callOwnerRange{start: sym.startByte, end: sym.endByte, symbol: i})
		ends = append(ends, sym.endByte)
	}
	slices.Sort(ends)
	ends = slices.Compact(ends)
	slices.SortFunc(owners, func(a, b callOwnerRange) int { return cmp.Compare(a.start, b.start) })
	slices.SortFunc(queries, func(a, b callOwnerQuery) int { return cmp.Compare(a.start, b.start) })

	// As each call starts, activate every declaration whose start is eligible.
	// Reverse end ranks so a Fenwick prefix includes all ends >= the call end.
	// Each cell holds the best activated declaration in its covered range.
	// One-based owner indexes reserve zero for an empty cell.
	best := make([]int, len(ends)+1)
	better := func(candidate, current int) bool {
		a := owners[candidate-1]
		as := a.end - a.start
		if current == 0 {
			return true
		}
		b := owners[current-1]
		bs := b.end - b.start
		return as < bs || as == bs && a.symbol < b.symbol
	}
	next := 0
	fallback := f.pkg + ".init"
	for _, q := range queries {
		for next < len(owners) && owners[next].start <= q.start {
			rank := len(ends) - sort.SearchInts(ends, owners[next].end)
			for i := rank; i < len(best); i += i & -i {
				if better(next+1, best[i]) {
					best[i] = next + 1
				}
			}
			next++
		}
		winner := 0
		rank := len(ends) - sort.SearchInts(ends, q.end)
		for i := rank; i > 0; i -= i & -i {
			if best[i] != 0 && better(best[i], winner) {
				winner = best[i]
			}
		}
		call := &f.calls[q.call]
		call.Caller, call.callerKey = fallback, ""
		if winner != 0 {
			sym := &f.symbols[owners[winner-1].symbol]
			call.Caller, call.callerKey = sym.ID, sym.Key
		}
	}
}
