package factsnap

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"codenerd/internal/types"
)

func TestReadColumnChecksNestedTemporalValues(t *testing.T) {
	for _, codec := range []Codec{CodecGzip, CodecZstd} {
		t.Run(CodecName(codec), func(t *testing.T) {
			positive := []string{
				`fn:time:add(fn:time:parse_rfc3339("1970-01-01T00:00:00Z"),fn:duration:add(fn:duration:parse("2ns"),fn:duration:from_nanos(3)))`,
				`fn:time:parse_civil("1970-01-01T00:00:00","UTC")`,
				`fn:duration:from_seconds(1.25)`,
			}
			path := writeColumnReadFixture(t, codec, "1\nclock_sample 1 3\n"+strings.Join(positive, "\n")+"\n")
			got, err := Read(path)
			want := []types.Fact{
				{Predicate: "clock_sample", Args: []any{time.Unix(0, 5).UTC()}},
				{Predicate: "clock_sample", Args: []any{time.Unix(0, 0).UTC()}},
				{Predicate: "clock_sample", Args: []any{1250 * time.Millisecond}},
			}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("read = %#v, %v; want %#v", got, err, want)
			}
			for i, expr := range []string{
				`fn:time:add(fn:time:from_unix_nanos(9223372036854775807),fn:duration:from_nanos(1))`,
				`fn:time:year(fn:time:parse_rfc3339("2500-01-01T00:00:00Z"))`,
				`fn:duration:nanos(fn:duration:mult(fn:duration:parse("1ns"),-9223372036854775808))`, // exact minimum
				`fn:duration:nanos(fn:duration:mult(fn:duration:parse("-1ns"),-9223372036854775808))`,
				`fn:time:now()`,
			} {
				t.Run(fmt.Sprintf("row-%d", i), func(t *testing.T) {
					path := writeColumnReadFixture(t, codec, "1\nclock_sample 1 2\n1\n"+expr+"\n")
					got, err := Read(path)
					if i == 2 {
						if err != nil || len(got) != 2 || !reflect.DeepEqual(got[1].Args, []any{int64(-1 << 63)}) {
							t.Fatalf("minimum duration lost: %#v, %v", got, err)
						}
					} else if err == nil || got != nil {
						t.Fatalf("expected atomic error, got %#v, %v", got, err)
					}
				})
			}
		})
	}
}
