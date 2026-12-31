package main

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/Gozargah/Masir/libs/masir-core/failure"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// exitHopState is what the app itself knows about the exit hop; the rest is in the status.
type exitHopState struct {
	err      string // why the last change was refused, shown under the setting
	refused  uint64 // counts refusals, so the drop-down goes back even when nothing drew between
	renewing bool
	takeBack func() // ends the change that is on its way
}

// exitHopOffered reports a daemon that has the setting. An older one says nothing about it.
func (a *app) exitHopOffered() bool {
	return a.status.GetSettings().GetExitHop() != pb.ExitHop_EXIT_HOP_UNSPECIFIED
}

// exitHopOn is whether the daemon sends proxied traffic through WARP. It is the daemon's
// word and not the pending choice: the panel must not show a path before it exists.
func (a *app) exitHopOn() bool {
	return a.status.GetSettings().GetExitHop() == pb.ExitHop_EXIT_HOP_WARP
}

// exitHop is the setting as shown: "warp" or "none".
func (a *app) exitHop() string {
	hop := a.status.GetSettings().GetExitHop()
	if v, ok := a.pend.exitHop.get(); ok {
		hop = v
	}
	if hop == pb.ExitHop_EXIT_HOP_WARP {
		return "warp"
	}
	return "none"
}

func exitHopChoices() []choice { return []choice{{"none", "None"}, {"warp", "WARP"}} }

// exitHopHealth is the hop's state for the server on screen. What the daemon found out about
// the last server says nothing about one it is still switching to.
func (a *app) exitHopHealth() pb.ExitHopState {
	state := a.status.GetExitHop().GetState()
	switch {
	case !a.exitHopOn():
		return pb.ExitHopState_EXIT_HOP_STATE_OFF
	case !a.reachable:
		return pb.ExitHopState_EXIT_HOP_STATE_IDLE
	case state == pb.ExitHopState_EXIT_HOP_STATE_NO_DEVICE, state == pb.ExitHopState_EXIT_HOP_STATE_REGISTERING:
		return state
	}
	if k, ok := a.pend.active.get(); ok && a.status.GetXrayRunning() &&
		k != (serverKey{a.status.GetActiveSubscriptionId(), a.status.GetActiveConfigId()}) {
		return pb.ExitHopState_EXIT_HOP_STATE_CHECKING
	}
	return state
}

// exitHopIssue is why nothing gets out through the hop, in the few words the header has
// room for; "" while it works or hasn't been checked.
func (a *app) exitHopIssue() string {
	switch a.exitHopHealth() {
	case pb.ExitHopState_EXIT_HOP_STATE_EXIT_DOWN:
		return "WARP doesn't answer"
	case pb.ExitHopState_EXIT_HOP_STATE_SERVER_DOWN:
		return "The server doesn't answer"
	case pb.ExitHopState_EXIT_HOP_STATE_NO_DEVICE:
		return "No WARP device"
	}
	return ""
}

// exitHopPlace is what sites see: the country first, since an IPv6 address may not fit.
func exitHopPlace(exit *pb.ExitHopStatus) string {
	if name := countryName(exit.GetCountry()); name != "" {
		return name + " • " + exit.GetIp()
	}
	return exit.GetIp()
}

// ---- changes ----

// setExitHop turns the hop on or off. The first time on, the daemon registers a device
// through the server before it answers. A refusal belongs under the setting, not in a toast.
func (a *app) setExitHop(value string) {
	hop := pb.ExitHop_EXIT_HOP_NONE
	if value == "warp" {
		hop = pb.ExitHop_EXIT_HOP_WARP
	}
	a.exit.err = ""
	a.pend.exitHop.set(hop)
	if a.pend.exitHop.sending {
		a.exit.takeBack()
		return
	}
	a.pend.exitHop.sending = true
	a.sendExitHop()
}

// sendExitHop sends the choice on screen. Like choose, it sends one at a time, so the daemon
// hears the last one last. But a choice can wait half a minute for Cloudflare, so a newer
// one ends it instead of waiting for it.
func (a *app) sendExitHop() {
	o := &a.pend.exitHop
	hop, token := o.v, o.gen
	ctx, cancel := rpc()
	a.exit.takeBack = cancel
	a.async(func() {
		defer cancel()
		_, err := a.d.UpdateSettings(ctx, &pb.UpdateSettingsRequest{ExitHop: &hop})
		a.postUI(func() {
			if o.gen != token && (err != nil || o.v != hop) {
				a.sendExitHop()
				return
			}
			o.sending = false
			if err != nil {
				o.revert()
				a.exit.err = reportError("Couldn't change the exit hop", err, "try again in a moment")
				a.exit.refused++
				return
			}
			o.done()
		})
	})
}

// renewExitDevice replaces the WARP device, for one Cloudflare dropped or that is damaged.
func (a *app) renewExitDevice() {
	if a.exit.renewing {
		return
	}
	a.exit.renewing, a.exit.err = true, ""
	through := a.connectionIdentity()
	a.async(func() {
		ctx, cancel := rpc()
		defer cancel()
		_, err := a.d.RenewExitDevice(ctx, &pb.RenewExitDeviceRequest{})
		a.postUI(func() {
			a.exit.renewing = false
			if err == nil {
				return
			}
			detail := reportError("Couldn't get a new WARP device", err, "try again in a moment")
			if through.sameServer(a.connectionIdentity()) {
				a.exit.err = detail // else it is about a server, or a connection, of before
			}
		})
	})
}

// ---- settings ----

func (a *app) exitHopSection(p palette) {
	ui.Show(binding(a, a.exitHopOffered), func() {
		titled(p, "PROXY PATH", nil, func() {
			cardBox(p, func() {
				a.selectRow(p, "exit-hop", "Exit Hop",
					"Send proxied traffic on from your server to Cloudflare WARP, so sites see Cloudflare's address and not your server's.",
					a.exitHop(), exitHopChoices(), false, a.setExitHop)
				a.exitHopDetails(p)
			})
		})
	})
}

// exitHopNote is the line under the setting: how the hop is doing, or why it isn't on.
type exitHopNote struct {
	text          string
	busy, problem bool
	good          bool
}

func (a *app) exitHopNote() exitHopNote {
	exit := a.status.GetExitHop()
	health := a.exitHopHealth()
	pending, waiting := a.pend.exitHop.get()
	registers := waiting && a.pend.exitHop.inFlight() && pending == pb.ExitHop_EXIT_HOP_WARP && !exit.GetHasDevice()
	switch {
	case !a.reachable:
		return exitHopNote{}
	case registers, a.exit.renewing, exit.GetState() == pb.ExitHopState_EXIT_HOP_STATE_REGISTERING:
		return exitHopNote{text: "Registering a WARP device through your server…", busy: true}
	case a.exit.err != "":
		return exitHopNote{text: a.exit.err, problem: true}
	case waiting && (pending == pb.ExitHop_EXIT_HOP_WARP) != a.exitHopOn():
		return exitHopNote{} // the daemon is about to say
	case !a.exitHopOn() && exit.GetError() != "":
		return exitHopNote{text: "The last try failed. " + failure.ExitHop(exit.GetError()), problem: true}
	case !a.exitHopOn():
		return exitHopNote{}
	}
	switch health {
	case pb.ExitHopState_EXIT_HOP_STATE_UP:
		return exitHopNote{text: "On. Sites see " + exitHopPlace(exit), good: true}
	case pb.ExitHopState_EXIT_HOP_STATE_CHECKING:
		return exitHopNote{text: "Checking WARP through your server…", busy: true}
	case pb.ExitHopState_EXIT_HOP_STATE_IDLE:
		if a.wantsOn() {
			return exitHopNote{text: "On. Waiting for the connection."}
		}
		return exitHopNote{text: "On. Takes effect when you connect."}
	}
	if a.exitHopIssue() != "" {
		return exitHopNote{text: failure.ExitHop(exit.GetError()) + " Proxied traffic is blocked.", problem: true}
	}
	return exitHopNote{}
}

// exitHopSlower says that WARP may be slow here, and not why: the daemon only knows that the
// better way got no answer when it was tried.
const exitHopSlower = "WARP is reached the backup way, which can be slower."

func otherExitRules(n uint32) string {
	if n == 1 {
		return "1 rule names another server. Its traffic leaves from there, not through WARP."
	}
	return fmt.Sprintf("%d rules name another server. Their traffic leaves from there, not through WARP.", n)
}

func (a *app) exitHopDetails(p palette) {
	type details struct {
		note     exitHopNote
		on, busy bool
		slower   bool
		others   uint32
	}
	c := ui.Current()
	ui.DynamicOn(binding(a, func() details {
		d := details{note: a.exitHopNote(), on: a.exitHopOn() && a.reachable}
		d.busy = a.exit.renewing || a.pend.exitHop.inFlight() || a.status.GetExitHop().GetState() == pb.ExitHopState_EXIT_HOP_STATE_REGISTERING
		if d.on {
			d.others = a.status.GetExitHop().GetOtherExitRules()
			d.slower = d.note.good && a.status.GetExitHop().GetTransport() == pb.ExitTransport_EXIT_TRANSPORT_HTTP2
		}
		return d
	}), func(d details) {
		if d.note.text == "" && !d.on {
			return
		}
		ui.Column().Key("exit-hop-details").Style(style.Padding(0, tw(3), tw(2.5)), style.Gap(tw(1.5)), style.NoShrink(true)).Children(func() {
			if d.note.text != "" {
				color := p.muted
				if d.note.problem {
					color = p.errorC
					c.Announce(d.note.text)
				} else if d.note.good {
					color = p.healthy
				}
				ui.Row().Style(style.Gap(tw(1.5)), style.Align(style.Center)).Children(func() {
					if d.note.busy {
						ui.Spinner().Style(style.Width(11), style.Height(11), style.NoShrink(true))
					}
					label(d.note.text, sizeCaption, 14.85, 400, color).Style(style.Grow(1), style.Basis(0), style.MinWidth(0))
				})
			}
			if d.slower {
				label(exitHopSlower, sizeCaption, 14.85, 400, p.muted)
			}
			if d.others > 0 {
				label(otherExitRules(d.others), sizeCaption, 14.85, 400, p.degraded)
			}
			if d.on {
				ui.Row().Style(style.Margin(tw(0.5), 0, 0)).Children(func() {
					thinButton("exit-device", "Get New WARP Device", false, d.busy, a.exit.renewing, p).OnClick(func() {
						defer a.refreshUI()
						a.renewExitDevice()
					})
				})
			}
		})
	})
}

// ---- main page ----

// exitPathRow shows the way proxied traffic goes while the hop is on. It says where it comes
// out only once a request has been there.
func (a *app) exitPathRow(p palette) {
	type path struct {
		on, down, direct bool
		flag, server     string
		state            pb.ExitHopState
		country, detail  string
	}
	ui.DynamicOn(func() path {
		a.uiSubs.Get()
		a.uiRevision.Get()
		a.uiStatus.Get()
		srv, ok := a.active()
		if !ok || !a.exitHopOn() {
			return path{}
		}
		exit := a.status.GetExitHop()
		v := path{on: true, state: a.exitHopHealth(), down: a.exitHopIssue() != "", direct: a.fallback() == pb.Fallback_FALLBACK_DIRECT}
		v.flag, v.server, _ = serverDisplay(srv)
		switch {
		case v.down:
			v.detail = failure.ExitHop(exit.GetError())
		case v.state == pb.ExitHopState_EXIT_HOP_STATE_UP:
			v.country, v.detail = exit.GetCountry(), "Sites see "+exitHopPlace(exit)
			if v.direct {
				v.detail = "Proxied sites see " + exitHopPlace(exit)
			}
		case v.state == pb.ExitHopState_EXIT_HOP_STATE_CHECKING:
			v.detail = "Checking WARP…"
		case v.state == pb.ExitHopState_EXIT_HOP_STATE_REGISTERING:
			v.detail = "Registering a WARP device…"
		default:
			v.detail = "Path for proxied traffic"
		}
		return v
	}, func(v path) {
		if !v.on {
			return
		}
		ui.Column().Key("exit-path").Style(style.NoShrink(true)).Children(func() {
			ui.Box().Style(style.Height(0.7), style.Background(p.borderSubtle), style.NoShrink(true))
			ui.Column().Style(style.Padding(tw(2), tw(3)), style.Gap(tw(0.5)), style.NoShrink(true)).Children(func() {
				ui.Row().Style(style.Gap(tw(1)), style.Align(style.Center), style.MinHeight(20)).Children(func() {
					ltrLabel(v.server, sizeSubhead, 16, 500, p.text).Style(style.AlignSelf(style.Center), style.Shrink(1), style.MinWidth(0))
					way := "→ WARP → internet"
					if v.down {
						way = "→ WARP" // and no further
					}
					label(way, sizeSubhead, 16, 500, p.text).Style(style.SingleLine(true), style.NoShrink(true))
					ui.Box().Style(style.Grow(1))
					if v.down {
						badge("Blocked", nil, p.errorC, p.errorSurface, 0, 0)
					} else if len(v.country) == 2 {
						flagElementSize(flagFor(strings.ToLower(v.country)), 13*4.0/3, 13).Style(style.NoShrink(true))
					}
				})
				if v.down {
					label(v.detail, sizeCaption, 14, 400, p.errorC).Style(style.MaxLines(4))
				} else {
					label(v.detail, sizeCaption, 14, 400, p.muted).Style(style.SingleLine(true))
				}
			})
		})
	})
}

// restoreExitHop puts the hop back to the daemon's default, in turn with the person's own
// choices. since is what a.pend.exitHop.gen was when they asked for the defaults: a choice
// made after that stays.
func (a *app) restoreExitHop(defaults *pb.Settings, since uint64) {
	value := "none"
	switch defaults.GetExitHop() {
	case pb.ExitHop_EXIT_HOP_UNSPECIFIED:
		return // an older daemon
	case pb.ExitHop_EXIT_HOP_WARP:
		value = "warp"
	}
	if a.pend.exitHop.gen != since {
		return
	}
	a.exit.err = "" // about a choice that is gone
	if a.exitHop() != value {
		a.setExitHop(value)
	}
}
