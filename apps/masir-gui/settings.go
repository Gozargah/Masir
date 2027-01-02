package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/invitation"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
)

// settings.go holds what the settings page does: the fields the daemon fills, the calls
// that save them, and the login and port actions. settings_view.go draws the page.

// defaultGateway is the tunnel's out-of-the-box address, as the daemon defines it.
const defaultGateway = "198.18.0.1/30"

// enterSettings refreshes what the settings page shows as it opens.
func (a *app) enterSettings() {
	a.restoreAsked = false
	a.refreshCLIState()     // check the command-line tool in the background
	a.refreshLoginState()   // the login item
	a.refreshServiceState() // and the service, which may be stopped
	a.syncTextSettings(a.status.GetSettings())
}

// syncTextSettings puts the daemon's values in the settings fields. It is called when the
// page opens and while it is closed, never in the middle of typing.
func (a *app) syncTextSettings(s *pb.Settings) {
	if s == nil {
		return
	}
	a.portText, a.portErr = fmt.Sprint(s.GetProxyPort()), ""
	a.dns = textSetting{text: strings.Join(s.GetDnsServers(), ", ")}
}

// markAnalyticsNotice records that the app has shown the analytics notice, as the
// command line does. The daemon sends nothing before this marker exists.
func (a *app) markAnalyticsNotice() {
	if a.noticeMarked {
		return
	}
	a.noticeMarked = true
	a.async(markNoticeShown)
}

const configCopyPattern = "masir-xray-config*.json"

// writeConfigCopy saves the config under an unpredictable name only the person can read.
// It holds server credentials, so older copies go first.
func writeConfigCopy(data []byte) (string, error) {
	removeOldConfigCopies()
	f, err := os.CreateTemp("", configCopyPattern)
	if err != nil {
		return "", err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// removeOldConfigCopies deletes earlier "Open JSON" copies, from this version or an older one.
func removeOldConfigCopies() {
	old, _ := filepath.Glob(filepath.Join(os.TempDir(), configCopyPattern))
	for _, path := range old {
		_ = os.Remove(path)
	}
}

// openXrayConfig writes the configuration the daemon is running to a temporary file and
// opens it, as `masir get-config` prints it.
func (a *app) openXrayConfig() {
	a.async(func() {
		res, err := callRPC(func(ctx context.Context) (*pb.GetXrayConfigResponse, error) {
			return a.d.GetXrayConfig(ctx, &pb.GetXrayConfigRequest{})
		})
		if err != nil {
			a.postUI(func() { a.fail("Couldn't read the config: ", err) })
			return
		}
		if res.GetJson() == "" {
			a.postUI(func() { a.notifyWarning("Xray isn't running, so there's no config yet") })
			return
		}
		var pretty bytes.Buffer
		if json.Indent(&pretty, []byte(res.GetJson()), "", "  ") != nil {
			pretty.Reset()
			pretty.WriteString(res.GetJson())
		}
		pretty.WriteByte('\n')
		path, err := writeConfigCopy(pretty.Bytes())
		if err != nil {
			a.postUI(func() { a.fail("Couldn't write the config: ", err) })
			return
		}
		if err := openFileIn(path); err != nil {
			os.Remove(path)
			a.postUI(func() { a.fail("Couldn't open the config: ", err) })
			return
		}
		removeAtQuit(path)
	})
}

// ---- saving the text settings ----

// applyTextSetting saves one settings field. When the daemon refuses it, the field goes
// back to what the daemon has and a toast says why.
func (a *app) applyTextSetting(f *textSetting, restore string, req *pb.UpdateSettingsRequest) {
	a.mutate("Couldn't save the setting: ", nil, func() { f.text = restore }, func(ctx context.Context) error {
		_, err := a.d.UpdateSettings(ctx, req)
		return err
	})
}

const invalidDNSText = "Enter valid DNS server IP addresses, separated by commas."

// saveBootstrapDNS saves the plain resolvers used for proxy server names. At least one is
// required; the daemon refuses an empty list.
func (a *app) saveBootstrapDNS(text string) {
	a.dns.edited, a.dns.err = false, ""
	list, err := parseIPList(text)
	if err != nil || len(list) == 0 {
		if err == nil {
			a.dns.err = "Bootstrap DNS needs at least one address."
		} else {
			a.dns.err = invalidDNSText
		}
		a.dns.text = strings.Join(a.status.GetSettings().GetDnsServers(), ", ")
		return
	}
	a.dns.text = strings.Join(list, ", ")
	saved := a.status.GetSettings().GetDnsServers()
	if sameList(list, saved) {
		return
	}
	a.applyTextSetting(&a.dns, strings.Join(saved, ", "), &pb.UpdateSettingsRequest{DnsServers: &pb.StringList{Values: list}})
}

// parseIPList reads a comma- or space-separated list of IP addresses.
func parseIPList(text string) ([]string, error) {
	var out []string
	for _, f := range strings.FieldsFunc(text, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n'
	}) {
		if net.ParseIP(f) == nil {
			return nil, fmt.Errorf("%s is not an IP address", f)
		}
		out = append(out, f)
	}
	return out, nil
}

// sameList reports whether two lists of addresses are the same, in any order.
func sameList(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]int, len(a))
	for _, s := range a {
		seen[s]++
	}
	for _, s := range b {
		seen[s]--
		if seen[s] < 0 {
			return false
		}
	}
	return true
}

// restoreDefaults puts back what the daemon says each setting is when it isn't
// customized. Power, the privacy choice, and the rules stay as the person left them.
func (a *app) restoreDefaults() {
	a.async(func() {
		res, err := callRPC(func(ctx context.Context) (*pb.GetSettingsResponse, error) {
			return a.d.GetSettings(ctx, &pb.GetSettingsRequest{})
		})
		if err != nil {
			a.postUI(func() { a.fail("Couldn't load the defaults: ", err) })
			return
		}
		d := res.GetDefaults()
		req := &pb.UpdateSettingsRequest{
			AlwaysOnProxy:      proto.Bool(d.GetAlwaysOnProxy()),
			AllowLan:           proto.Bool(d.GetAllowLan()),
			ProxyPort:          proto.Uint32(d.GetProxyPort()),
			DohDns:             proto.String(d.GetDohDns()),
			DnsServers:         &pb.StringList{Values: append([]string(nil), d.GetDnsServers()...)},
			TunGateway:         proto.String(d.GetTunGateway()),
			SubIntervalMinutes: proto.Uint32(d.GetSubIntervalMinutes()),
			XrayLogLevel:       proto.String(d.GetXrayLogLevel()),
		}
		a.postUI(func() {
			a.mutate("Couldn't restore the defaults: ", func() {
				a.portText, a.portEdited, a.portErr = fmt.Sprint(d.GetProxyPort()), false, ""
				a.dns.text, a.dns.err = strings.Join(d.GetDnsServers(), ", "), ""
				a.notifySuccess("Settings restored to their defaults")
			}, nil, func(ctx context.Context) error {
				_, err := a.d.UpdateSettings(ctx, req)
				return err
			})
		})
	})
}

// loginEnabled is whether the app starts at login. On first read it triggers an
// asynchronous check instead of stalling a frame on an OS call.
func (a *app) loginEnabled() bool {
	if !a.loginChecked && !a.loginChecking && !a.loginUnknown {
		a.refreshLoginState()
	}
	return a.loginOn
}

// loginStateLimit is how long the system has to say whether the app starts at login. Tests
// shorten it.
var loginStateLimit = limits.Local

// refreshLoginState asks the system for the login item in the background, so the settings
// page draws at once and catches up if it changed elsewhere.
func (a *app) refreshLoginState() {
	if a.loginChecking || a.loginAsking { // one call that never returns is enough
		return
	}
	a.loginChecking, a.loginAsking = true, true
	a.loginGen++
	gen := a.loginGen
	ask, limit := openAtLogin, loginStateLimit
	a.async(func() {
		answer := make(chan bool, 1)
		go func() { answer <- ask() }()
		take := func(on bool) {
			a.postUI(func() {
				a.loginAsking = false
				a.loginAnswered(gen, on)
			})
		}
		select {
		case on := <-answer:
			take(on)
		case <-time.After(limit):
			// Unknown is not off: nothing is turned off for it, and whoever waits for the
			// answer goes on.
			a.postUI(func() {
				if gen == a.loginGen {
					a.loginChecking, a.loginUnknown = false, true
				}
			})
			go func() { take(<-answer) }() // it still counts when it comes
		}
	})
}

// loginAnswered takes the system's answer, unless the person changed the setting meanwhile.
func (a *app) loginAnswered(gen uint64, on bool) {
	if gen != a.loginGen {
		return
	}
	a.loginChecking, a.loginUnknown = false, false
	if on {
		a.loginNeedsApproval = false
	} else {
		a.disableConnectOnLaunch()
	}
	a.loginOn, a.loginChecked = on, true
}

func (a *app) setLoginEnabled(on bool) {
	err := setOpenAtLogin(on)
	if err != nil && on {
		// A login item left behind by an earlier copy of Masir can make register fail
		// ("already registered"). Removing it and registering again is what the person
		// did by hand; do it for them, once.
		if offErr := setOpenAtLogin(false); offErr == nil {
			err = setOpenAtLogin(true)
		}
	}
	if err != nil {
		a.loginNeedsApproval = strings.Contains(err.Error(), "Login Items")
		a.fail("Couldn't change the login setting: ", err)
		return
	}
	a.loginGen++
	a.loginChecking, a.loginUnknown = false, false
	a.loginNeedsApproval = false
	a.loginOn, a.loginChecked = on, true
	if !on {
		a.disableConnectOnLaunch()
	}
}

// digitsOnly keeps the digits of s, capped at five: a port field that takes a number
// and nothing else.
func digitsOnly(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' && b.Len() < 5 {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// applyPort saves the port field, or puts the saved port back when it isn't a port.
func (a *app) applyPort() {
	a.portEdited, a.portErr = false, ""
	n, err := strconv.Atoi(a.portText)
	if err != nil || n < 1024 || n > 65535 {
		a.portErr = "The port must be a number from 1024 to 65535."
		a.portText = fmt.Sprint(a.status.GetSettings().GetProxyPort())
		return
	}
	port := uint32(n)
	if port == a.status.GetSettings().GetProxyPort() {
		return
	}
	oldPort := fmt.Sprint(a.status.GetSettings().GetProxyPort())
	a.mutate("Couldn't save the setting: ", nil, func() { a.portText = oldPort }, func(ctx context.Context) error {
		_, err := a.d.UpdateSettings(ctx, &pb.UpdateSettingsRequest{ProxyPort: &port})
		return err
	})
}

// guiSettingsFile is where GUI-only preferences are saved, beside panel-height and cli-install.
func guiSettingsFile() string {
	dir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "gui-settings.json")
}

// guiSettings holds GUI-only preferences that are not managed by the daemon.
type guiSettings struct {
	UnitPending            bool                     `json:"unit_pending,omitempty"`
	DisconnectOnQuit       *bool                    `json:"disconnect_on_quit,omitempty"`
	ConnectOnLaunch        *bool                    `json:"connect_on_launch,omitempty"`
	UpdateChannel          string                   `json:"update_channel,omitempty"`
	CollapsedSubscriptions []string                 `json:"collapsed_subscriptions,omitempty"`
	FavouriteServers       []string                 `json:"favourite_servers,omitempty"`
	FavouriteConfigs       map[string]favouriteMeta `json:"favourite_configs,omitempty"`
	FavouriteOrder         []string                 `json:"favourite_order,omitempty"`
	ServerScrollKey        string                   `json:"server_scroll_key,omitempty"`
	ServerScrollRow        int                      `json:"server_scroll_row,omitempty"`
	RuleScrollKey          string                   `json:"rule_scroll_key,omitempty"`
	RuleScrollRow          int                      `json:"rule_scroll_row,omitempty"`
	OnboardingDone         *bool                    `json:"onboarding_done,omitempty"`
	OnboardingStep         int                      `json:"onboarding_step,omitempty"`
	PendingAnalytics       *bool                    `json:"pending_analytics,omitempty"`
	StarConnectedSeconds   int64                    `json:"star_connected_seconds,omitempty"`
	StarPromptUpgrade      bool                     `json:"star_prompt_upgrade,omitempty"`
	invitation.History
}

func (a *app) currentGUISettings() guiSettings {
	val, connect, done, step := a.disconnectQuit, a.connectOnLaunch, a.onboardingDone, a.onboardingStep
	if a.onboardingDemo {
		done, step = a.onboardingSavedDone, a.onboardingSavedStep
	}
	var collapsed []string
	for id, c := range a.collapsedSubs {
		if c {
			collapsed = append(collapsed, id)
		}
	}
	sort.Strings(collapsed)
	favourites := make([]string, 0, len(a.favourites))
	var favouriteConfigs map[string]favouriteMeta
	for id, on := range a.favourites {
		if on {
			favourites = append(favourites, id)
			if m, ok := a.favouriteMeta[id]; ok {
				if favouriteConfigs == nil {
					favouriteConfigs = map[string]favouriteMeta{}
				}
				favouriteConfigs[id] = m
			}
		}
	}
	sort.Strings(favourites)
	var favouriteOrder []string
	for _, id := range a.favouriteOrder {
		if a.favourites[id] {
			favouriteOrder = append(favouriteOrder, id)
		}
	}
	channel := ""
	if a.rememberedChannel != pb.UpdateChannel_UPDATE_CHANNEL_UNSPECIFIED {
		channel = updateChannelString(a.rememberedChannel)
	}
	return guiSettings{
		UnitPending:            a.updates.state.unitPending,
		DisconnectOnQuit:       &val,
		ConnectOnLaunch:        &connect,
		UpdateChannel:          channel,
		CollapsedSubscriptions: collapsed,
		FavouriteServers:       favourites,
		FavouriteConfigs:       favouriteConfigs,
		FavouriteOrder:         favouriteOrder,
		ServerScrollKey:        a.serverScrollKey,
		ServerScrollRow:        a.serverScrollRow,
		RuleScrollKey:          a.ruleScrollKey,
		RuleScrollRow:          a.ruleScrollRow,
		OnboardingDone:         &done,
		OnboardingStep:         step,
		PendingAnalytics:       a.pendingAnalytics,
		StarConnectedSeconds:   int64(a.starConnectedTime(nowTime()) / time.Second),
		StarPromptUpgrade:      a.starPromptUpgrade,
		History:                a.starHistory,
	}
}

func (a *app) loadGUISettings() {
	if a.guiSettingsFile == "" {
		return
	}
	a.guiSettingsMu.Lock()
	defer a.guiSettingsMu.Unlock()
	b, err := os.ReadFile(a.guiSettingsFile)
	if err != nil {
		return
	}
	var s guiSettings
	if err := json.Unmarshal(b, &s); err != nil {
		// The next save would replace what is left of the favourites and the rest.
		bad := a.guiSettingsFile + ".corrupt"
		log.Printf("gui settings: %v; keeping the unreadable file as %s", err, bad)
		if err := os.Rename(a.guiSettingsFile, bad); err != nil {
			log.Printf("gui settings: %v", err)
		}
		return
	}
	a.updates.state.unitPending = s.UnitPending
	if s.DisconnectOnQuit != nil {
		a.disconnectQuit = *s.DisconnectOnQuit
	}
	if s.ConnectOnLaunch != nil {
		a.connectOnLaunch = *s.ConnectOnLaunch
	}
	if s.UpdateChannel != "" {
		ch := parseUpdateChannelString(s.UpdateChannel)
		a.rememberedChannel = ch
		a.updates.state.channel = ch
		setAppPrereleases(ch == pb.UpdateChannel_UPDATE_CHANNEL_BETA)
	}
	if s.OnboardingDone != nil {
		a.onboardingDone = *s.OnboardingDone
		// Completing or skipping onboarding doesn't turn a fresh install
		// into an upgrade when the app next starts.
		a.starPromptUpgrade = s.StarPromptUpgrade
		if !a.onboardingDone && s.OnboardingStep >= 0 && s.OnboardingStep < onboardingStepCount {
			a.onboardingStep = s.OnboardingStep
		}
	}
	a.pendingAnalytics = s.PendingAnalytics
	a.starConnected = time.Duration(min(max(0, s.StarConnectedSeconds), int64(a.starPromptDelay()/time.Second))) * time.Second
	a.starHistory = s.History
	if len(s.CollapsedSubscriptions) > 0 {
		if a.collapsedSubs == nil {
			a.collapsedSubs = make(map[string]bool)
		}
		for _, id := range s.CollapsedSubscriptions {
			a.collapsedSubs[id] = true
		}
	}
	a.favourites = map[string]bool{}
	a.favouriteMeta = map[string]favouriteMeta{}
	a.favouriteOrder = nil
	for _, id := range s.FavouriteServers {
		if _, ok := parseFavouriteID(id); ok {
			a.favourites[id] = true
			if m, ok := s.FavouriteConfigs[id]; ok {
				a.favouriteMeta[id] = m
			}
		}
	}
	for _, id := range s.FavouriteOrder {
		if a.favourites[id] && !slices.Contains(a.favouriteOrder, id) {
			a.favouriteOrder = append(a.favouriteOrder, id)
		}
	}
	a.favouritesRev++
	if a.uiFavs != nil {
		bump(a.uiFavs)
	}
	if s.ServerScrollKey != "" {
		a.serverScrollKey = s.ServerScrollKey
	}
	if s.ServerScrollRow > 0 {
		a.serverScrollRow = s.ServerScrollRow
	}
	if s.RuleScrollKey != "" {
		a.ruleScrollKey = s.RuleScrollKey
	}
	if s.RuleScrollRow > 0 {
		a.ruleScrollRow = s.RuleScrollRow
	}
}

const guiSettingsDebounce = 400 * time.Millisecond

func (a *app) saveGUISettings() {
	if a.guiSettingsFile == "" {
		return
	}
	s := a.currentGUISettings()
	n := a.guiSettingsWrites.Add(1)
	a.guiSettingsMu.Lock()
	if a.guiSettingsTimer != nil {
		a.guiSettingsTimer.Stop()
		a.guiSettingsTimer = nil
	}
	a.guiSettingsDirty = false
	a.guiSettingsSnap = s
	path := a.guiSettingsFile
	a.guiSettingsMu.Unlock()

	a.async(func() {
		a.guiSettingsMu.Lock()
		defer a.guiSettingsMu.Unlock()
		if a.guiSettingsWrites.Load() != n {
			return
		}
		if err := writeGUISettingsFile(path, s); err != nil {
			log.Printf("gui settings: %v", err)
		}
	})
}

func (a *app) saveGUISettingsDebounced() {
	if a.guiSettingsFile == "" {
		return
	}
	s := a.currentGUISettings()
	n := a.guiSettingsWrites.Add(1)
	a.guiSettingsMu.Lock()
	a.guiSettingsDirty = true
	a.guiSettingsSnap = s
	if a.guiSettingsTimer != nil {
		a.guiSettingsTimer.Stop()
	}
	a.guiSettingsTimer = time.AfterFunc(guiSettingsDebounce, func() {
		a.writePendingGUISettings(n)
	})
	a.guiSettingsMu.Unlock()
}

func (a *app) writePendingGUISettings(gen uint64) {
	a.guiSettingsMu.Lock()
	if !a.guiSettingsDirty || a.guiSettingsWrites.Load() != gen || a.guiSettingsFile == "" {
		a.guiSettingsMu.Unlock()
		return
	}
	path := a.guiSettingsFile
	s := a.guiSettingsSnap
	a.guiSettingsDirty = false
	defer a.guiSettingsMu.Unlock()

	if err := writeGUISettingsFile(path, s); err != nil {
		log.Printf("gui settings: %v", err)
	}
}

func (a *app) flushGUISettings() {
	if a.guiSettingsFile == "" {
		return
	}
	a.guiSettingsWrites.Add(1)
	s := a.currentGUISettings()
	a.guiSettingsMu.Lock()
	if a.guiSettingsTimer != nil {
		a.guiSettingsTimer.Stop()
		a.guiSettingsTimer = nil
	}
	a.guiSettingsDirty = false
	a.guiSettingsSnap = s
	path := a.guiSettingsFile
	defer a.guiSettingsMu.Unlock()

	if err := writeGUISettingsFile(path, s); err != nil {
		log.Printf("gui settings: %v", err)
	}
}

// writeGUISettingsFile replaces the file in one step, so a crash or a full disk in the
// middle of a save leaves the settings that were there.
func writeGUISettingsFile(path string, s guiSettings) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*") // mode 0600
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), path) // replaces the file on Windows too
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

func (a *app) disconnectOnQuitEnabled() bool {
	return a.disconnectQuit
}

func (a *app) setDisconnectOnQuit(on bool) {
	if a.disconnectQuit == on {
		return
	}
	a.disconnectQuit = on
	a.saveGUISettings()
}

func (a *app) connectOnLaunchEnabled() bool { return a.connectOnLaunch }

// connectOnLaunchAvailable reports whether Connect on Launch can be offered: Open at
// Login must be on and the background service installed, enabled and running.
func (a *app) connectOnLaunchAvailable() bool {
	return a.loginOn && a.serviceReady()
}

// serviceReady is the part of it that is about the background service.
func (a *app) serviceReady() bool {
	st := a.status
	return st != nil && st.GetServiceInstalled() && st.GetServiceEnabled() && st.GetServiceRunning()
}

// setConnectOnLaunch saves the preference for future launches. Toggling it in a running
// session never connects immediately, and a manual choice ends the launch decision.
func (a *app) setConnectOnLaunch(on bool) {
	a.launchConnectDone = true
	a.launchConnectWaiting = false
	if a.connectOnLaunch == on {
		return
	}
	a.connectOnLaunch = on
	a.saveGUISettings()
}

// disableConnectOnLaunch turns the saved setting off when a condition it depends on goes
// away. It never turns it on: enabling it is always the person's choice.
func (a *app) disableConnectOnLaunch() {
	if !a.connectOnLaunch {
		return
	}
	a.connectOnLaunch = false
	a.launchConnectWaiting = false
	a.launchConnectDone = true
	a.saveGUISettings()
}

func (a *app) rememberUpdateChannel(ch pb.UpdateChannel) {
	if ch == pb.UpdateChannel_UPDATE_CHANNEL_UNSPECIFIED {
		return
	}
	ch = normalizeUpdateChannel(ch)
	if a.rememberedChannel == ch {
		return
	}
	a.rememberedChannel = ch
	a.saveGUISettings()
}

// serverJSON is a server's complete document as it was imported.
//
// The importer accepts 10 MiB. Persistence can expand HTML characters sixfold;
// 64 MiB covers the compact escaped source plus RPC overhead without re-encoding.
func (a *app) serverJSON(key serverKey) (string, error) {
	res, err := callRPC(func(ctx context.Context) (*pb.GetSubscriptionConfigJSONResponse, error) {
		return a.d.GetSubscriptionConfigJSON(ctx, &pb.GetSubscriptionConfigJSONRequest{SubscriptionId: key.sub, ConfigId: key.cfg}, grpc.MaxCallRecvMsgSize(64<<20))
	})
	return res.GetJson(), err
}

// fetchServerConfig opens a snapshot of a provider's server to look at. It is read-only,
// so an editor says at once that changes to it go nowhere.
func (a *app) fetchServerConfig(key serverKey) {
	a.async(func() {
		raw, err := a.serverJSON(key)
		if err != nil {
			a.postUI(func() { a.fail("Couldn't read the config: ", err) })
			return
		}
		if raw == "" {
			a.postUI(func() {
				a.notifyWarning("Update the daemon and refresh this subscription to view its complete JSON config")
			})
			return
		}
		doc, err := prettyServerJSON(raw)
		if err != nil {
			a.postUI(func() { a.fail("Couldn't read the config: ", err) })
			return
		}
		path, err := writeServerDocument(doc)
		if err != nil {
			a.postUI(func() { a.fail("Couldn't write the config: ", err) })
			return
		}
		_ = os.Chmod(path, 0o400)
		if err := openFileIn(path); err != nil {
			os.Remove(path)
			a.postUI(func() { a.fail("Couldn't open the config: ", err) })
			return
		}
		removeAtQuit(path)
	})
}

const noticesURL = repoURL + "/blob/master/apps/masir/THIRD_PARTY_NOTICES.txt"

// openLicenses shows the notices that ship beside the bundled command. A development run
// has none, and a system without a text viewer can't open them; both get the web page.
func (a *app) openLicenses() {
	a.async(func() {
		for _, bin := range bundledBinaryPaths() {
			if path := filepath.Join(filepath.Dir(bin), "THIRD_PARTY_NOTICES.txt"); fileExists(path) && openFileIn(path) == nil {
				return
			}
		}
		if err := openURL(noticesURL); err != nil {
			a.postUI(func() { a.fail("Couldn't open the licenses: ", err) })
		}
	})
}
