package factsnap

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/functional"
	"codeberg.org/TauCeti/mangle-go/symbols"
	"codenerd/internal/mangle"
	"codenerd/internal/types"
	"github.com/klauspost/compress/zstd"
)

func decodeColumns(data []byte, codec Codec) ([]types.Fact, error) {
	input := bytes.NewReader(data)
	if codec == CodecGzip {
		reader, err := gzip.NewReader(input)
		if err != nil {
			return nil, err
		}
		defer reader.Close()
		return collectFacts(reader)
	}
	reader, err := zstd.NewReader(input)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return collectFacts(reader)
}

// These are the limits of the pinned SimpleColumn format.
const (
	maxColumnPredicates = 1 << 16
	maxColumnArity      = 1 << 10
	maxColumnRows       = 1 << 32
)

type columnHeader struct {
	predicate ast.PredicateSym
	rows      uint64
}

func collectFacts(input io.Reader) ([]types.Fact, error) {
	if input == nil {
		return nil, errors.New("nil store")
	}
	reader := bufio.NewReader(input)
	headers, err := readColumnHeaders(reader)
	if err != nil {
		return nil, err
	}
	var facts []types.Fact
	for _, h := range headers {
		if h.predicate.Arity == 0 {
			if h.rows > 0 {
				facts = append(facts, types.Fact{Predicate: h.predicate.Symbol, Args: []any{}})
			}
			continue
		}
		start := len(facts)
		for column := range h.predicate.Arity {
			for row := uint64(0); row < h.rows; row++ {
				value, err := readColumnValue(reader)
				if err != nil {
					return nil, fmt.Errorf("predicate %s/%d argument %d row %d: %w", h.predicate.Symbol, h.predicate.Arity, column+1, row+1, err)
				}
				// Grow with decoded input rather than allocating from unverified counts.
				if column == 0 {
					facts = append(facts, types.Fact{Predicate: h.predicate.Symbol, Args: make([]any, h.predicate.Arity)})
				}
				facts[start+int(row)].Args[column] = value
			}
		}
	}
	// Reading to EOF verifies the compressed footer, including for nullary
	// snapshots and snapshots whose last argument ended before a checksum error.
	if _, err := reader.ReadByte(); err != io.EOF {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("trailing data after column values")
	}
	return facts, nil
}

func readColumnHeaders(reader *bufio.Reader) ([]columnHeader, error) {
	text, err := readColumnLine(reader)
	if err != nil {
		return nil, fmt.Errorf("reading predicate count: %w", err)
	}
	count, err := strconv.Atoi(text)
	if err != nil || count < 0 || count > maxColumnPredicates {
		return nil, errors.New("invalid predicate count")
	}
	var headers []columnHeader
	seen := make(map[ast.PredicateSym]struct{})
	for i := range count {
		text, err := readColumnLine(reader)
		if err != nil {
			return nil, fmt.Errorf("reading predicate header %d: %w", i+1, err)
		}
		fields := strings.Fields(text)
		if len(fields) != 3 {
			return nil, fmt.Errorf("invalid predicate header %d", i+1)
		}
		name := fields[0]
		atom, err := mangle.ParseAtom(name + "()")
		if err != nil || atom.Predicate.Symbol != name || len(atom.Args) != 0 {
			return nil, fmt.Errorf("invalid predicate name %q", name)
		}
		arity, err := strconv.Atoi(fields[1])
		if err != nil || arity < 0 || arity > maxColumnArity {
			return nil, fmt.Errorf("invalid arity for predicate %s", name)
		}
		rows, err := strconv.ParseUint(fields[2], 10, 64)
		if err != nil || rows > maxColumnRows {
			return nil, fmt.Errorf("invalid row count for predicate %s/%d", name, arity)
		}
		predicate := ast.PredicateSym{Symbol: name, Arity: arity}
		if _, ok := seen[predicate]; ok {
			return nil, fmt.Errorf("duplicate predicate header %s/%d", name, arity)
		}
		seen[predicate] = struct{}{}
		headers = append(headers, columnHeader{predicate, rows})
	}
	return headers, nil
}

func readColumnLine(reader *bufio.Reader) (string, error) {
	line, err := reader.ReadString('\n')
	if err != nil && !(err == io.EOF && line != "") {
		return "", err
	}
	return strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r"), nil
}

func readColumnValue(reader *bufio.Reader) (any, error) {
	line, err := readColumnLine(reader)
	if err != nil {
		return nil, err
	}
	// Ordinary writer output uses decimal integers and double-quoted
	// strings. Keep the common cases off the shared Mangle parser.
	if len(line) >= 2 && line[0] == '"' && line[len(line)-1] == '"' {
		text := line[1 : len(line)-1]
		if !strings.ContainsAny(text, "\"\\\r") && utf8.ValidString(text) {
			return baseTermToValue(ast.String(text))
		}
	}
	if len(line) > 0 && (line[0] == '-' || line[0] >= '0' && line[0] <= '9') {
		if number, err := strconv.ParseInt(line, 10, 64); err == nil {
			return number, nil
		}
	}
	// Match SimpleColumn's existing percent decoding of name constants.
	if strings.HasPrefix(line, "/") {
		line, err = url.QueryUnescape(line)
		if err != nil {
			return nil, fmt.Errorf("unescape name: %w", err)
		}
	}
	atom, err := mangle.ParseAtom("snapshot_column_value(" + line + ")")
	if err != nil {
		return nil, fmt.Errorf("parse argument: %w", err)
	}
	if len(atom.Args) != 1 {
		return nil, errors.New("expected one argument")
	}
	term := atom.Args[0]
	if err := validateColumnTime(term); err != nil {
		return nil, err
	}
	value, err := functional.EvalExpr(term, nil)
	if err != nil {
		return nil, fmt.Errorf("evaluate argument: %w", err)
	}
	return baseTermToValue(value)
}

// The native SimpleColumn spelling of a timestamp uses this constructor.
// Check the parsed time before the pinned evaluator converts it to UnixNano.
func validateColumnTime(term ast.BaseTerm) error {
	fn, ok := term.(ast.ApplyFn)
	if !ok || fn.Function.Symbol != symbols.TimeParseRFC3339.Symbol || len(fn.Args) != 1 {
		return nil
	}
	value, err := functional.EvalExpr(fn.Args[0], nil)
	if err != nil {
		return err
	}
	constant, ok := value.(ast.Constant)
	if !ok {
		return errors.New("timestamp requires a string argument")
	}
	text, err := constant.StringValue()
	if err != nil {
		return err
	}
	tm, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return fmt.Errorf("parse timestamp: %w", err)
	}
	if !time.Unix(0, tm.UnixNano()).Equal(tm) {
		return errors.New("timestamp is outside the signed Unix nanosecond range")
	}
	return nil
}
