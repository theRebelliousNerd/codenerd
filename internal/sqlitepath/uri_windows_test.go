package sqlitepath

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestURIWindowsVolumeSpellings(t *testing.T) {
	unc, err := URI(`\\server\share\a #.db`, "mode=ro")
	if err != nil || unc != "file:////server/share/a%20%23.db?mode=ro" {
		t.Fatalf("UNC URI = %q, %v", unc, err)
	}
	dir := t.TempDir()
	t.Chdir(dir)
	volume := filepath.VolumeName(dir)
	if len(volume) != 2 || volume[1] != ':' {
		t.Skip("fixture requires a drive-letter temporary directory")
	}
	for _, name := range []string{volume + "drive-relative #.db", `\\?\` + filepath.Join(dir, "verbatim %.db")} {
		absolute, err := filepath.Abs(name)
		if err != nil {
			t.Fatal(err)
		}
		db := openFile(t, name, "mode=rwc")
		if _, err := db.Exec(`CREATE TABLE sample(value INTEGER)`); err != nil {
			t.Fatalf("create %q: %v", name, err)
		}
		if _, err := os.Stat(strings.TrimPrefix(absolute, `\\?\`)); err != nil {
			t.Fatal(err)
		}
	}
}
