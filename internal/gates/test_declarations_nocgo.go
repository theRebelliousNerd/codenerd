//go:build !cgo

package gates

import "fmt"

func parseTestDeclarations(path, _ string, _ []byte) (int, error) {
	return 0, fmt.Errorf("%s: non-Go test census requires a CGO-enabled build", path)
}
