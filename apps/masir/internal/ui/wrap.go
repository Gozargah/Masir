package ui

import "strings"

// Wrap breaks lines longer than w columns between words, so that a terminal doesn't break
// them inside one. Escapes take no room. A word longer than a line stays whole, and so does
// a line whose layout is made of spaces.
func Wrap(s string, w int) string {
	if w < 1 {
		return s
	}
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if Width(line) <= w || strings.HasPrefix(StripANSI(line), " ") {
			out = append(out, line)
			continue
		}
		cur, width := "", 0
		for i, word := range strings.Split(line, " ") {
			n := Width(word)
			if i > 0 && width+1+n > w && width > 0 {
				out = append(out, cur)
				cur, width = word, n
				continue
			}
			if i > 0 {
				cur += " "
				width++
			}
			cur += word
			width += n
		}
		out = append(out, cur)
	}
	return strings.Join(out, "\n")
}
