package main

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	// Match the full footprint of the three swipe buttons, including their gaps.
)

func ruleRemoveWidth() float32 { return 3*tw(7) + 2*tw(1.5) }

func ruleRemoveButton(p palette, key string, height float32, busy bool) ui.Element {
	b := ui.ButtonBase().Key(key).Label("Remove").Style(s.Width(ruleRemoveWidth()), s.Height(height)).
		Style(s.Radius(6), s.Gap(tw(1.5)), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true), s.Cursor(s.CursorPointer)).Disabled(busy)
	bg := p.errorSurface
	b.Style(s.Hover(s.Background(p.cardActive)))
	b.Style(s.Background(bg)).Style(s.BorderWidth(1), s.BorderColor(p.errorBorder))
	b.Children(func() {
		ui.Icon(iconTrash).Style(s.FontSize(13), s.TextColor(p.errorC))
		label("Remove", sizeSubhead, 14, 500, p.errorC)
	})
	return b
}
