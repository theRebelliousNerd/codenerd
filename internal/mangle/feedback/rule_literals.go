package feedback

import "strings"

// ruleDataEnd returns the end of a quoted literal or line comment beginning at
// start. Escaped delimiters are data. This scans lexical boundaries only.
func ruleDataEnd(source string, start int) int {
	switch delimiter := source[start]; delimiter {
	case '#':
		if end := strings.IndexByte(source[start:], '\n'); end >= 0 {
			return start + end
		}
		return len(source)
	case '\'', '"', '`':
		for i := start + 1; i < len(source); i++ {
			if source[i] == delimiter {
				return i + 1
			}
			if source[i] == '\\' {
				i++
			}
		}
		return len(source)
	default:
		return start
	}
}

func rewriteRuleSyntax(source string, rewrite func(string) string) string {
	var result strings.Builder
	start := 0
	for i := 0; i < len(source); {
		end := ruleDataEnd(source, i)
		if end == i {
			i++
			continue
		}
		result.WriteString(rewrite(source[start:i]))
		result.WriteString(source[i:end])
		start, i = end, end
	}
	if start == 0 {
		return rewrite(source)
	}
	result.WriteString(rewrite(source[start:]))
	return result.String()
}

func maskRuleData(source string) string {
	masked := []byte(source)
	for i := 0; i < len(source); {
		end := ruleDataEnd(source, i)
		if end == i {
			i++
			continue
		}
		for ; i < end; i++ {
			if masked[i] != '\n' && masked[i] != '\r' {
				masked[i] = ' '
			}
		}
	}
	return string(masked)
}

// The learned-rule validator treats a leading comment as a comment-only
// record. Give that check executable source and retain the original for callers.
func trimLeadingRuleComments(source string) string {
	source = strings.TrimSpace(source)
	for strings.HasPrefix(source, "#") {
		source = strings.TrimSpace(source[ruleDataEnd(source, 0):])
	}
	return source
}
