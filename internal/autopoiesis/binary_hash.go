package autopoiesis

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
)

// hashGeneratedBinary hashes the entire artifact with bounded working memory.
// Like os.ReadFile, it returns open and read errors and closes the read-only
// descriptor on every path. A close error does not replace the read outcome.
func hashGeneratedBinary(path string) (string, error) {
	binary, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer binary.Close()

	digest := sha256.New()
	if _, err := io.Copy(digest, binary); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}
