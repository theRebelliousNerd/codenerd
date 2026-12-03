//go:build !windows

package world

import "os"

func fileContentObservation(path string, info os.FileInfo) fileGen {
	gen, ok, clock := fileContentGen(path, info)
	return fileGen{gen: gen, genOK: ok, genIsClock: clock}
}

// POSIX FileInfo records identity when stat runs. deepSourceStamp compares
// the pathname observations and open FileInfo without a second identity API.
func deepReadHandleMatches(*os.File, fileReadID) bool { return true }
