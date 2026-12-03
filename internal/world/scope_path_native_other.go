//go:build !windows

package world

func nativeScopeRoot(string) string { return "" }
