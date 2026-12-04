// Package ui is masir's terminal look: clack-style logs, notes, prompts and the live
// picker, built on go-clack with width math that handles emoji and Persian text.
package ui

import (
	"os"
	"runtime"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/orochaa/go-clack/core"
	"golang.org/x/term"
)

// SetupBidi turns on go-clack's RTL shaping (CLACK_RTL) unless the terminal already
// lays out right-to-left text itself. MASIR_BIDI=on|off overrides the guess.
func SetupBidi() {
	if _, set := os.LookupEnv("CLACK_RTL"); set {
		return
	}
	// Pipes and scripts get the text as is; shaping is only for display.
	on := term.IsTerminal(int(os.Stdout.Fd())) && !terminalDoesBidi()
	switch strings.ToLower(os.Getenv("MASIR_BIDI")) {
	case "on", "1", "true":
		on = true
	case "off", "0", "false":
		on = false
	}
	if on {
		_ = os.Setenv("CLACK_RTL", "1")
	}
}

func terminalDoesBidi() bool {
	// Windows Terminal and the modern Windows console shape and order Persian/
	// Arabic themselves; applying masir's own visual reordering on top reverses
	// the text. Users on a terminal that doesn't can set MASIR_BIDI=on.
	if runtime.GOOS == "windows" {
		return true
	}
	return os.Getenv("TERM_PROGRAM") == "Apple_Terminal" ||
		os.Getenv("VTE_VERSION") != "" ||
		os.Getenv("KONSOLE_VERSION") != "" ||
		strings.Contains(os.Getenv("TERM"), "mlterm")
}

var (
	visualMu    sync.RWMutex
	visualCache = make(map[string]string, 256)
)

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// Visual puts right-to-left text (a Persian config name, say) in display order for
// terminals that don't do bidi. Apply it exactly once, to text from outside masir:
// subscription and config names, rule names, error messages. go-clack's options and
// the picker's items apply it themselves. Color codes are skipped, since reordering
// would scatter their characters.
func Visual(s string) string {
	if s == "" || os.Getenv("CLACK_RTL") == "" || isASCII(s) {
		return s
	}
	visualMu.RLock()
	if v, ok := visualCache[s]; ok {
		visualMu.RUnlock()
		return v
	}
	visualMu.RUnlock()

	v := computeVisual(s)

	visualMu.Lock()
	if len(visualCache) >= 2048 {
		clear(visualCache)
	}
	visualCache[s] = v
	visualMu.Unlock()
	return v
}

func computeVisual(s string) string {
	if strings.Contains(s, "\n") { // each line is its own paragraph
		lines := strings.Split(s, "\n")
		for i, l := range lines {
			lines[i] = Visual(l)
		}
		return strings.Join(lines, "\n")
	}
	if !strings.Contains(s, "\x1b") {
		return core.Visual(s)
	}
	var b strings.Builder
	start := 0
	for i := 0; i < len(s); {
		if s[i] != 0x1b {
			i++
			continue
		}
		b.WriteString(core.Visual(s[start:i]))
		end := skipEscape(s, i)
		b.WriteString(s[i:end])
		i, start = end, end
	}
	b.WriteString(core.Visual(s[start:]))
	return b.String()
}

// Width is how many terminal columns s takes, ignoring ANSI escapes.
func Width(s string) int {
	w := 0
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			i = skipEscape(s, i)
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		w += runeWidth(r)
		i += size
	}
	return w
}

// StripANSI removes ANSI escape sequences from s in a single pass.
func StripANSI(s string) string {
	if !strings.ContainsRune(s, 0x1b) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	start := 0
	for i := 0; i < len(s); {
		if s[i] != 0x1b {
			i++
			continue
		}
		b.WriteString(s[start:i])
		i = skipEscape(s, i)
		start = i
	}
	b.WriteString(s[start:])
	return b.String()
}

// Truncate cuts s to w columns, ending with "…" when it had to cut. Escapes are kept
// and colors reset, so a cut never leaks color into what follows.
func Truncate(s string, w int) string {
	if w <= 0 {
		for i := 0; i < len(s); {
			if s[i] == 0x1b {
				i = skipEscape(s, i)
				continue
			}
			return ""
		}
		return s
	}
	cols := 0
	cutAt := -1
	cutCols := 0
	escapedBeforeCut := false
	hasEscape := false
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			hasEscape = true
			i = skipEscape(s, i)
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		rw := runeWidth(r)
		if cutAt < 0 && cols+rw > w-1 {
			cutAt = i
			cutCols = cols
			escapedBeforeCut = hasEscape
		}
		cols += rw
		if cols > w {
			var b strings.Builder
			b.Grow(cutAt + 8)
			if !escapedBeforeCut {
				b.WriteString(s[:cutAt])
			} else {
				for j := 0; j < cutAt; {
					if s[j] == 0x1b {
						k := skipEscape(s, j)
						b.WriteString(s[j:k])
						j = k
						continue
					}
					_, sz := utf8.DecodeRuneInString(s[j:])
					b.WriteString(s[j : j+sz])
					j += sz
				}
			}
			_ = cutCols
			b.WriteString("…")
			if escapedBeforeCut {
				b.WriteString("\x1b[0m")
			}
			return b.String()
		}
		i += size
	}
	return s
}

// Pad right-pads s with spaces to w columns.
func Pad(s string, w int) string {
	if n := w - Width(s); n > 0 {
		return s + strings.Repeat(" ", n)
	}
	return s
}

// TermSize returns the output terminal's width and height, or (80, 24) when unreadable.
func TermSize() (int, int) {
	if w, h, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 0 && h > 0 {
		return w, h
	}
	return 80, 24
}

// TermWidth is the output terminal's width, 80 when it can't be read.
func TermWidth() int {
	w, _ := TermSize()
	return w
}

func termHeight() int {
	_, h := TermSize()
	return h
}

func skipEscape(s string, i int) int {
	j := i + 1
	if j < len(s) && s[j] == '[' {
		j++
		for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
			j++
		}
	}
	return min(j+1, len(s))
}

func runeWidth(r rune) int {
	switch {
	case r == 0 || unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf):
		return 0 // combining marks, zero-width joiners, variation selectors
	case r >= 0x1F1E6 && r <= 0x1F1FF:
		return 1 // a regional indicator; two make one 2-column flag
	case r >= 0x1F000,
		r >= 0x1100 && r <= 0x115F,
		r >= 0x2E80 && r <= 0xA4CF,
		r >= 0xAC00 && r <= 0xD7A3,
		r >= 0xF900 && r <= 0xFAFF,
		r >= 0xFE30 && r <= 0xFE4F,
		r >= 0xFF00 && r <= 0xFF60,
		r >= 0xFFE0 && r <= 0xFFE6:
		return 2
	}
	return 1
}
