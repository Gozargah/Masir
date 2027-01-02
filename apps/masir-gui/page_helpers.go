package main

import (
	"runtime"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// ---- building blocks ----

// trayLocation names where the app's tray icon lives: the menu bar on macOS, the
// system tray elsewhere.
func trayLocation() string {
	if runtime.GOOS == "darwin" {
		return "menu bar"
	}
	return "system tray"
}

// cardBox is the surface settings rows sit on.
func cardBox(p palette, fn func()) {
	card := ui.Column().Style(s.Radius(cardRadius), s.Background(p.card), s.BorderWidth(1), s.BorderColor(p.borderDefault), s.Overflow(s.Clip), s.NoShrink(true))
	if p.dark {
		card.Style(s.Shadow(s.BoxShadow{X: 0, Y: 1, Blur: 4, Spread: 0, Color: s.RGBA(0, 0, 0, 0.2)}))
	} else {
		card.Style(s.Shadow(s.BoxShadow{X: 0, Y: 1, Blur: 3, Spread: 0, Color: s.RGBA(0, 0, 0, 0.04)}))
	}
	card.Children(fn)
}

// cardRow is a row of a card: 10 and 12 of padding, the two ends apart.
func cardRow(key string, fn func()) {
	ui.Row().Key(key).Style(s.Padding(tw(2.5), tw(3)), s.Gap(tw(3)), s.Align(s.Center), s.Justify(s.SpaceBetween), s.NoShrink(true)).Children(fn)
}

func cardDivider(p palette) {
	ui.Box().Style(s.Height(0.5), s.Background(p.borderSubtle), s.NoShrink(true))
}

// titled is a titled group, with an action at the end of the title.
func titled(p palette, title string, action func(), fn func()) {
	ui.Column().Key("section-" + title).Style(s.NoShrink(true)).Children(func() {
		ui.Row().Style(s.Padding(0, tw(1)), s.Align(s.Center), s.Justify(s.SpaceBetween)).Style(s.Margin(0, 0, tw(1.5))).Children(func() {
			label(title, sizeCaption, 14, 600, p.muted).Style(s.LetterSpacing(0.5))
			if action != nil {
				action()
			}
		})
		fn()
	})
}

// pageInset is shared by each page's top inset and the header's bottom inset.
// Keep content containers flush with the header so these spaces remain equal.
const pageInset float32 = 12

// pageHeader is the back arrow and the centered title of a page. A change that takes long is
// said under the title, in the inset, so that nothing moves for it.
func (a *app) pageHeader(p palette, title string, actions ...func()) {
	actionGap := tw(2)
	sideWidth := max(tw(7), float32(len(actions))*(tw(6)+actionGap)-actionGap)
	ui.Row().Style(s.Padding(0, 0, pageInset)).Style(s.Align(s.Center), s.NoShrink(true)).Children(func() {
		ui.Row().Style(s.Width(sideWidth), s.NoShrink(true)).Children(func() {
			iconButton("back", iconBack, "Back", p, iconSM, variantGhost, 16).OnClick(func() {
				defer a.refreshUI()
				a.goBack()
			})
		})
		label(title, sizeTitle, 18, 600, p.text).Style(s.TextAlign(s.Center), s.Grow(1), s.SingleLine(true))
		ui.Row().Style(s.Width(sideWidth), s.NoShrink(true), s.Gap(actionGap)).Children(func() {
			for _, action := range actions {
				action()
			}
		})
		ui.DynamicOn(binding(a, a.stillWorking), func(working bool) {
			if working {
				label(stillWorking, sizeCaption, 14, 500, p.degraded).Style(s.Position(s.Absolute), s.Left(0), s.Right(0), s.Bottom(0), s.TextAlign(s.Center), s.SingleLine(true))
			}
		})
	})
}

// confirmGuard is how long a confirmation takes no click after it appears. It often comes
// up under the pointer, where the second half of a double-click would accept it.
const confirmGuard = 400 * time.Millisecond

// confirmReady reports whether a confirmation shown since then may be accepted. Call it
// from the click: the window's clock is what it reads.
func confirmReady(since time.Time) bool {
	return ui.Current().Now().Sub(since) >= confirmGuard
}

// button is the button of the design: primary is the blue one, full width.
func button(key, text string, primary, disabled, loading bool, p palette, cornerRadius ...float32) ui.Element {
	radius := tw(2)
	if len(cornerRadius) > 0 {
		radius = cornerRadius[0]
	}
	return designButton(key, text, primary, disabled, loading, p, 36, sizeBody, 14, radius)
}

func thinButton(key, text string, primary, disabled, loading bool, p palette) ui.Element {
	return designButton(key, text, primary, disabled, loading, p, 26, sizeCaption, 12, tw(1.5))
}

// thinIconButton is thinButton with an icon before its text.
func thinIconButton(key string, icon *ui.SVG, text string, p palette) ui.Element {
	return iconedButton(key, icon, text, false, false, false, p, 26, sizeCaption, 12, tw(1.5))
}

func designButton(key, text string, primary, disabled, loading bool, p palette, height, size, spinner, radius float32) ui.Element {
	return iconedButton(key, nil, text, primary, disabled, loading, p, height, size, spinner, radius)
}

// iconedButton is designButton with an icon before its text, when there is one. It is as
// high as the spinner, which takes its place while the button is loading.
func iconedButton(key string, icon *ui.SVG, text string, primary, disabled, loading bool, p palette, height, size, spinner, radius float32) ui.Element {
	bg, fg, hover := p.cardHover, p.text, p.cardActive
	if primary {
		bg, fg, hover = p.accent, s.Hex("#ffffff"), p.accentHover
	}
	b := ui.ButtonBase().Key(key).Label(text).Disabled(disabled || loading).Style(s.Height(height), s.Padding(0, tw(3.5)), s.Radius(radius), s.Gap(tw(1.5)), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true), s.Cursor(s.CursorPointer), s.Background(bg), s.TextColor(fg), s.Hover(s.Background(hover)), s.Disabled(s.Opacity(0.5)), ui.Animate(&ui.Transition{Animation: appMotion(120 * time.Millisecond), Colors: true}))
	b.Children(func() {
		switch {
		case loading:
			ui.Spinner().Style(s.Width(spinner), s.Height(spinner))
		case icon != nil:
			ui.Icon(icon).Style(s.FontSize(spinner), s.NoShrink(true))
		}
		ui.Text(text).Style(s.FontSize(size), s.FixedLineHeight(18), s.FontWeight(500))
	})
	return b
}

// inputColors keeps focused dark inputs readable over bright native material.
// Focus changes the border without washing out the field behind its placeholder.
func inputColors(p palette, focused bool) (background, border, placeholder s.Color) {
	background, border, placeholder = p.subdued, p.borderDefault, p.muted
	if focused {
		background, border = p.card, p.borderFocus
		if p.dark {
			background = s.RGBA(0, 0, 0, 0.35)
			placeholder = p.text.Alpha(0.8)
		}
	}
	return
}

const (
	inputHeight   float32 = 32
	inputRadius   float32 = 8
	inputLabelGap float32 = 4
)

type textEntryParts struct {
	Control ui.Element
	Input   *textControl
}

type textControl struct {
	ui.Element
	value  *ui.Signal[string]
	submit func(func())
}

func (t *textControl) OnSubmit(fn func()) *textControl { t.submit(fn); return t }
func (t *textControl) AutoFocus() *textControl {
	t.Element.AutoFocus(ui.FocusOptions{PreventScroll: true})
	return t
}
func (t *textControl) OnChange(fn func()) *textControl { t.Element.OnChange(fn); return t }

func inputLabel(p palette, title string) {
	label(strings.ToUpper(title), sizeCaption, 14, 600, p.muted).Style(s.LetterSpacing(0.4), s.Padding(0, 2))
}

// All text entry uses MyGo's native input behavior inside the same control surface.
// Only multiline editors grow taller; typography, icons and field chrome stay equal.
func textEntry(p palette, key, title string, value *string, placeholder string, icon *ui.SVG, iconColor s.Color, height float32, trailing func(), owners ...*app) textEntryParts {
	if icon == nil {
		icon = iconTag
	}
	var owner *app
	if len(owners) > 0 {
		owner = owners[0]
	}
	sig := ui.NewSignal(*value)
	if owner != nil {
		owner.trackText(value, sig)
	}
	multiline := height > inputHeight
	box := ui.Row().Key(key+"-control").Label(title+" input").Style(s.Height(max(inputHeight, height)), s.Gap(6), s.Padding(0, 10), s.Radius(inputRadius), s.Align(s.Center), s.NoShrink(true), s.MinWidth(0))
	if multiline {
		box.Style(s.Padding(8, 10), s.Align(s.Start))
	}
	in := &textControl{value: sig}
	box.Children(func() {
		glyph := ui.Icon(icon).Label(title+" icon").Style(s.FontSize(14), s.TextColor(iconColor), s.NoShrink(true))
		if multiline {
			glyph.Style(s.Margin(1, 0, 0, 0))
		}
		if multiline {
			area := ui.TextAreaBase(sig).Placeholder(placeholder)
			in.Element = area.Element
			in.submit = func(fn func()) { area.OnSubmit(fn) }
		} else {
			input := ui.TextInputBase(sig).Placeholder(placeholder)
			in.Element = input.Element
			in.submit = func(fn func()) { input.OnSubmit(fn) }
		}
		in.Key(key+"-input").Label(title).Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.MinHeight(0), s.AlignSelf(s.Stretch), s.FontSize(sizeSubhead), s.TextColor(p.text), s.Padding(0), s.PlaceholderColor(func() s.Color { _, _, c := inputColors(p, in.Focused()); return c }))
		if !multiline {
			in.Style(s.Padding(6, 0))
		}
		in.OnChange(func() {
			*value = sig.Peek()
			if owner != nil {
				owner.refreshUI()
			}
		})
		if trailing != nil {
			trailing()
		}
	})
	box.Style(s.Dynamic(func() s.Attr {
		bg, border, _ := inputColors(p, in.Focused())
		return s.Of(s.Background(bg), s.BorderWidth(1), s.BorderColor(border))
	}), s.Shadow(s.BoxShadow{Y: 1, Blur: 2, Color: s.RGBA(0, 0, 0, 0.02)}))
	return textEntryParts{Control: box, Input: in}
}

func labeledInput(p palette, key, title string, value *string, placeholder string, icon *ui.SVG, iconColor s.Color, height float32, trailing func(), owners ...*app) *textControl {
	var in *textControl
	ui.Column().Key(key).Style(s.Gap(inputLabelGap), s.NoShrink(true)).Children(func() {
		inputLabel(p, title)
		in = textEntry(p, key, title, value, placeholder, icon, iconColor, height, trailing, owners...).Input
	})
	return in
}

// pageArriving reports whether a page is moving into place on a height spring.
// x == 0 counts as arrived: the spring has not moved yet, so the page is still
// at its starting height and that measurement is the one to open at.
func (a *app) pageArriving(page pagePath) bool {
	if a.motion.instant || a.path != page {
		return false
	}
	if a.subpageMove {
		return a.motion.detail.x > 0 && a.motion.detail.x < 1
	}
	return a.motion.page.x > 0 && a.motion.page.x < 1
}

func (a *app) syncSubpageHeight(page pagePath, dst *float32, measured float32, ready bool) {
	if ready && a.pageArriving(page) {
		// A measurement taken while the pages move describes the frame, not the
		// page at rest; the frame that arrives applies it.
		ready = false
	}
	if ready {
		if abs32(*dst-measured) > 0.5 {
			*dst = measured
			a.animateNext()
		}
		if a.path == page {
			a.toHeight = *dst
		}
	} else {
		a.animateNext()
	}
}

func field(p palette, key, title string, value *string, placeholder string, icon *ui.SVG, iconColor s.Color, trailing func(), owners ...*app) *textControl {
	return labeledInput(p, key, title, value, placeholder, icon, iconColor, inputHeight, trailing, owners...)
}

// iconTile is the rounded square that holds an app's icon, a flag or a rule's icon. Its
// drawing fills a box of the tile's own content, so it sits in the middle whatever kind of
// drawing it is, and the border and corners stay clear of it.
func iconTile(p palette, draw func()) {
	ui.Box().Style(s.Width(tw(7)), s.Height(tw(7))).Style(s.Radius(7), s.Background(p.cardHover), s.BorderWidth(1), s.BorderColor(p.borderDefault), s.NoShrink(true), s.Overflow(s.Clip)).Children(func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center)).Children(draw)
	})
}

// accordion shows what fn builds below its header, as far open as the list's
// spring says: the height grows and the content fades in with it. It records
// how tall the content is when fully open.
func (a *app) accordion(key string, open bool, fn func()) {
	progress := func() float32 {
		a.uiFrame.Get()
		a.uiRevision.Get()
		if key == "servers" {
			return a.motion.servers.x
		}
		return a.motion.rules.x
	}
	ui.Show(func() bool {
		return progress() > 0 || (key == "servers" && a.open == sectionServers) || (key == "rules" && a.open == sectionRules)
	}, func() {
		host := ui.Column().Key("acc-"+key).Style(s.NoShrink(true), s.Overflow(s.ClipY), s.Background(a.palette.subdued), s.Radius(0, 0, tw(2), tw(2)))
		var inner ui.Element
		host.Children(func() { inner = ui.Column().Style(s.NoShrink(true)); inner.Children(fn) })
		innerSize := inner.Size()
		ui.Watch(innerSize.Get, func(v, _ ui.Size) {
			if v.Height > 0 {
				a.natural[key] = v.Height
				if key == "rules" && a.motion.elsePicker.settled() {
					a.rulesBase = v.Height - a.motion.elsePicker.x*a.elseHeight
				}
			}
		})
		host.Style(s.Height(func() float64 {
			f := progress()
			if size := innerSize.Get(); f >= 1 && (key != "rules" || a.motion.elsePicker.settled()) {
				return float64(size.Height)
			}
			return float64(f * a.openHeight(key))
		}), s.Opacity(func() float64 { return float64(progress()) }))
	})
}
