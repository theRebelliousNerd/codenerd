package mangle

import "testing"

func TestIsWordChar(t *testing.T) {
	for _, c := range []byte{'a', 'Z', '0', '_', '/', ':'} {
		if !isWordChar(c) {
			t.Errorf("isWordChar(%q) = false, want true", c)
		}
	}
	for _, c := range []byte{' ', '(', ',', '.', '"'} {
		if isWordChar(c) {
			t.Errorf("isWordChar(%q) = true, want false", c)
		}
	}
}

func TestGetWordPrefixAtPosition(t *testing.T) {
	line := "focus_res"
	if got := getWordPrefixAtPosition(line, 5); got != "focus" {
		t.Errorf("prefix at col 5 = %q, want focus", got)
	}
	if got := getWordPrefixAtPosition(line, len(line)); got != "focus_res" {
		t.Errorf("prefix at end = %q, want focus_res", got)
	}
	if got := getWordPrefixAtPosition(line, -1); got != "" {
		t.Errorf("prefix at col -1 = %q, want empty", got)
	}
}
