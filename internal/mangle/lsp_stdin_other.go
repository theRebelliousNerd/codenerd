//go:build !unix

package mangle

import "os"

// The standalone editor process owns stdin. On Windows os.File.Close
// cancels pending pipe I/O.
func lspStdin(in *os.File) (*os.File, func(), error) {
	return in, func() {}, nil
}
