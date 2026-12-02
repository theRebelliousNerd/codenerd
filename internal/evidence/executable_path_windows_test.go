package evidence

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestExecutableIdentityPinsGoFromNativePath(t *testing.T) {
	selected, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("native Go unavailable: %v", err)
	}
	canonical, hash, err := executableIdentity(selected)
	if err != nil {
		t.Fatal(err)
	}
	selectedInfo, err := os.Stat(selected)
	if err != nil {
		t.Fatal(err)
	}
	canonicalInfo, err := os.Stat(canonical)
	if err != nil || !os.SameFile(selectedInfo, canonicalInfo) {
		t.Fatalf("Go selection changed while resolving %q to %q: %v", selected, canonical, err)
	}
	data, err := os.ReadFile(selected)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	if hash != hex.EncodeToString(digest[:]) {
		t.Fatalf("pin did not digest the originally selected Go executable")
	}
	out, err := exec.CommandContext(t.Context(), canonical, "version").CombinedOutput()
	if err != nil || !strings.HasPrefix(string(out), "go version ") {
		t.Fatalf("pinned Go cannot run: %q: %v", out, err)
	}
}
