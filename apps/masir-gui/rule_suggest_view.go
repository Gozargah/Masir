package main

import (
	"math"
	"slices"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// The rules that could be added, as rows of the rules list under the rules the search found.
// Picking one unfolds it in place, and a tap on where it goes makes the rule.

// offerTargets are where an offer can go, in the order of its buttons.
var offerTargets = []string{"proxy", "direct", "block"}

// pickOffer unfolds an offer, or folds it. One is open at a time.
func (a *app) pickOffer(id string) {
	st := &a.ruleFind
	if st.sending != "" {
		return
	}
	open := st.picked != id
	st.fold()
	if open {
		st.picked = id
	}
}

func (st *ruleFind) pickedOffer() (ruleOffer, bool) {
	i := slices.IndexFunc(st.offers, func(o ruleOffer) bool { return o.id == st.picked })
	if st.picked == "" || i < 0 {
		return ruleOffer{}, false
	}
	return st.offers[i], true
}

// addOffer makes the rule of the unfolded offer, as the editor would.
func (a *app) addOffer(target string) {
	st := &a.ruleFind
	o, ok := st.pickedOffer()
	if !ok || st.sending != "" {
		return
	}
	rule := decodeRule(nil)
	rule.add(o.key, o.values...)
	match, err := rule.matchJSON()
	if err != nil {
		st.err = err.Error()
		return
	}
	st.sending, st.err = target, ""
	session, send := st.session, a.namedRules(&pb.RoutingRule{RuleJson: match, Target: target})
	a.async(func() {
		ctx, cancel := rpc()
		defer cancel()
		rules, err := send(ctx)
		a.postUI(func() {
			// Something else may have been typed since, or the panel closed.
			mine := st.session == session
			if mine {
				st.sending = ""
			}
			if err != nil {
				msg := reportError("Save rule", err, "check the rule and try again")
				if mine && a.open == sectionRules && a.path == mainPath {
					st.err = msg
				} else {
					a.actionError("Couldn't save the rule", msg)
				}
				return
			}
			a.showSavedRules("", rules)
			if mine {
				a.showAddedRule(rules[0].RuleTag)
			}
			bump(a.uiRules)
		})
	})
}

// showAddedRule clears the search, so the list is whole again with the new rule at its top,
// and lights its row.
func (a *app) showAddedRule(tag string) {
	a.ruleQuery = ""
	a.ruleFind.forget()
	a.ruleFind.added, a.ruleFind.addedAt = tag, time.Time{}
	a.ruleScrollKey, a.ruleScrollRow = "", 0
	a.rulesList.resume = nil
	a.rulesList.ScrollTo(0, style.Start)
}

// editOffer opens the editor with the offer as its first answer.
func (a *app) editOffer(o ruleOffer) {
	if a.ruleFind.sending == "" {
		a.newRuleAbout(o.start)
	}
}

// ---- the rows ----

// ruleHeadingHeight is the height of a heading among the rules.
const ruleHeadingHeight float32 = 24

// ruleFindHeading stays at the top while its rows scroll under it.
func ruleFindHeading(p palette, title string) {
	ui.Row().Key("rule-heading").Style(style.Background(p.listHeader), style.Margin(0, -tw(1.5), 0, -tw(1)), style.Padding(0, tw(3)), style.Height(ruleHeadingHeight), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		label(title, sizeMicro, 14, 600, p.muted).Style(style.LetterSpacing(0.5), style.SingleLine(true))
	})
}

// offerRow is a rule that could be added. All of it is the button; the plus says what it is.
func (a *app) offerRow(p palette, row int, o ruleOffer) {
	st := &a.ruleFind
	picked := binding(a, func() bool { return st.picked == o.id })
	progress := a.unfolding(picked, &st.height, func(height float32) {
		if list := a.rulesList.list; list != nil && list.Valid() && st.picked == o.id {
			list.Reveal(row, 0, height)
		}
	})
	var outer ui.Element
	outer = ui.Column().Key("offer").Style(style.Margin(0, -tw(1.5), 0, -tw(1)), style.Padding(0, tw(1.5), 0, tw(1)), style.NoShrink(true), style.Background(func() style.Color {
		return p.cardHover.Alpha(progress.shown())
	}))
	outer.Children(func() {
		line := style.BorderColor(func() style.Color { return p.borderDefault.Alpha(progress.shown()) })
		ui.Box().Style(style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Left(0), style.Right(0), style.BorderWidth(1, 0), line)
		head := ui.ButtonBase().Key("offer-row").Label("Add a rule for "+o.title+": "+o.detail).Expanded(picked).Style(style.MinHeight(tw(12)), style.Padding(tw(1), tw(0.5), tw(1), tw(1.5)), style.Radius(tw(2)), style.Gap(tw(2.5)), style.Align(style.Center), style.Justify(style.Start), style.Cursor(style.CursorPointer), style.NoShrink(true))
		a.rowSurface(head, "offer:"+o.id, style.Color{}, p, func() bool { return st.at == offerItemKey(o) && st.where == 0 })
		head.Children(func() {
			iconTile(p, func() { a.rulePicture(p, o.pic, tw(7), 18) })
			ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
				ltrLabel(o.title, sizeBody, 17, 500, p.text).Style(style.MaxWidth(style.Percent(100)))
				ui.DynamicOn(picked, func(asks bool) {
					text := o.detail
					if asks {
						text = o.ask
					}
					label(text, sizeCaption, 14, 400, p.muted).Style(style.SingleLine(true))
				})
			})
			plus := ui.Box().Style(style.Width(tw(7)), style.Height(tw(7)), style.Radius(tw(1)), style.BorderWidth(1), style.BorderColor(p.borderSubtle), style.Background(p.cardHover), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true), style.Opacity(func() float64 { return 1 - float64(progress.shown()) }))
			plus.Children(func() { ui.Icon(iconPlus).Style(style.FontSize(12), style.TextColor(p.muted)) })
		})
		head.OnClick(func() {
			defer a.refreshUI()
			st.at = ""
			a.pickOffer(o.id)
		})
		progress.body(func() { a.offerChoices(p, o) })
	})
	progress.outer = outer
}

// offerChoices asks where the rule goes. Nothing is chosen: a default would send traffic
// around the proxy, or block it, by accident.
func (a *app) offerChoices(p palette, o ruleOffer) {
	st := &a.ruleFind
	ui.Column().Style(style.Padding(tw(1), tw(0.5), tw(1.5), tw(1.5)), style.Gap(tw(2)), style.NoShrink(true)).Children(func() {
		ui.Row().Role(ui.RoleGroup).Label(o.ask).Style(style.Gap(tw(1.5)), style.NoShrink(true)).Children(func() {
			for i, to := range []struct {
				name        string
				fg, surface style.Color
			}{{"Proxy", p.healthy, p.healthySurface}, {"Direct", p.direct, p.directSurface}, {"Block", p.errorC, p.errorSurface}} {
				target := offerTargets[i]
				b := ui.ButtonBase().Key("to-"+target).Label("Send to "+to.name).Disabled(binding(a, func() bool { return st.sending != "" })).Style(
					style.Grow(1), style.Basis(0), style.MinWidth(0), style.Height(tw(8)), style.Radius(6), style.BorderWidth(1), style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorPointer), style.Background(to.surface),
					style.Dynamic(func() style.Attr {
						a.uiHover.Get()
						a.uiRevision.Get()
						look := style.Of(style.BorderColor(style.Color{}), style.Hover(style.BorderColor(to.fg.Alpha(0.5))))
						if st.where == i+1 {
							look = style.BorderColor(to.fg)
						}
						if st.sending != "" && st.sending != target {
							return style.Of(look, style.Opacity(0.5))
						}
						return look
					}))
				b.Children(func() { label(to.name, sizeSubhead, 16, 600, to.fg).Style(style.SingleLine(true)) })
				b.OnClick(func() {
					defer a.refreshUI()
					a.addOffer(target)
				})
			}
		})
		ui.DynamicOn(binding(a, func() string { return st.err }), func(text string) {
			if text != "" {
				label(text, sizeCaption, 15, 400, p.errorC).Style(style.MaxLines(4))
			}
		})
		ui.Row().Children(func() {
			more := ui.ButtonBase().Key("offer-more").Label(o.more).Style(style.Gap(tw(0.5)), style.Align(style.Center), style.Cursor(style.CursorPointer), style.Radius(4), style.TextColor(p.muted), style.Hover(style.TextColor(p.text)))
			more.Children(func() {
				ui.Text(o.more).Style(style.FontSize(sizeCaption), style.FixedLineHeight(14), style.SingleLine(true))
				ui.Icon(iconChevronRight).Style(style.FontSize(11))
			})
			more.OnClick(func() {
				defer a.refreshUI()
				a.editOffer(o)
			})
		})
	})
}

// unfold is a part of a row that opens under it, as the choices under "Everything else" do.
// It moves by itself: the list keeps its height, so the window has nothing to follow.
type unfold struct {
	spring  spring
	tick    *ui.Signal[uint64]
	natural *ui.Signal[float32]
	height  *float32
	on      func() bool
	outer   ui.Element
}

// unfolding follows on. It remembers in height how tall it gets, and tells moved how tall the
// row is while it opens.
func (a *app) unfolding(on func() bool, height *float32, moved func(height float32)) *unfold {
	c := ui.Current()
	u := &unfold{tick: ui.NewSignal(uint64(0)), natural: ui.NewSignal(*height), height: height, on: on}
	u.spring.x, u.spring.target = b2f(on()), b2f(on())
	last := c.Now()
	step := func() bool {
		now := c.Now()
		u.spring.step(float32(min(now.Sub(last).Seconds(), 0.05)), springRate)
		last = now
		if a.motion.instant {
			u.spring = spring{x: u.spring.target, target: u.spring.target}
		}
		bump(u.tick)
		if u.spring.target == 1 && u.outer.Valid() {
			moved(u.outer.Bounds().H)
		}
		return !u.spring.settled()
	}
	loop := ui.OnFrame(func(ui.Frame) bool { return step() })
	ui.Watch(on, func(open, _ bool) {
		u.spring.target, last = b2f(open), c.Now()
		loop.Start()
	})
	return u
}

func (u *unfold) shown() float32 { u.tick.Get(); return u.spring.x }

func (u *unfold) body(fn func()) {
	host := ui.Column().Style(style.NoShrink(true), style.Overflow(style.ClipY),
		style.Height(func() float64 { return float64(u.natural.Get() * u.shown()) }),
		style.Opacity(func() float64 { return float64(u.shown()) }))
	host.Children(func() {
		ui.Show(func() bool { return u.shown() > 0 || u.on() }, func() {
			inner := ui.Column().Style(style.NoShrink(true))
			inner.Children(fn)
			size := inner.Size()
			ui.Watch(size.Get, func(v, _ ui.Size) {
				if v.Height > 0 {
					*u.height = v.Height
					u.natural.Set(v.Height)
				}
			})
		})
	})
}

// nothingFoundView stands where the rows would.
func (a *app) nothingFoundView(p palette) {
	st := &a.ruleFind
	ui.Column().Key("rule-empty").Style(style.Height(maxRuleListHeight), style.Padding(0, tw(8)), style.Gap(tw(1)), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
		if st.waiting {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Spinner().Style(style.Width(12), style.Height(12), style.NoShrink(true))
				label("Looking through your apps and lists…", sizeCaption, 16, 400, p.muted)
			})
			return
		}
		label(st.title, sizeSubhead, 18, 600, p.text).Style(style.TextAlign(style.Center))
		if st.detail != "" {
			label(st.detail, sizeCaption, 15, 400, p.muted).Style(style.TextAlign(style.Center))
		}
	})
}

// ---- the row just added ----

// How long the row of a new rule is lit, and how strongly.
const (
	addedFor          = time.Second
	addedTint float64 = 0.38
)

// lightAdded tints the row of the rule just added and lets it fade: the row is the answer.
func (a *app) lightAdded(p palette, box ui.Element, tag string) {
	st := &a.ruleFind
	if st.added != tag {
		return
	}
	c := ui.Current()
	if st.addedAt.IsZero() {
		st.addedAt = c.Now()
	}
	left := ui.NewSignal(1.0)
	ui.OnFrame(func(ui.Frame) bool {
		t := float64(c.Now().Sub(st.addedAt)) / float64(addedFor)
		left.Set(math.Max(0, 1-t*t))
		if t < 1 {
			return true
		}
		if st.added == tag {
			st.added = ""
		}
		return false
	})
	box.Style(style.Background(func() style.Color { return p.accent.Alpha(float32(addedTint * left.Get())) }))
}

// ---- the keyboard ----

// The keyboard stays in the field. Down and Up go through the rows, Enter opens a rule or
// unfolds an offer, Left and Right pick where it goes and Enter then adds it. Enter alone
// never makes a rule.

func offerItemKey(o ruleOffer) string { return "o:" + o.id }

func (a *app) ruleSearchKey(k ui.TextKey) bool {
	if k.Mods != 0 {
		return false
	}
	st := &a.ruleFind
	items := a.ruleItems
	at := slices.IndexFunc(items, func(it ruleListItem) bool { return st.at != "" && ruleItemKey(it) == st.at })
	_, open := st.pickedOffer()
	switch k.Key {
	case ui.KeyEscape:
		if a.ruleQuery == "" {
			return false
		}
		a.ruleQuery = ""
	case ui.KeyDown, ui.KeyUp:
		d := 1
		if k.Key == ui.KeyUp {
			d = -1
		}
		to := at + d
		for to >= 0 && to < len(items) && items[to].heading != "" {
			to += d
		}
		st.where = 0
		switch {
		case to < 0:
			st.at = "" // back in the field
		case to < len(items):
			st.at = ruleItemKey(items[to])
			if list := a.rulesList.list; list != nil && list.Valid() {
				list.Reveal(to, -ruleHeadingHeight, 2*ruleHeadingHeight+tw(12))
			}
		}
	case ui.KeyLeft, ui.KeyRight:
		if at < 0 || items[at].offer == nil || !open || items[at].offer.id != st.picked {
			return false
		}
		if k.Key == ui.KeyRight {
			st.where = min(st.where+1, len(offerTargets))
		} else {
			st.where = max(st.where-1, 1)
		}
	case ui.KeyEnter:
		if at < 0 {
			return false
		}
		switch it := items[at]; {
		case it.rule != nil:
			a.editRule(it.rule)
		case st.where > 0 && open:
			a.addOffer(offerTargets[st.where-1])
		default:
			a.pickOffer(it.offer.id)
		}
	default:
		return false
	}
	a.refreshUI()
	return true
}
