package core

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"codeberg.org/TauCeti/mangle-go/ast"
)

const orientationTestZone = "Codenerd/Evidence"

func writeOrientationZone(t *testing.T, offset int32) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, filepath.FromSlash(orientationTestZone))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	// TZif v1 with no transitions, a single fixed local type, and one
	// abbreviation. No assumptions about the host's installed zone database.
	header := make([]byte, 44)
	copy(header, "TZif")
	binary.BigEndian.PutUint32(header[36:40], 1)
	binary.BigEndian.PutUint32(header[40:44], 4)
	data := binary.BigEndian.AppendUint32(header, uint32(offset))
	data = append(data, 0, 0, 'F', 'I', 'X', 0)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestOrientationProjectionZoneDataChild(t *testing.T) {
	workspace := os.Getenv("CODENERD_TEST_ORIENTATION_ZONE_DIR")
	if workspace == "" {
		return
	}
	want, err := strconv.ParseInt(os.Getenv("CODENERD_TEST_ORIENTATION_ZONE_NANOS"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	kernel, err := NewRealKernelWithWorkspace(workspace)
	if err != nil {
		t.Fatal(err)
	}
	inspected := false
	_, err = kernel.queryContext(context.Background(), "sample_clock", func(_ []Fact, atoms []ast.Atom) error {
		inspected = true
		if len(atoms) != 1 || len(atoms[0].Args) != 1 || !ast.Time(want).Equals(atoms[0].Args[0]) {
			t.Fatalf("cold kernel stored %v; want %v", atoms, ast.Time(want))
		}
		return nil
	})
	if err != nil || !inspected {
		t.Fatalf("cold kernel read: inspected %t, %v", inspected, err)
	}
}

func TestOrientationProjectionCivilRowsFollowCurrentZoneData(t *testing.T) {
	a := writeOrientationZone(t, 3600)
	b := writeOrientationZone(t, 7200)
	run := func(t *testing.T, workspace, zoneDir string, hour int) {
		t.Helper()
		want := time.Date(2020, 1, 1, hour, 0, 0, 0, time.UTC)
		cmd := exec.Command(os.Args[0], "-test.run=^TestOrientationProjectionZoneDataChild$")
		cmd.Env = append(os.Environ(),
			"ZONEINFO="+zoneDir,
			"CODENERD_TEST_ORIENTATION_ZONE_DIR="+workspace,
			"CODENERD_TEST_ORIENTATION_ZONE_NANOS="+strconv.FormatInt(want.UnixNano(), 10))
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("cold reopen with expected %s: %v\n%s", want, err, output)
		}
	}
	t.Run("named civil", func(t *testing.T) {
		workspace := t.TempDir()
		// The outer UTC expression does not hide the inner named-zone dependency.
		expression := fmt.Sprintf(`fn:time:add_civil(fn:time:parse_civil("2020-01-01T12:00:00",%q),"UTC",0,/day)`, orientationTestZone)
		decls := "Decl sample_clock(When) bound [/time].\n"
		source := decls + "sample_clock(" + expression + ").\n"
		path := writeProjection(t, workspace, source)
		run(t, workspace, a, 11)
		run(t, workspace, b, 10)
		cache := projectionCachePath(path)
		if _, err := os.Stat(cache); !os.IsNotExist(err) {
			t.Fatalf("zone-dependent projection published a durable cache: %v", err)
		}

		// V2 protected its bytes with a checksum but could contain a value
		// evaluated using a different zone database. Recreate a valid V2
		// record from the previous process's independently expected value.
		stale := time.Date(2020, 1, 1, 11, 0, 0, 0, time.UTC)
		legacy := encodeParsedProjection(sha256.Sum256([]byte(source)), decls,
			[]Fact{{Predicate: "sample_clock", Args: []any{stale}}})
		copy(legacy, "CNORPRJ2")
		body := legacy[:len(legacy)-sha256.Size]
		checksum := sha256.Sum256(body)
		copy(legacy[len(body):], checksum[:])
		if err := os.MkdirAll(filepath.Dir(cache), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cache, legacy, 0o600); err != nil {
			t.Fatal(err)
		}
		run(t, workspace, b, 10)
	})
	t.Run("utc and quoted text", func(t *testing.T) {
		workspace := t.TempDir()
		path := writeProjection(t, workspace, strings.Join([]string{
			"Decl sample_clock(When) bound [/time].",
			"Decl sample_note(Note) bound [/string].",
			`sample_clock(fn:time:parse_civil("2020-01-01T12:00:00","UTC")).`,
			`sample_note("fn:time:parse_civil").`,
			"",
		}, "\n"))
		run(t, workspace, a, 12)
		cache := projectionCachePath(path)
		if _, err := os.Stat(cache); err != nil {
			t.Fatalf("ordinary projection did not publish a cache: %v", err)
		}
		if err := os.Chtimes(cache, time.Unix(1_700_000_000, 0), time.Unix(1_700_000_000, 0)); err != nil {
			t.Fatal(err)
		}
		before, err := os.Stat(cache)
		if err != nil {
			t.Fatal(err)
		}
		run(t, workspace, b, 12)
		after, err := os.Stat(cache)
		if err != nil || !after.ModTime().Equal(before.ModTime()) {
			t.Fatalf("cold reopen rewrote an ordinary projection cache: %v", err)
		}
	})
}
