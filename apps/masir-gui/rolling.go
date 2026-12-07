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

// rollingNumber draws text whose digits crossfade to their new value through
// MyGo's numeric content transition; the other characters stay still.
func rollingNumber(key, text string, size, line float32, weight int, color style.Color, monospace bool, source ...func() string) ui.Element {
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

// speedParts splits a speed into the number and the unit that follows it.
func speedParts(bps uint64) (num, unit string) {
	s := speed(bps)
	i := strings.IndexAny(s, "KM")
	return s[:i], s[i:]
}
