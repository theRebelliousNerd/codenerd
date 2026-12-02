package store

import (
	"errors"
	"strconv"
	"unsafe"
)

// fastParseVectorJSON parses JSON numbers without allocating a token per
// coordinate. It resets dest before appending the result.
func fastParseVectorJSON(data []byte, dest []float32) ([]float32, error) {
	dest = dest[:0]
	i := skipVectorSpace(data, 0)
	if i == len(data) {
		return dest, nil
	}
	if data[i] != '[' {
		return nil, errors.New("expected '[' at start of vector array")
	}
	i = skipVectorSpace(data, i+1)
	if i < len(data) && data[i] == ']' {
		if skipVectorSpace(data, i+1) != len(data) {
			return nil, errors.New("unexpected data after vector array")
		}
		return dest, nil
	}

	for {
		start := i
		i = vectorNumberEnd(data, i)
		if i == start {
			return nil, errors.New("expected JSON number in vector array")
		}
		token := unsafe.String(&data[start], i-start)
		value, err := strconv.ParseFloat(token, 32)
		if err != nil {
			return nil, err
		}
		dest = append(dest, float32(value))
		i = skipVectorSpace(data, i)
		if i >= len(data) {
			return nil, errors.New("unterminated vector array: expected ']'")
		}
		switch data[i] {
		case ']':
			if skipVectorSpace(data, i+1) != len(data) {
				return nil, errors.New("unexpected data after vector array")
			}
			return dest, nil
		case ',':
			i = skipVectorSpace(data, i+1)
		default:
			return nil, errors.New("expected ',' or ']' after vector coordinate")
		}
	}
}

func skipVectorSpace(data []byte, i int) int {
	for i < len(data) {
		switch data[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

// vectorNumberEnd recognizes only the JSON number grammar. ParseFloat also
// accepts Go spellings such as +1, underscored numbers and hex floats.
func vectorNumberEnd(data []byte, start int) int {
	i := start
	if i < len(data) && data[i] == '-' {
		i++
	}
	if i == len(data) || data[i] < '0' || data[i] > '9' {
		return start
	}
	if data[i] == '0' {
		i++
	} else {
		i = skipVectorDigits(data, i)
	}
	if i < len(data) && data[i] == '.' {
		i++
		end := skipVectorDigits(data, i)
		if end == i {
			return start
		}
		i = end
	}
	if i < len(data) && (data[i] == 'e' || data[i] == 'E') {
		i++
		if i < len(data) && (data[i] == '+' || data[i] == '-') {
			i++
		}
		end := skipVectorDigits(data, i)
		if end == i {
			return start
		}
		i = end
	}
	return i
}

func skipVectorDigits(data []byte, i int) int {
	for i < len(data) && data[i] >= '0' && data[i] <= '9' {
		i++
	}
	return i
}
