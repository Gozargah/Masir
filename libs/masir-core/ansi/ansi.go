// Package ansi finds terminal escape sequences in text.
package ansi

import "strings"

const escape = 0x1b

// Strip removes the escape sequences from s in a single pass.
func Strip(s string) string {
	if strings.IndexByte(s, escape) < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	start := 0
	for i := 0; i < len(s); {
		if s[i] != escape {
			i++
			continue
		}
		b.WriteString(s[start:i])
		i = Skip(s, i)
		start = i
	}
	b.WriteString(s[start:])
	return b.String()
}

// Skip returns where the escape sequence that starts at i ends.
func Skip(s string, i int) int {
	j := i + 1
	if j < len(s) && s[j] == '[' {
		j++
		for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
			j++
		}
	}
	return min(j+1, len(s))
}
