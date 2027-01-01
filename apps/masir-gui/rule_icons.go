package main

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Six are close to half of the row: with more, it reads as a row of buttons.
const (
	ruleIconsShown           = 6
	ruleIconSize     float32 = 20
	ruleIconRing     float32 = 1
	rulePictureSize  float32 = 15
	ruleIconsOverlap float32 = 2.5 // only the frames: over a picture, it cut logos and made light ones look larger
)

// ruleIconRow is the pictures in the header of the rules, and how many rules they leave
// out. It is comparable: the tiles are made again only when they differ.
type ruleIconRow struct {
	infos   [ruleIconsShown]info
	n, more int
}

// ruleIconKey is what the pictures are picked from, so a traffic sample or a status doesn't
// go through the rules again.
type ruleIconKey struct{ rules, pending uint64 }

func (a *app) ruleIcons(p palette) {
	ui.DynamicOn(func() ruleIconKey {
		a.uiRevision.Get()
		a.uiRules.Get()
		return ruleIconKey{a.rulesRev, a.rulePendingRev}
	}, func(ruleIconKey) {
		ui.DynamicOn(func() ruleIconRow { a.uiIcons.Get(); return a.pickRuleIcons() }, func(row ruleIconRow) {
			ui.Row().Style(style.Align(style.Center), style.NoShrink(true)).Children(func() {
				for i, info := range row.infos[:row.n] {
					tile := a.stackedRuleIcon(p, info)
					if i > 0 {
						tile.Style(style.Margin(0, 0, 0, -ruleIconsOverlap))
					}
				}
			})
			if row.more > 0 {
				label(fmt.Sprintf("+%d", row.more), sizeCaption, 15, 500, p.muted).Style(style.SingleLine(true))
			}
		})
	})
}

// stackedRuleIcon lies over the icon before it, so it is opaque and has a ring around it: the
// panel's own surfaces are translucent, and the other icon would show through them.
func (a *app) stackedRuleIcon(p palette, info info) ui.Element {
	inner := ruleIconSize - 2*ruleIconRing
	bg := style.Hex("#dcdfe4")
	if p.dark {
		bg = style.Hex("#4a4a4f") // lighter than the card, or a letter's tile is lost on it
	}
	ring := ui.Box().Style(style.Width(ruleIconSize), style.Height(ruleIconSize), style.Radius(6.5), style.Background(p.popup), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true))
	ring.Children(func() {
		ui.Box().Style(style.Width(inner), style.Height(inner), style.Radius(5), style.Background(bg), style.Overflow(style.Clip), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
			// As in the list's tiles: an application's icon brings its own empty edge, so it is
			// drawn larger than a flag or a website's, which has none, to look the same size.
			a.rulePicture(p, info, rulePictureSize*tw(7)/18, rulePictureSize)
		})
	})
	return ring
}

// pickRuleIcons picks the pictures a person knows at a glance: applications, flags and
// websites come before letters, and those before the signs for addresses and ports. Within
// each, the rules keep their order. A rule that is off isn't shown, nor a picture twice.
func (a *app) pickRuleIcons() ruleIconRow {
	rules := a.ruleList()
	infos := make([]info, 0, len(rules))
	seen := map[info]bool{}
	for _, r := range rules {
		if r.Disabled {
			continue
		}
		in := a.metaFor(r).info
		in.title, in.summary = "", "" // only the picture counts
		switch {
		case in.appPath != "":
			in = info{appPath: in.appPath, icon: in.icon}
		case in.flag != "":
			in = info{flag: in.flag}
		}
		looks := in
		if in.letter != "" && a.siteIcons.known[in.site] == nil {
			looks = info{letter: in.letter} // two sites with one letter look the same
		}
		if !seen[looks] {
			seen[looks] = true
			infos = append(infos, in)
		}
	}
	rank := func(in info) int {
		switch {
		case in.appPath != "", in.flag != "", a.siteIcons.known[in.site] != nil:
			return 0
		case in.letter != "":
			return 1
		}
		return 2
	}
	slices.SortStableFunc(infos, func(x, y info) int { return cmp.Compare(rank(x), rank(y)) })
	var row ruleIconRow
	row.n = copy(row.infos[:], infos)
	row.more = len(rules) - row.n
	return row
}
