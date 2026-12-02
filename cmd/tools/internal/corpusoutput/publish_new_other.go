//go:build !linux && !windows

package corpusoutput

import "os"

// A filesystem without hard-link support returns an error without publishing.
func publishNew(src, dst string) error {
	return os.Link(src, dst)
}
