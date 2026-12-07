package main

import (
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestRuleFormPreservesTooltipColors(t *testing.T) {
	for _, dark := range []bool{false, true} {
		for _, panel := range []bool{false, true} {
			tt := newTestUI(func() {
				c := ui.Current()
				base := *c.Theme()
				wantFill, wantText := base.Resolve(s.Palette.Inverse), base.Resolve(s.Palette.InverseText)
				if wantFill == s.Transparent {
					wantFill = base.Text
				}
				if wantText == s.Transparent {
					wantText = base.Background
				}
				form := ruleFormTheme(paletteFor(), panel)
				if form.Inverse != wantFill || form.InverseText != wantText || form.InverseText.A == 0 {
					t.Errorf("dark=%v panel=%v: tooltip colors changed: fill=%+v text=%+v; want %+v %+v", dark, panel, form.Inverse, form.InverseText, wantFill, wantText)
				}
			}, 300, 100)
			tt.SetDark(dark)
			tt.Frame()
		}
	}
}
