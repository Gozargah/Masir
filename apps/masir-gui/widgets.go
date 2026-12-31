package main

import (
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// ---- text ----

// ltr makes a paragraph read left to right whatever script it is in, so it starts at the
// left edge: the design aligns names to the left even when they are in Persian or Arabic.
func ltr(s string) string { return "‎" + s }

// ltrLabel is label for names that may be in a right-to-left script: it is only as wide as
// its text and sits at the left edge of its column, where the design aligns names.
func ltrLabel(s string, size, line float32, weight int, color style.Color) ui.Element {
	return label(ltr(s), size, line, weight, color).Style(style.AlignSelf(style.Start), style.SingleLine(true))
}

// label is text of the type scale: size and line height in DIPs, weight 400, 500 or 600.
func label(s string, size, line float32, weight int, color style.Color) ui.Element {
	return ui.Text(s).Style(style.FontSize(size), style.FixedLineHeight(line), style.FontWeight(style.Weight(weight)), style.TextColor(color))
}

// mono is label in the monospaced face, with digits of one width.
func mono(s string, size, line float32, weight int, color style.Color) ui.Element {
	return label(s, size, line, weight, color).Style(style.Font("monospace"), style.FontFeatures("tnum"))
}

// ---- states ----

// clearHover forgets the row under the pointer when its page or panel goes.
func (a *app) clearHover() {
	if a.hoverKey == "" {
		return
	}
	a.hoverKey = ""
	bump(a.uiHover)
}

// rowSurface gives a list row its background: base, or the hover colour while
// the pointer is over it. The hover lives in the app, not in the row, so a row
// rebuilt by a data update keeps its colour instead of fading in from the base
// again. OnHover bumps a signal rather than a page revision: only the row
// surfaces repaint.
func (a *app) rowSurface(row ui.Element, key string, base style.Color, p palette, active ...func() bool) ui.Element {
	row.Style(style.Dynamic(func() style.Attr {
		a.uiHover.Get()
		if len(active) > 0 {
			a.uiMenu.Get() // the predicate's only input; read before any return
			if active[0]() {
				return style.Background(p.cardActive)
			}
		}
		if a.hoverKey == key {
			return style.Background(p.cardHover)
		}
		return style.Background(base)
	}), ui.Animate(&ui.Transition{Animation: appMotion(120 * time.Millisecond), Colors: true}))
	row.OnHover(func(in bool) {
		if in {
			a.hoverKey = key
		} else if a.hoverKey == key {
			a.hoverKey = ""
		}
		bump(a.uiHover)
	})
	return row
}

// ---- buttons ----

type iconSize int

const (
	iconXS iconSize = iota // 20x20, icon 11
	iconSM                 // 24x24, icon 13
	iconMD                 // 28x28, icon 15
)

type iconVariant int

const (
	variantGhost iconVariant = iota
	variantSubtle
)

// iconButton is a square button showing an icon. glyph overrides the icon's size.
func iconButton(key string, icon *ui.SVG, title string, p palette, size iconSize, variant iconVariant, glyph float32) ui.Element {
	box, radius, def := tw(6), tw(1), float32(13)
	if size == iconXS {
		box, radius, def = tw(5), 4, 11
	}
	if size == iconMD {
		box, radius, def = tw(7), tw(1), 15
	}
	if glyph == 0 {
		glyph = def
	}
	b := ui.ButtonBase().Key(key).Label(title).Tooltip(title).Style(style.Width(box), style.Height(box), style.Radius(radius), style.Cursor(style.CursorPointer), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true), style.TextColor(p.muted), style.Hover(style.TextColor(p.text)), ui.Animate(&ui.Transition{Animation: appMotion(120 * time.Millisecond), Colors: true}))
	if variant == variantSubtle {
		b.Style(style.BorderWidth(1), style.BorderColor(p.borderSubtle), style.Background(p.cardHover), style.Hover(style.Background(p.cardActive)))
	} else {
		b.Style(style.Hover(style.Background(p.cardHover)))
	}
	b.Children(func() { ui.Icon(icon).Style(style.FontSize(glyph)) })
	return b
}

// copyButton copies text and says so in its own place: the icon is a check for a moment.
func copyButton(title, text string, build func(icon *ui.SVG, title string) ui.Element) {
	c := ui.Current()
	copied := ui.NewSignal(false)
	revert := func() {}
	ui.DynamicOn(copied.Get, func(done bool) {
		icon, name := iconCopy, title
		if done {
			icon, name = iconCheck, "Copied"
		}
		build(icon, name).OnClick(func() {
			c.WriteClipboard(text)
			c.Announce("Copied")
			copied.Set(true)
			revert()
			revert = c.After(2*time.Second, func() { copied.Set(false) })
		})
	})
}

// ---- switch ----

type switchSize int

const (
	switchDefault switchSize = iota // 38x22
	switchSubdued                   // 26x15
)

// nativeSwitch is the switch of the design: a rounded track with a white knob that slides
// and stretches under the pointer. It reports the new value when clicked.
func nativeSwitch(key, name string, on bool, size switchSize, disabled, loading bool, p palette, set func(bool), source ...func() bool) ui.Element {
	value := ui.NewSignal(on)
	if len(source) == 0 {
		return nativeSwitchOn(value, key, name, size, disabled, loading, p, set)
	}
	ui.Watch(source[0], func(v, _ bool) { value.Set(v) })
	return nativeSwitchOn(value, key, name, size, disabled, loading, p, func(next bool) {
		set(next)
		// A refused choice goes back. The source never changed, so the watch won't say so.
		value.Set(source[0]())
	})
}

// switchMotion moves the knob, and its track's colour with it: quick to leave, so the
// click is answered at once, and soft to land. The knob's place and width share it, which
// keeps the edge it is pressed against still while it stretches.
var switchMotion = ui.Animation{Duration: 240 * time.Millisecond, Ease: easeSwitch}

// nativeSwitchOn is nativeSwitch showing a value the caller holds.
func nativeSwitchOn(value *ui.Signal[bool], key, name string, size switchSize, disabled, loading bool, p palette, set func(bool)) ui.Element {
	trackW, trackH, pad, knob, travel, stretch := float32(38), float32(22), float32(2), float32(18), float32(16), float32(21)
	offBG, onBG := p.neutral.Alpha(0.3), p.switchOn
	knobShadow := style.RGBA(0, 0, 0, 0.25)
	if size == switchSubdued {
		trackW, trackH, pad, knob, travel, stretch = 26, 15, 1.5, 12, 11, 15
		offBG = p.neutral.Alpha(0.25)
		onBG = p.switchOn.Alpha(0.9)
		knobShadow = style.RGBA(0, 0, 0, 0.2)
	}
	sw := ui.ButtonBase().Key(key).Label(name).Disabled(disabled || loading).Style(style.Width(trackW), style.Height(trackH), style.Padding(pad), style.Radius(trackH/2), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Start), style.Cursor(style.CursorPointer), style.Disabled(style.Opacity(0.65)), style.Background(func() style.Color {
		if value.Get() {
			return onBG
		}
		return offBG
	}), ui.Animate(&ui.Transition{Animation: switchMotion, Colors: true}))
	sw.Children(func() {
		k := ui.Box().Style(style.Width(knob), style.Height(knob), style.Radius(knob/2), style.Background(style.Hex("#ffffff")), style.Shadow(style.BoxShadow{X: 0, Y: 1, Blur: 3, Color: knobShadow}), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center), style.Dynamic(func() style.Attr {
			// Pressed, the knob stretches towards the middle: from the left edge when off,
			// and from the right one when on, so it starts that much further left.
			if value.Get() {
				return style.Of(style.X(travel), style.GroupPressed(style.Width(stretch), style.X(travel-(stretch-knob))))
			}
			return style.Of(style.X(0), style.GroupPressed(style.Width(stretch), style.X(0)))
		}), ui.Animate(&ui.Transition{Animation: switchMotion, Pose: true, Size: true}))
		if loading {
			k.Children(func() { ui.Spinner().Style(style.Width(knob*0.6), style.Height(knob*0.6)) })
		}
	})
	return sw.Group().OnClick(func() { next := !value.Peek(); value.Set(next); set(next) })
}

// ---- segmented control ----

// segmentTrackPad and segmentTrackGap are the track's inside edge and the
// room between its options; the raised pill is measured from both.
const (
	segmentTrackPad float32 = 3
	segmentTrackGap float32 = 2
)

// segmented is the control of full width whose options share it equally. The
// raised background slides to the option at position, read every frame, while
// the labels change at once, so the control answers the click before the
// daemon does.
func segmented(key string, options []string, value *ui.Signal[int], p palette, position func() float32, set func(int)) ui.Element {
	trackBG := p.cardHover
	if !p.dark {
		trackBG = style.RGBA(20, 24, 32, 0.09)
	}
	track := ui.Row().Key(key).Style(style.Padding(segmentTrackPad), style.Gap(segmentTrackGap), style.Radius(tw(2)), style.Background(trackBG), style.NoShrink(true))
	size := track.Size()
	// The track's content box, less the gaps, split between the options. It
	// is measured rather than a percentage so the raised pill meets both
	// edges of a segment exactly.
	segmentWidth := func() float64 {
		w := float64(size.Get().Width)
		if w <= 0 {
			return 0
		}
		return (w - 2*float64(segmentTrackPad) - float64(segmentTrackGap)*float64(len(options)-1)) / float64(len(options))
	}
	indicatorBG := p.card
	if !p.dark {
		indicatorBG = style.Hex("#ffffff")
	}
	track.Children(func() {
		ui.Box().Style(
			style.Position(style.Absolute), style.Top(segmentTrackPad), style.Left(segmentTrackPad),
			style.Width(segmentWidth),
			style.Height(func() float64 {
				h := float64(size.Get().Height)
				if h <= 2*float64(segmentTrackPad) {
					return 0
				}
				return h - 2*float64(segmentTrackPad)
			}),
			style.X(func() float64 { return float64(position()) * (segmentWidth() + float64(segmentTrackGap)) }),
			style.Radius(6),
			style.Background(indicatorBG),
			style.BorderWidth(1), style.BorderColor(p.borderDefault),
			style.Shadow(style.BoxShadow{Y: 1, Blur: 2, Color: style.RGBA(0, 0, 0, 0.10)}),
			style.NoShrink(true),
		)
		for i, name := range options {
			seg := ui.ButtonBase().Key(name).Label(name).Style(style.Grow(1), style.Basis(0), style.Padding(5, 0), style.Radius(6), style.Cursor(style.CursorPointer), style.Align(style.Center), style.Justify(style.Center), style.TextColor(p.muted), style.Hover(style.TextColor(p.text)), style.Dynamic(func() style.Attr {
				if value.Get() != i {
					return style.Of(style.FontWeight(500))
				}
				return style.Of(style.TextColor(p.text), style.FontWeight(600))
			}), ui.Animate(&ui.Transition{Animation: appMotion(150 * time.Millisecond), Colors: true}))
			seg.Children(func() { ui.Text(name).Style(style.FontSize(sizeSubhead), style.FixedLineHeight(18)) })
			seg.OnClick(func() {
				if value.Peek() != i {
					value.Set(i)
					set(i)
				}
			})
		}
	})
	return track
}

// ---- badges ----

// badge is a small pill with an icon and text; h is its fixed height, or 0.
func badge(text string, icon *ui.SVG, fg, bg style.Color, h float32, glyph float32) {
	row := ui.Row().Style(style.Gap(tw(1)), style.Padding(tw(0.5), tw(1.5)), style.Radius(6), style.Background(bg), style.NoShrink(true), style.Align(style.Center))
	if h > 0 {
		row.Style(style.Height(h))
	}
	row.Children(func() {
		if icon != nil {
			ui.Icon(icon).Style(style.FontSize(glyph), style.TextColor(fg))
		}
		label(text, sizeCaption, 16, 500, fg).Style(style.SingleLine(true))
	})
}

// latencyBadge shows a measurement: a dot and the milliseconds, colored by how slow it is.
// ms is negative for a failed probe, latencyNotTested for one that wasn't made, and zero for
// none yet. It reports a click.
func latencyBadge(key string, ms int64, testing bool, p palette, source ...func() (int64, bool)) ui.Element {
	read := func() (int64, bool) { return ms, testing }
	if len(source) > 0 {
		read = source[0]
	}
	colors := func() (style.Color, style.Color, style.Color) {
		ms, pending := read()
		fg, bg, dot := p.tertiary, p.neutralSurface, style.Transparent
		switch {
		case ms < 0 && ms != latencyNotTested:
			fg, bg = p.errorC, p.errorSurface
		case ms > 0 && ms < degradedLatencyMS:
			fg, bg, dot = p.healthy, p.healthySurface, p.healthy
		case ms >= degradedLatencyMS && ms < 1000:
			fg, bg, dot = p.degraded, p.degradedSurface, p.degraded
		case ms >= 1000:
			fg, bg, dot = p.errorC, p.errorSurface, p.errorC
		}
		if pending {
			fg = fg.Alpha(.65)
			if dot == style.Transparent {
				dot = p.tertiary
			}
		}
		return fg, bg, dot
	}
	b := ui.ButtonBase().Key(key).Label("Test latency").Tooltip(func() string {
		if ms, _ := read(); ms == latencyNotTested {
			return "Not tested: this isn't a proxy server, and WARP is on"
		}
		return "Click to test latency"
	}).Style(style.Cursor(style.CursorPointer), style.NoShrink(true), style.Align(style.Center), style.Radius(4), style.Padding(2, 4.5, 3), style.Gap(tw(.5)), style.Background(func() style.Color { _, bg, _ := colors(); return bg }))
	c := ui.Current()
	start := c.Now()
	b.Children(func() {
		ui.Show(func() bool { _, _, dot := colors(); return dot != style.Transparent }, func() {
			dot := ui.Box().Style(style.Width(4), style.Height(4), style.MarginEnd(tw(.5)), style.NoShrink(true))
			ui.Watch(func() bool { _, pending := read(); return pending }, func(bool, bool) { dot.Repaint() })
			dot.Draw(func(paint *ui.Painter, r ui.Rect) {
				_, pending := read()
				_, _, color := colors()
				opacity := float32(1)
				if pending && !c.Preferences().ReduceMotion {
					opacity = .775 + .225*float32(math.Cos(2*math.Pi*float64(paint.Now().Sub(start)%latencyPulsePeriod)/float64(latencyPulsePeriod)))
					paint.RepaintNext()
				}
				paint.Fill(r, color.Alpha(opacity), 2)
			})
		})
		ui.Show(func() bool { v, _ := read(); return v > 0 }, func() {
			// The reel needs a number to start from; an empty text is painted
			// without the numeric run, so it never rolls.
			start := "0"
			if ms > 0 {
				start = strings.TrimSuffix(formatMs(ms), "ms")
			}
			number := rollingNumber(key+"-ms", start, sizeCaption, 14, 600, p.text, true, func() string { v, _ := read(); return strings.TrimSuffix(formatMs(v), "ms") })
			number.Style(style.TextColor(func() style.Color { fg, _, _ := colors(); return fg }))
			ui.Text("ms").Style(style.Font("monospace"), style.FontSize(sizeCaption), style.FixedLineHeight(14), style.FontWeight(600), style.TextColor(func() style.Color { fg, _, _ := colors(); return fg }))
		}, func() {
			ui.Text(func() string {
				v, _ := read()
				switch {
				case v == latencyNotTested:
					return "Not tested"
				case v < 0:
					return "Timeout"
				}
				return "—"
			}).Style(style.Font("monospace"), style.FontSize(sizeCaption), style.FixedLineHeight(14), style.FontWeight(600), style.TextColor(func() style.Color { fg, _, _ := colors(); return fg }))
		})
	})
	return b
}

func formatMs(ms int64) string {
	s := fmt.Sprint(ms)
	if len(s) > 3 {
		s = s[:len(s)-3] + "," + s[len(s)-3:]
	}
	return s + "ms"
}

// ---- search ----

// searchInput is the search field of the design: a magnifier, the text, and a clear
// button once there is some; it has no box of its own.
func searchInput(key string, value *string, placeholder string, p palette, args ...any) {
	var owner *app
	autofocus := true
	for _, arg := range args {
		switch v := arg.(type) {
		case bool:
			autofocus = v
		case *app:
			owner = v
		}
	}
	sig := ui.NewSignal(*value)
	if owner != nil {
		owner.trackText(value, sig)
	}
	ui.Row().Key(key).Style(style.Grow(1), style.Height(tw(7)), style.Align(style.Center), style.Padding(0, tw(1.5), 0, 0), style.Gap(8)).Children(func() {
		ui.Icon(iconSearch).Style(style.FontSize(12), style.TextColor(p.tertiary), style.NoShrink(true))
		input := ui.TextInputBase(sig).Placeholder(placeholder).OnChange(func() {
			*value = sig.Peek()
			if owner != nil {
				owner.refreshUI()
			}
		})
		in := input.Key(key+"-input").Label(placeholder).Style(style.PlaceholderColor(p.muted), style.Grow(1), style.MinWidth(0), style.FontSize(sizeCaption), style.TextColor(p.text))
		if autofocus {
			in.AutoFocus(ui.FocusOptions{PreventScroll: true})
		}
		ui.Show(func() bool { return sig.Get() != "" }, func() {
			clear := ui.ButtonBase().Key(key+"-clear").Label("Clear search").Style(style.Width(tw(4)), style.Height(tw(4)), style.Radius(tw(2)), style.Background(p.cardHover), style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorPointer), style.NoShrink(true)).OnClick(func() {
				sig.Set("")
				*value = ""
				if owner != nil {
					owner.refreshUI()
				}
			})
			clear.Children(func() { ui.Icon(iconX).Style(style.FontSize(10), style.TextColor(p.muted)) })
		})
	})
}

// ---- flags and names ----

// flagOf splits a leading flag emoji (two regional indicators) from a name.
func flagOf(name string) (flag, rest string) {
	r0, w0 := utf8.DecodeRuneInString(name)
	if w0 == 0 || !isRegional(r0) {
		return "", name
	}
	r1, w1 := utf8.DecodeRuneInString(name[w0:])
	if w1 == 0 || !isRegional(r1) {
		return "", name
	}
	end := w0 + w1
	return name[:end], strings.TrimSpace(name[end:])
}

// isRegional reports whether r is one of the regional indicator symbols a flag emoji is
// made of.
func isRegional(r rune) bool { return r >= 0x1F1E6 && r <= 0x1F1FF }

// emojiCode is the two-letter country code a flag emoji stands for, or "" for anything
// else.
func emojiCode(flag string) string {
	r0, w0 := utf8.DecodeRuneInString(flag)
	if w0 == 0 || !isRegional(r0) {
		return ""
	}
	r1, w1 := utf8.DecodeRuneInString(flag[w0:])
	if w1 == 0 || w0+w1 != len(flag) || !isRegional(r1) {
		return ""
	}
	buf := [2]byte{byte(r0 - 0x1F1E6 + 'A'), byte(r1 - 0x1F1E6 + 'A')}
	return string(buf[:])
}

// flagCode is the code to draw a flag by: the one its emoji stands for, or itself when it
// is already a two-letter code. UK is normalized to GB, whose drawing is bundled.
func flagCode(flag string) string {
	code := ""
	if c := emojiCode(flag); c != "" {
		code = c
	} else if len(flag) == 2 && isASCIILetter(flag[0]) && isASCIILetter(flag[1]) {
		buf := [2]byte{asciiUpperByte(flag[0]), asciiUpperByte(flag[1])}
		code = string(buf[:])
	}
	if code == "UK" {
		return "GB"
	}
	return code
}

func isASCIILetter(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

func asciiUpperByte(b byte) byte {
	if b >= 'a' && b <= 'z' {
		return b - ('a' - 'A')
	}
	return b
}

// countryOf is the English name of the country a flag emoji stands for, or "" when it
// stands for none.
func countryOf(flag string) string {
	code := emojiCode(flag)
	if code == "" {
		return ""
	}
	return countryName(code)
}

// serverTitle is what a server is called in the panel: its country when the name starts
// with a flag (the provider's own name, often in another script, goes to the subtitle),
// else the name. A server without a flag gets the globe.
func serverTitle(name string) (flag, title, detail string) {
	flag, rest := flagOf(name)
	if country := countryOf(flag); country != "" {
		return flag, country, rest
	}
	if flag == "" {
		flag = "🌐"
	}
	return flag, rest, ""
}

// speed formats bytes per second as the footer shows them: "12KB/s". Only no traffic at
// all is "0KB/s"; a trickle keeps a decimal, or it would look like a dead connection.
func speed(bps uint64) string {
	switch {
	case bps >= 10<<20:
		return fmt.Sprintf("%.0fMB/s", float64(bps)/(1<<20))
	case bps >= 1<<20:
		return fmt.Sprintf("%.1fMB/s", float64(bps)/(1<<20))
	case bps > 0 && bps < 1<<10:
		return fmt.Sprintf("%.1fKB/s", max(float64(bps)/1024, 0.1))
	default:
		return fmt.Sprintf("%.0fKB/s", float64(bps)/1024)
	}
}
