package main

import (
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// rollDuration is how long a digit takes to roll to its new value.
const rollDuration = 250 * time.Millisecond

var easeRoll = ui.CubicBezier(0.2, 0.9, 0.25, 1)

// roll is what one digit slot remembers between frames: the digit it shows, and where its
// reel is heading, in digits along an endless reel (so it can keep turning the same way).
type roll struct {
	digit int
	pos   float32
}

// rolling is the number of the last frame a root remembers, to know which way it moved.
type rolling struct{ value float64 }

// rollingNumber draws text, in which every digit is a reel that rolls to its new value when
// it changes, up as the number grows and down as it shrinks. value is the number the text
// stands for, which says the direction; the other characters are drawn still. Digits are
// matched from the right, so a number that gains a digit keeps its units where they were.
func rollingNumber(key string, value float64, text string, size, line float32, weight int, color style.Color, monospace bool, source ...func() string) ui.Element {
	read := func() string { return text }
	if len(source) > 0 {
		read = source[0]
	}
	el := ui.Text(read).Key("roll-"+key).Label(read).Style(style.FontSize(size), style.FixedLineHeight(line), style.FontWeight(style.Weight(weight)), style.TextColor(color), style.FontFeatures("tnum"), style.NoShrink(true))
	if monospace {
		el.Style(style.Font("monospace"))
	}
	el.ContentTransition(ui.ContentTransition{Numeric: true, Animation: ui.Animation{Duration: rollDuration, Ease: easeRoll}})
	return el
}

func floor32(f float32) float32 {
	i := float32(int(f))
	if f < i {
		i--
	}
	return i
}

// speedParts splits a speed into the number and the unit that follows it.
func speedParts(bps uint64) (num, unit string) {
	s := speed(bps)
	i := strings.IndexAny(s, "KM")
	return s[:i], s[i:]
}
