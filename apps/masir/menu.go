package main

import (
	"errors"
	"fmt"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

type menuItem struct {
	label, hint string
	run         func() error
	sub         []menuItem
}

// menu is what `masir menu` opens. Errors are shown and the menu
// comes back; Esc in a step returns here, Esc here quits.
func menu() error {
	if !ui.Interactive() { // every question would answer itself, starting with Connect
		return advised("The menu needs an interactive terminal.", "Everything in it is also a command:", "masir --help")
	}
	ui.Intro(ui.Bold(" masir "))
	last := ""
	for {
		st, err := currentStatus()
		if err != nil {
			return err
		}
		items := mainMenu(st)
		ui.Message(statusLine(st))
		choice, err := askMenu("What do you want to do?", items, last)
		if ui.IsCancel(err) || (err == nil && choice == nil) {
			ui.Outro("Bye")
			return nil
		}
		if err != nil {
			return err
		}
		last = choice.label
		item := choice
		if len(choice.sub) > 0 {
			sub, err := askMenu(choice.label, append(choice.sub, menuItem{label: "Back"}), "")
			if ui.IsCancel(err) || sub == nil || sub.run == nil {
				continue
			}
			item = sub
		}
		err = item.run()
		if cancelled(err) {
			ui.CancelSpinner() // or it would draw over the menu
		}
		if err != nil && !ui.IsCancel(err) && err != errReported {
			showError(err)
		}
	}
}

// askMenu asks for an item of the menu; tests choose one themselves.
var askMenu = chooseMenu

func chooseMenu(msg string, items []menuItem, initial string) (*menuItem, error) {
	opts := make([]ui.Option[string], len(items))
	for i, it := range items {
		opts[i] = ui.Option[string]{Label: it.label, Hint: it.hint, Value: it.label}
	}
	v, err := ui.Select(msg, opts, initial)
	if err != nil {
		return nil, err
	}
	for i := range items {
		if items[i].label == v {
			if items[i].run == nil && len(items[i].sub) == 0 {
				return nil, nil // Quit / Back
			}
			return &items[i], nil
		}
	}
	return nil, nil
}

func mainMenu(st *pb.Status) []menuItem {
	none := args{flags: map[string][]string{}}
	with := func(fn func(args) error) func() error { return func() error { return fn(none) } }

	power := menuItem{label: "Connect", hint: "turn masir on (TUN mode)", run: with(cmdConnect)}
	if st.Settings.GetPower() {
		power = menuItem{label: "Disconnect", hint: "turn masir off", run: with(cmdDisconnect)}
	}
	active := "none selected"
	if st.ActiveConfigName != "" {
		active = st.ActiveConfigName // a menu option hint: go-clack orders it
	}
	mode := "direct"
	if st.Settings.GetFallback() == pb.Fallback_FALLBACK_PROXY {
		mode = "proxy"
	}
	return []menuItem{
		power,
		{label: "Switch proxy", hint: active, run: with(cmdUse)},
		{label: "Routing mode", hint: "unmatched traffic goes " + mode, run: with(cmdMode)},
		{label: "Subscriptions", hint: "add, list, update, remove", sub: []menuItem{
			{label: "Add a subscription", run: with(cmdSubAdd)},
			{label: "List subscriptions", run: with(cmdSubList)},
			{label: "Update subscriptions", hint: "re-fetch all", run: with(cmdSubUpdate)},
			{label: "Edit a subscription", hint: "name, address, refresh interval", run: with(cmdSubEdit)},
			{label: "Test every server", run: with(cmdSubTest)},
			{label: "Use the fastest proxy", hint: "test every proxy", run: func() error {
				return cmdUse(args{flags: map[string][]string{"fastest": {"true"}}})
			}},
			{label: "Remove subscriptions", run: with(cmdSubRemove)},
		}},
		{label: "Servers", hint: "add one from a link, share, copy, change", sub: []menuItem{
			{label: "Add a server", hint: "from its share link", run: with(cmdServerAdd)},
			{label: "Share a server", run: with(cmdServerShare)},
			{label: "Copy a server", hint: "into your own, to change it", run: with(cmdServerCopy)},
			{label: "Edit a server", hint: "one of your own, in your editor", run: with(cmdServerEdit)},
			{label: "Remove servers", hint: "your own", run: with(cmdServerRemove)},
		}},
		{label: "Rules", hint: "send apps, sites and IPs somewhere specific", sub: []menuItem{
			{label: "Add a rule", run: with(cmdRulesAdd)},
			{label: "List rules", run: with(cmdRulesList)},
			{label: "Edit a rule", run: with(cmdRulesEdit)},
			{label: "Turn rules off", hint: "they stay saved", run: with(cmdRulesDisable)},
			{label: "Turn rules on", run: with(cmdRulesEnable)},
			{label: "Remove rules", run: with(cmdRulesRemove)},
			{label: "Test a destination", hint: "which rule a site or IP hits", run: func() error {
				dest, err := ui.Text("Domain or IP to test", "", func(v string) error {
					if v == "" {
						return fail("enter a domain or IP")
					}
					return nil
				})
				if err != nil {
					return err
				}
				return cmdRulesTest(args{pos: []string{dest}, flags: map[string][]string{}})
			}},
		}},
		{label: "Settings", hint: "ports, LAN, DNS", run: with(cmdSettings)},
		{label: "Updates", hint: updateHint(st), sub: []menuItem{
			{label: "Update masir", run: with(cmdUpdate)},
			{label: "Update geo data", hint: "geosite.dat and geoip.dat", run: with(cmdUpdateGeo)},
			{label: "Update status", run: with(cmdUpdateStatus)},
		}},
		{label: "Status", hint: "daemon, xray and connectivity", run: with(cmdStatus)},
		{label: "Traffic", hint: "download and upload, live", run: with(cmdTraffic)},
		{label: "Doctor", hint: "find what is wrong and how to fix it", run: with(cmdDoctor)},
		{label: "Daemon", hint: "restart it, or run it as a service", sub: daemonMenu(with)},
		{label: "Logs", hint: "recent activity and live tail", run: with(cmdLogs)},
		{label: "Quit"},
	}
}

// daemonMenu offers what makes sense for how the daemon runs now.
func daemonMenu(with func(func(args) error) func() error) []menuItem {
	items := []menuItem{
		{label: "Restart the daemon", run: with(daemonRestart)},
		{label: "Stop the daemon", hint: "the proxy and tunnel go off", run: with(daemonStop)},
	}
	switch {
	case serviceIsInstalled():
		items = append(items, menuItem{label: "Remove the service", hint: elevationAsk, run: with(daemonDisable)})
	case serviceIsSupported():
		items = append(items, menuItem{label: "Install as a service", hint: "starts at boot; no password to connect", run: with(daemonEnable)})
	}
	return items
}

// statusLine is the one-line state shown above the menu.
func statusLine(st *pb.Status) string {
	state := ui.Gray("○ off")
	switch {
	case st.TunRunning:
		state = ui.Green("● on") + ui.Dim(" · TUN + proxy "+st.ProxyAddress)
	case st.Settings.GetPower() && st.ProxyRunning:
		state = ui.Green("● on") + ui.Dim(" · proxy "+st.ProxyAddress)
	case st.ProxyRunning:
		state = ui.Gray("○ off") + ui.Dim(" · always-on proxy "+st.ProxyAddress)
	}
	if st.LastError != "" {
		state += "  " + ui.Red(actionMessage(errors.New(st.LastError), "couldn't apply connection settings. Run masir logs for details"))
	}
	if st.ActiveConfigName != "" {
		state += fmt.Sprintf("  %s %s", ui.Dim("via"), ui.Cyan(ui.Visual(st.ActiveConfigName)))
		if exitHop(st.GetSettings()) == "warp" {
			state += ui.Dim(" → ") + ui.Cyan("WARP")
			if exitDown(st.GetExitHop()) {
				state += " " + ui.Red("(down)")
			}
		}
	}
	return state
}

func updateHint(st *pb.Status) string {
	if r := st.LatestRelease; r.GetAvailable() {
		return r.LatestVersion + " is available"
	}
	return "masir and geo data"
}
