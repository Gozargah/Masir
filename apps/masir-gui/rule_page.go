package main

import (
	"math"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// What the rule editor and the pages it opens are made of: a header, what stays over the
// rows, the rows, and a footer. The rows are a virtual list, as a rule can hold hundreds of
// entries and the geo data has close to two thousand lists. Each row says how tall it is,
// so the page knows its height with only those on screen built.

type ruleRow struct {
	key, label string // the label is for a screen reader
	height     float32
	header     bool // stays at the top while its rows scroll under it
	joined     bool // no line over it on a card
	draw       func()
}

const (
	ruleRowHeight     float32 = 40 // a title
	ruleRowTallHeight float32 = 48 // a title and a line under it
	ruleLinkHeight    float32 = 34 // an action on a card
	rulePickHeight    float32 = 560
	ruleEditHeight    float32 = 620
)

// rulePage says what one of these pages shows. rows are made anew when key changes.
type ruleLayout struct {
	path   pagePath
	title  string
	action func() // at the end of the header
	top    func()
	key    func() any
	rows   func() []ruleRow
	footer func()
	// keep has the page not shrink while it is open, so a list that gets shorter as
	// somebody types doesn't move the window under the field.
	keep bool
	list *listState
}

// ruleHeight is how tall a rule page was the last time it was drawn, which is the best
// guess at how tall it opens. Nil for other pages.
func (a *app) ruleHeight(path pagePath) *float32 {
	if !isRulePage(path) {
		return nil
	}
	if a.ruleHeights == nil {
		a.ruleHeights = map[pagePath]*float32{}
	}
	if a.ruleHeights[path] == nil {
		a.ruleHeights[path] = new(float32)
	}
	return a.ruleHeights[path]
}

func (a *app) ruleLayout(p palette, l ruleLayout) {
	if l.list == nil {
		l.list = new(listState)
	}
	var header, top, footer ui.Element
	var rowsHeight, tallest float32
	ui.Column().Key("rule-page").Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		header = ui.Column().Style(s.Padding(pageInset, pageInset, 0), s.NoShrink(true))
		header.Children(func() { a.ruleHeader(p, l.title, l.action) })
		top = ui.Column().Style(s.Padding(0, pageInset), s.NoShrink(true))
		if l.top != nil {
			top.Children(l.top)
		}
		body := ui.Column().Style(s.Grow(1), s.Basis(0), s.MinHeight(0))
		body.Children(func() {
			if l.rows == nil {
				return
			}
			ui.DynamicOn(func() any { a.uiRevision.Get(); return l.key() }, func(any) {
				rows := l.rows()
				rowsHeight = 0
				for _, r := range rows {
					rowsHeight += r.height
				}
				l.list.Key = func(i int) any { return rows[i].key }
				l.list.Label = func(i int) string { return rows[i].label }
				l.list.Header = nil
				for _, r := range rows {
					if r.header {
						l.list.Header = func(i int) bool { return rows[i].header }
						break
					}
				}
				list := indexedList(l.list, len(rows), func(i int) {
					ui.Column().Style(s.Height(rows[i].height), s.NoShrink(true)).Children(rows[i].draw)
				})
				containListScroll(list).Label(l.title+" choices").Style(s.Grow(1), s.Basis(0), s.MinHeight(0), s.Padding(0, pageInset)).ScrollbarInsets(s.Pad(0, 2, 0))
			})
		})
		footer = ui.Column().Style(s.Padding(0, pageInset, pageInset), s.NoShrink(true))
		if l.footer != nil {
			footer.Children(l.footer)
		}
	})
	height := a.ruleHeight(l.path)
	measure := func() {
		h, t, f := header.Bounds().H, top.Bounds().H, footer.Bounds().H
		var measured float32
		if h > 0 && f > 0 {
			measured = min(pageOf(l.path).height, float32(math.Ceil(float64(h+t+rowsHeight+f+2*panelBorderWidth()))))
			if l.keep {
				tallest = max(tallest, measured)
				measured = tallest
			}
		}
		a.syncSubpageHeight(l.path, height, measured, measured > 0)
		if a.path == l.path {
			a.settleHeight()
		}
	}
	loop := ui.OnFrame(func(ui.Frame) bool {
		measure()
		return a.pageArriving(l.path)
	})
	ui.Watch(a.uiRevision.Get, func(uint64, uint64) { loop.Start() })
	hs, ts, fs := header.Size(), top.Size(), footer.Size()
	ui.Watch(func() [3]ui.Size { return [3]ui.Size{hs.Get(), ts.Get(), fs.Get()} }, func([3]ui.Size, [3]ui.Size) { measure() })
}

// ruleHeader is pageHeader with room for the switch at its end.
func (a *app) ruleHeader(p palette, title string, action func()) {
	const side float32 = 38
	ui.Row().Style(s.Padding(0, 0, pageInset), s.Align(s.Center), s.NoShrink(true)).Children(func() {
		ui.Row().Style(s.Width(side), s.NoShrink(true)).Children(func() {
			iconButton("back", iconBack, "Back", p, iconSM, variantGhost, 16).OnClick(func() {
				defer a.refreshUI()
				a.goBack()
			})
		})
		label(title, sizeTitle, 18, 600, p.text).Style(s.TextAlign(s.Center), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
		ui.Row().Style(s.Width(side), s.NoShrink(true), s.Justify(s.End)).Children(func() {
			if action != nil {
				action()
			}
		})
	})
}

// ---- rows ----

func ruleHeadingText(p palette, title string) ui.Element {
	return label(title, sizeCaption, 14, 600, p.muted).Style(s.LetterSpacing(0.5), s.SingleLine(true))
}

// headingRow titles the rows after it. The first on a page needs no room over it.
func headingRow(p palette, key, title string, first bool) ruleRow {
	gap := float32(10)
	if first {
		gap = 0
	}
	return ruleRow{key: "heading-" + key, label: title, height: gap + 20, draw: func() {
		ui.Column().Style(s.Padding(gap, 2, 6)).Children(func() { ruleHeadingText(p, title) })
	}}
}

// lineRow is a sentence among the rows, as why a list is short.
func lineRow(p palette, key, text string, busy bool) ruleRow {
	return ruleRow{key: key, label: text, height: 28, draw: func() {
		ui.Row().Style(s.Padding(6, 2), s.Gap(6), s.Align(s.Center)).Children(func() {
			if busy {
				ui.Spinner().Style(s.Width(12), s.Height(12), s.NoShrink(true))
			}
			label(text, sizeCaption, 16, 400, p.muted).Style(s.SingleLine(true), s.MinWidth(0))
		})
	}}
}

// onCard puts rows on one card between them.
func onCard(p palette, rows []ruleRow) []ruleRow {
	for i := range rows {
		first, last, line, draw := i == 0, i == len(rows)-1, i > 0 && !rows[i].joined, rows[i].draw
		rows[i].draw = func() { ruleCardPart(p, first, last, line, draw) }
	}
	return rows
}

func ruleCardPart(p palette, first, last, line bool, draw func()) {
	top, bottom, edge := float32(0), float32(0), float32(0)
	if first {
		top, edge = cardRadius, 1
	}
	if last {
		bottom = cardRadius
	}
	card := ui.Column().Style(s.Grow(1), s.Basis(0), s.MinHeight(0), s.Background(p.card), s.Radius(top, top, bottom, bottom), s.Overflow(s.Clip), s.BorderColor(p.borderDefault))
	if last {
		card.Style(s.BorderWidth(edge, 1, 1, 1))
	} else {
		card.Style(s.BorderWidth(edge, 1, 0, 1))
	}
	card.Children(func() {
		if line {
			ui.Box().Style(s.Height(1), s.Background(p.borderSubtle), s.NoShrink(true))
		}
		draw()
	})
}

// ruleCardRow is what a row of a card holds: a click takes all of it.
func ruleCardRow(key, name string, p palette, click func(), draw func()) ui.Element {
	row := ui.Row()
	if click != nil {
		row = ui.ButtonBase().Label(name).Style(s.Cursor(s.CursorPointer), s.Hover(s.Background(p.cardHover))).OnClick(click)
	}
	row.Key(key).Style(s.Grow(1), s.Basis(0), s.MinHeight(0), s.Padding(0, 10), s.Gap(10), s.Align(s.Center), s.Justify(s.Start))
	return row.Children(draw)
}

// ruleRowText is a row's title, with a smaller line under it.
func ruleRowText(p palette, title, detail string) {
	ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Gap(1)).Children(func() {
		ltrLabel(title, sizeSubhead, 16, 600, p.text).Style(s.MaxWidth(s.Percent(100)))
		if detail != "" {
			ltrLabel(detail, sizeCaption, 14, 400, p.muted).Style(s.MaxWidth(s.Percent(100)))
		}
	})
}

func ruleChevron(p palette) {
	ui.Icon(iconChevronRight).Style(s.FontSize(13), s.TextColor(p.tertiary), s.NoShrink(true))
}

// linkColor is the color of an action that is only words.
func (p palette) linkColor() s.Color {
	if p.dark {
		return s.Hex("#5aacff")
	}
	return p.accent
}

// ruleLink is an action that is only words.
func ruleLink(key, text string, p palette, click func()) ui.Element {
	b := ui.ButtonBase().Key(key).Label(text).Style(s.Cursor(s.CursorPointer), s.NoShrink(true), s.Radius(4), s.TextColor(p.linkColor()), s.Hover(s.Opacity(0.8)), s.Disabled(s.Opacity(0.5))).OnClick(click)
	b.Children(func() {
		ui.Text(text).Style(s.FontSize(sizeSubhead), s.FixedLineHeight(16), s.FontWeight(600), s.SingleLine(true))
	})
	return b
}

// linkRow is a link among the rows. Only the link has a name, as the rest of the row does
// nothing.
func linkRow(key, text string, p palette, click func()) ruleRow {
	return ruleRow{key: key, height: 28, draw: func() {
		ui.Row().Style(s.Padding(8, 2, 4)).Children(func() { ruleLink(key, text, p, click) })
	}}
}

// cardLinkRow is an action that is the last row of a card.
func cardLinkRow(key, text string, p palette, click func()) ruleRow {
	return ruleRow{key: key, label: text, height: ruleLinkHeight, draw: func() {
		ruleCardRow(key, text, p, click, func() {
			label(text, sizeSubhead, 16, 600, p.linkColor()).Style(s.SingleLine(true))
		})
	}}
}

// ---- over and under the rows ----

// topItem is one thing of those over the rows, with the room under it.
func topItem(fn func()) { ui.Column().Style(s.Padding(0, 0, 8), s.NoShrink(true)).Children(fn) }

// ruleWarning is something the person should know before the rest, with what to do about it.
func ruleWarning(p palette, name, text, action string, do func()) {
	ui.Column().Label(name).Style(s.Padding(9, 10), s.Gap(5), s.Radius(cardRadius), s.Background(p.degradedSurface), s.BorderWidth(1), s.BorderColor(p.degraded.Alpha(0.3)), s.NoShrink(true)).Children(func() {
		label(text, sizeCaption, 15, 400, p.degraded)
		if action != "" {
			ui.Row().Children(func() { ruleLink("warning-action", action, p, do) })
		}
	})
}

// ruleProblem is why a field is refused, under it. It is an empty column without one, so
// the field above keeps its focus and its text.
func (a *app) ruleProblem(p palette, key string, text func() string) {
	ui.DynamicOn(binding(a, text), func(msg string) {
		if msg != "" {
			topItem(func() { label(msg, sizeCaption, 15, 400, p.errorC).Key(key).Style(s.Padding(0, 2)) })
		}
	})
}

// ruleField is the field at the top of a page that picks something.
func (a *app) ruleField(p palette, key, title, placeholder string, value *string, icon *ui.SVG, refused func() bool, submit func()) {
	topItem(func() {
		entry := textEntry(p, key, title, value, placeholder, icon, p.muted, inputHeight, func() {
			ui.Show(binding(a, func() bool { return *value != "" }), func() {
				iconButton(key+"-clear", iconX, "Clear "+strings.ToLower(title), p, iconXS, variantGhost, 11).OnClick(func() {
					defer a.refreshUI()
					*value = ""
				})
			})
		}, a)
		entry.Input.AutoFocus().OnSubmit(func() { submit(); a.refreshUI() })
		in := entry.Input
		entry.Control.Style(s.Dynamic(func() s.Attr {
			a.uiRevision.Get()
			_, border, _ := inputColors(p, in.Focused())
			if refused() {
				border = p.errorC
			}
			return s.BorderColor(border)
		}))
	})
}

// choiceButtons are a few answers side by side, of which one holds. index is -1 while
// none is picked.
func (a *app) choiceButtons(p palette, key, name string, height float32, index func() int, pick func(int), titles []string, icons []*ui.SVG, colors []s.Color) {
	sig := ui.NewSignal(index())
	ui.Watch(binding(a, index), func(v, _ int) { sig.Set(v) })
	parts := ui.SegmentedBase(sig)
	parts.Group.Key(key).Label(name).Style(s.Gap(8), s.NoShrink(true)).Children(func() {
		for i, title := range titles {
			b := parts.Segment().Key(title).Label(title).Disabled(binding(a, func() bool { return a.rulePage.busy })).
				Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Height(height), s.Radius(8), s.Gap(3), s.Direction(s.Vertical), s.Align(s.Center), s.Justify(s.Center), s.Cursor(s.CursorPointer))
			b.Style(s.Dynamic(func() s.Attr {
				if sig.Get() == i {
					return s.Of(s.Background(p.accentSurface), s.BorderWidth(1), s.BorderColor(p.accent))
				}
				return s.Of(s.Background(p.card), s.BorderWidth(1), s.BorderColor(p.borderDefault), s.Hover(s.Background(p.cardActive)))
			}))
			b.Children(func() {
				if icons != nil {
					ui.Icon(icons[i]).Style(s.FontSize(15), s.TextColor(colors[i]))
				}
				label(title, sizeSubhead, 16, 600, p.text).Style(s.SingleLine(true))
			})
		}
	})
	parts.Group.OnChange(func() {
		defer a.refreshUI()
		pick(sig.Peek())
	})
}

// ruleButtons are the buttons at the foot of a page, as wide as each other.
func ruleButtons(fn func()) { ui.Row().Style(s.Gap(8), s.NoShrink(true)).Children(fn) }

func ruleButton(key, text string, primary bool, p palette, click func()) ui.Element {
	return designButton(key, text, primary, false, false, p, 28, sizeSubhead, 12, 7).Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Padding(0, 6)).OnClick(click)
}

// radioRow is one of the answers of a card of which one holds.
func radioRow(p palette, key, title, detail string, on func() bool, click func()) ruleRow {
	return ruleRow{key: key, label: title, height: ruleRowTallHeight, draw: func() {
		row := ruleCardRow(key, title+". "+detail, p, click, func() {
			ruleRowText(p, title, detail)
			ui.DynamicOn(on, func(on bool) {
				dot := ui.Box().Style(s.Width(16), s.Height(16), s.Radius(8), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center))
				if !on {
					dot.Style(s.BorderWidth(1.5), s.BorderColor(p.tertiary))
					return
				}
				dot.Style(s.Background(p.accent)).Children(func() {
					ui.Icon(iconCheck).Style(s.FontSize(10), s.TextColor(s.Hex("#ffffff")))
				})
			})
		})
		row.Role(ui.RoleRadio).Checked(on)
		row.Style(s.Dynamic(func() s.Attr {
			if on() {
				return s.Background(p.accentSurface)
			}
			return s.Of()
		}))
	}}
}
