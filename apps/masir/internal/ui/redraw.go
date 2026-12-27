package ui

import "fmt"

// drawn is the width of each line that was last drawn. A terminal made narrower since then
// wraps the lines that no longer fit, so moving up by their number would leave some behind.
type drawn []int

func drawnLines(lines []string) drawn {
	d := make(drawn, len(lines))
	for i, l := range lines {
		d[i] = Width(l)
	}
	return d
}

// rows is how many rows the lines take in a terminal of this width.
func (d drawn) rows(width int) int {
	n := 0
	for _, w := range d {
		n += max(1, (w+width-1)/max(width, 1))
	}
	return n
}

// toFirstRow moves the cursor from the last of n drawn rows to the start of the first.
func toFirstRow(n int) string {
	switch {
	case n == 0:
		return ""
	case n == 1:
		return "\r"
	}
	return fmt.Sprintf("\r\x1b[%dA", n-1)
}
