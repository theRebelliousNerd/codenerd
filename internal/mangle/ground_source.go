package mangle

import (
	"fmt"
	"math"
	"time"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/functional"
	"codeberg.org/TauCeti/mangle-go/symbols"
)

// EvalGroundSource evaluates one source argument for fact admission or
// persistence. A native temporal value must fit signed nanoseconds at every
// level. Rule evaluation continues to use the pinned Mangle evaluator directly.
func EvalGroundSource(term ast.BaseTerm) (ast.Constant, error) {
	return evalGroundSource(term, false, nil)
}

// GroundSourceEvaluation records dependencies shared across a batch of
// evaluated ground arguments. A named zone can change outside the source.
type GroundSourceEvaluation struct {
	UsesZoneData bool
}

func (evaluation *GroundSourceEvaluation) Eval(term ast.BaseTerm) (ast.Constant, error) {
	return evalGroundSource(term, false, &evaluation.UsesZoneData)
}

func evalGroundSource(term ast.BaseTerm, temporalOperand bool, usesZoneData *bool) (ast.Constant, error) {
	switch term := term.(type) {
	case ast.Constant:
		return term, nil
	case ast.ApplyFn:
		symbol := term.Function.Symbol
		if symbol == symbols.TimeNow.Symbol {
			return ast.Constant{}, fmt.Errorf("%s depends on the current time", symbol)
		}
		numberIsTemporal := temporalOperand
		switch symbol {
		case symbols.TimeFromUnixNanos.Symbol, symbols.TimeAddCivil.Symbol, symbols.TimeParseRFC3339.Symbol, symbols.TimeParseCivil.Symbol,
			symbols.DurationFromNanos.Symbol, symbols.DurationMult.Symbol,
			symbols.DurationFromHours.Symbol, symbols.DurationFromMinutes.Symbol, symbols.DurationFromSeconds.Symbol:
			numberIsTemporal = true
		}
		args := make([]ast.BaseTerm, len(term.Args))
		for i, arg := range term.Args {
			value, err := evalGroundSource(arg, numberIsTemporal, usesZoneData)
			if err != nil {
				return ast.Constant{}, err
			}
			args[i] = value
		}
		term.Args = args
		result, err := evalGroundApplication(term, temporalOperand, usesZoneData)
		if err != nil {
			return ast.Constant{}, fmt.Errorf("%s: %w", symbol, err)
		}
		return result, nil
	default:
		return ast.Constant{}, fmt.Errorf("nonconstant Mangle term %T: expected a ground Mangle value, got %v", term, term)
	}
}

func evalGroundApplication(fn ast.ApplyFn, temporalOperand bool, usesZoneData *bool) (ast.Constant, error) {
	symbol := fn.Function.Symbol
	arg := func(i int) ast.Constant { return fn.Args[i].(ast.Constant) }

	switch symbol {
	case symbols.TimeParseCivil.Symbol, symbols.TimeFormatCivil.Symbol, symbols.TimeTruncCivil.Symbol,
		symbols.TimeAddCivil.Symbol, symbols.TimeWeekdayCivil.Symbol:
		if len(fn.Args) > 1 && arg(1).Type == ast.StringType {
			switch arg(1).Symbol {
			case "", "UTC": // time.LoadLocation returns the fixed UTC location.
			case "Local":
				return ast.Constant{}, fmt.Errorf("the Local timezone depends on the host")
			default:
				if usesZoneData != nil {
					*usesZoneData = true
				}
			}
		}
	}
	// The whole signed-nanosecond span is less than 214,000 days.
	// Larger civil deltas cannot fit even for the smallest supported unit.
	// This also prevents overflow in the pinned evaluator's int and AddDate.
	if symbol == symbols.TimeAddCivil.Symbol && len(fn.Args) == 4 && arg(2).Type == ast.NumberType {
		if n := arg(2).NumValue; n < -300_000 || n > 300_000 {
			return ast.Constant{}, temporalSourceRangeError()
		}
	}
	// Validate arity, types and units with the pinned evaluator. Signed
	// arithmetic overflow is defined in Go, but the wrapped result is not
	// published here unless the corresponding range check also succeeds.
	result, err := functional.EvalApplyFn(fn, nil)
	if err != nil {
		return ast.Constant{}, err
	}

	switch symbol {
	case symbols.TimeAdd.Symbol, symbols.DurationAdd.Symbol:
		if sourceAddOverflows(arg(0).NumValue, arg(1).NumValue) {
			return ast.Constant{}, temporalSourceRangeError()
		}
	case symbols.TimeSub.Symbol:
		if sourceSubOverflows(arg(0).NumValue, arg(1).NumValue) {
			return ast.Constant{}, temporalSourceRangeError()
		}
	case symbols.DurationMult.Symbol:
		if sourceMultOverflows(arg(0).NumValue, arg(1).NumValue) {
			return ast.Constant{}, temporalSourceRangeError()
		}
	case symbols.DurationFromHours.Symbol, symbols.DurationFromMinutes.Symbol, symbols.DurationFromSeconds.Symbol:
		unit := time.Second
		switch symbol {
		case symbols.DurationFromHours.Symbol:
			unit = time.Hour
		case symbols.DurationFromMinutes.Symbol:
			unit = time.Minute
		}
		value := float64(arg(0).NumValue)
		if arg(0).Type == ast.Float64Type {
			value, _ = arg(0).Float64Value()
		}
		nanos := value * float64(unit)
		if !(-0x1p63 <= nanos && nanos < 0x1p63) {
			return ast.Constant{}, temporalSourceRangeError()
		}
	case symbols.DurationSum.Symbol:
		if err := checkSourceListSum(arg(0)); err != nil {
			return ast.Constant{}, err
		}
	case symbols.IntervalDuration.Symbol:
		start, end, _ := arg(0).PairValue()
		if sourceSubOverflows(end.NumValue, start.NumValue) {
			return ast.Constant{}, temporalSourceRangeError()
		}
	case symbols.TimeParseRFC3339.Symbol, symbols.TimeParseCivil.Symbol, symbols.TimeTrunc.Symbol,
		symbols.TimeTruncCivil.Symbol, symbols.TimeAddCivil.Symbol:
		return checkedSourceCalendar(fn)
	case symbols.Plus.Symbol, symbols.Minus.Symbol, symbols.Mult.Symbol, symbols.Div.Symbol:
		if temporalOperand && sourceIntegerOverflows(fn) {
			return ast.Constant{}, temporalSourceRangeError()
		}
	case symbols.Sum.Symbol:
		if temporalOperand {
			if err := checkSourceListSum(arg(0)); err != nil {
				return ast.Constant{}, err
			}
		}
	}
	return result, nil
}

func temporalSourceRangeError() error {
	return fmt.Errorf("temporal value is outside the signed Unix nanosecond range")
}

func sourceAddOverflows(a, b int64) bool {
	return b > 0 && a > math.MaxInt64-b || b < 0 && a < math.MinInt64-b
}

func sourceSubOverflows(a, b int64) bool {
	return b < 0 && a > math.MaxInt64+b || b > 0 && a < math.MinInt64+b
}

func sourceMultOverflows(a, b int64) bool {
	if b == 0 {
		return false
	}
	return a == math.MinInt64 && b == -1 || a*b/b != a
}

func checkSourceListSum(list ast.Constant) error {
	values, err := list.ListSeq()
	if err != nil {
		return err
	}
	var sum int64
	for value := range values {
		if sourceAddOverflows(sum, value.NumValue) {
			return temporalSourceRangeError()
		}
		sum += value.NumValue
	}
	return nil
}

// Integer arithmetic ordinarily follows pinned Mangle semantics. Check it when
// its result feeds a temporal constructor or temporal arithmetic operand, so a
// wrapped integer cannot enter a time or duration through a nested expression.
func sourceIntegerOverflows(fn ast.ApplyFn) bool {
	var accum int64
	args := fn.Args
	switch fn.Function.Symbol {
	case symbols.Mult.Symbol:
		accum = 1
	case symbols.Minus.Symbol:
		if len(args) == 1 {
			return args[0].(ast.Constant).NumValue == math.MinInt64
		}
		fallthrough
	case symbols.Div.Symbol:
		accum = args[0].(ast.Constant).NumValue
		args = args[1:]
	}
	for _, arg := range args {
		n := arg.(ast.Constant).NumValue
		switch fn.Function.Symbol {
		case symbols.Plus.Symbol:
			if sourceAddOverflows(accum, n) {
				return true
			}
			accum += n
		case symbols.Minus.Symbol:
			if sourceSubOverflows(accum, n) {
				return true
			}
			accum -= n
		case symbols.Mult.Symbol:
			if sourceMultOverflows(accum, n) {
				return true
			}
			accum *= n
		case symbols.Div.Symbol:
			if accum == math.MinInt64 && n == -1 {
				return true
			}
			accum /= n
			if accum == 0 {
				return false // the pinned evaluator stops once its quotient is zero
			}
		}
	}
	return false
}

// These pinned calendar operations immediately narrow time.Time to int64.
// Use the result of the checked calculation, since a second read of named
// zone data can see a different generation. The pinned evaluator has already
// checked syntax, arity, units, and argument types.
func checkedSourceCalendar(fn ast.ApplyFn) (ast.Constant, error) {
	arg := func(i int) ast.Constant { return fn.Args[i].(ast.Constant) }
	symbol := fn.Function.Symbol
	var tm time.Time
	var err error
	switch symbol {
	case symbols.TimeParseRFC3339.Symbol:
		tm, err = time.Parse(time.RFC3339, arg(0).Symbol)
	case symbols.TimeTrunc.Symbol:
		units := map[string]time.Duration{
			"/nanosecond": time.Nanosecond, "/microsecond": time.Microsecond, "/millisecond": time.Millisecond,
			"/second": time.Second, "/minute": time.Minute, "/hour": time.Hour, "/day": 24 * time.Hour,
		}
		tm = time.Unix(0, arg(0).NumValue).UTC().Truncate(units[arg(1).Symbol])
	default:
		tm, err = sourceCivilTime(fn)
	}
	if err != nil {
		return ast.Constant{}, err
	}
	nanos := tm.UnixNano()
	if !time.Unix(0, nanos).Equal(tm) {
		return ast.Constant{}, temporalSourceRangeError()
	}
	return ast.Time(nanos), nil
}

func sourceCivilTime(fn ast.ApplyFn) (time.Time, error) {
	arg := func(i int) ast.Constant { return fn.Args[i].(ast.Constant) }
	loc, err := time.LoadLocation(arg(1).Symbol)
	if err != nil {
		return time.Time{}, err
	}
	if fn.Function.Symbol == symbols.TimeParseCivil.Symbol {
		tm, err := time.ParseInLocation("2006-01-02T15:04:05.000000000", arg(0).Symbol, loc)
		if err != nil {
			return time.ParseInLocation("2006-01-02T15:04:05", arg(0).Symbol, loc)
		}
		return tm, nil
	}

	tm := time.Unix(0, arg(0).NumValue).In(loc)
	if fn.Function.Symbol == symbols.TimeAddCivil.Symbol {
		n := int(arg(2).NumValue)
		switch arg(3).Symbol {
		case "/year":
			return tm.AddDate(n, 0, 0), nil
		case "/month":
			return tm.AddDate(0, n, 0), nil
		case "/week":
			return tm.AddDate(0, 0, 7*n), nil
		default: // /day
			return tm.AddDate(0, 0, n), nil
		}
	}
	y, m, d := tm.Date()
	switch arg(2).Symbol {
	case "/year":
		m = time.January
		d = 1
	case "/month":
		d = 1
	}
	start := time.Date(y, m, d, 0, 0, 0, 0, loc)
	if arg(2).Symbol == "/week" {
		start = start.AddDate(0, 0, -(int(start.Weekday())+6)%7)
	}
	return start, nil
}
