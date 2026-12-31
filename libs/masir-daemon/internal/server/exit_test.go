package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/warp"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/warp/warptest"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// cloudflare is a registration service behind a warptest server. The devices it makes work.
type cloudflare struct {
	mu      sync.Mutex
	peer    *warptest.Peer
	n       int // devices made
	deleted []string
	answer  http.HandlerFunc // instead of a device
	wait    func()           // before the next device
}

func (c *cloudflare) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.Method == http.MethodDelete {
		c.deleted = append(c.deleted, strings.TrimPrefix(r.URL.Path, "/reg/"))
		return
	}
	if r.Method == http.MethodGet {
		return // somebody else's request
	}
	if c.answer != nil {
		c.answer(w, r)
		return
	}
	if wait := c.wait; wait != nil {
		c.wait = nil
		c.mu.Unlock()
		wait()
		c.mu.Lock()
	}
	var asked struct{ Key string }
	if json.NewDecoder(r.Body).Decode(&asked) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	c.peer.Know(asked.Key)
	c.n++
	fmt.Fprintf(w, `{"id":"device-%d","token":"secret-token-%d","tunnel_type":"masque","config":{
		"peers":[{"public_key":%s,"endpoint":{"v4":"192.0.2.1:0","ports":[443,8443]}}],
		"interface":{"addresses":{"v4":"172.16.0.2"}}}}`, c.n, c.n, c.peer.PublicKeyJSON())
}

func (c *cloudflare) made() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

func (c *cloudflare) refuse(h http.HandlerFunc) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.answer = h
}

// pause runs wait while the next registration is with Cloudflare.
func (c *cloudflare) pause(wait func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.wait = wait
}

type exitTest struct {
	*Server
	t      *testing.T
	peer   *warptest.Peer
	server *warptest.Server
	api    *cloudflare
}

// newExitTest is a booted daemon whose selected server is on loopback, with WARP and its
// registration service reachable only through that server. prepare runs before the boot.
func newExitTest(t *testing.T, prepare func(dir string, peer *warptest.Peer)) *exitTest {
	t.Helper()
	peer := warptest.NewPeer(t)
	e := &exitTest{t: t, peer: peer, server: warptest.NewServer(t, peer), api: &cloudflare{peer: peer}}
	e.server.Serve(e.api)
	s := newTestServer(t)
	s.exitService = exitService{
		api: warptest.API, trace: warptest.Site, registerTimeout: 3 * time.Second,
		exitTimeout: 1500 * time.Millisecond, serverTimeout: 1500 * time.Millisecond, otherAfter: 300 * time.Millisecond,
		recheckDown: 100 * time.Millisecond, recheckUp: 100 * time.Millisecond,
		retryHTTP3: time.Hour, retryHTTP3Max: time.Hour,
	}
	settings := s.state.Settings
	settings.RulesEnabled = true
	if err := store.Save(s.dir, store.State{Settings: settings}); err != nil {
		t.Fatal(err)
	}
	if prepare != nil {
		prepare(s.dir, peer)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	boot(ctx, t, s, s.dir)
	e.Server = s
	return e
}

func (e *exitTest) selectServer(outbound json.RawMessage) {
	e.t.Helper()
	e.selectActive(subs.Active{Outbound: outbound})
}

func (e *exitTest) selectActive(active subs.Active) {
	e.t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	active.SubscriptionID, active.ConfigID, active.Name = "sub", "one", "One"
	if err := e.subs.SetActive(active); err != nil {
		e.t.Fatal(err)
	}
	if err := e.reconcileLocked(context.Background()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *exitTest) setHop(hop pb.ExitHop) error {
	_, err := e.UpdateSettings(context.Background(), &pb.UpdateSettingsRequest{ExitHop: &hop})
	return err
}

func (e *exitTest) wantState(want pb.ExitHopState) *pb.ExitHopStatus {
	e.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		st := e.status().ExitHop
		if st.State == want {
			return st
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("exit hop is %v (%s), want %v", st.State, st.Error, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func wantRefusal(t *testing.T, err error, code codes.Code, words string) {
	t.Helper()
	if status.Code(err) != code || !strings.Contains(status.Convert(err).Message(), words) {
		t.Fatalf("got %v, want %v saying %q", err, code, words)
	}
}

func savedDevice(dir string, peer *warptest.Peer) {
	if err := warp.Save(dir, peer.Device); err != nil {
		panic(err)
	}
}

func TestExitHopNeedsAServerAndPower(t *testing.T) {
	e := newExitTest(t, nil)
	const on = pb.ExitHop_EXIT_HOP_WARP
	wantRefusal(t, e.setHop(on), codes.FailedPrecondition, "select a server")
	e.selectServer(e.server.Outbound)
	wantRefusal(t, e.setHop(on), codes.FailedPrecondition, "turn masir on first")
	_, err := e.RenewExitDevice(context.Background(), &pb.RenewExitDeviceRequest{})
	wantRefusal(t, err, codes.FailedPrecondition, "turn masir on first")
	wantRefusal(t, e.setHop(pb.ExitHop_EXIT_HOP_UNSPECIFIED), codes.InvalidArgument, "none or warp")
	if e.api.made() != 0 {
		t.Fatal("a device was registered without the server")
	}
	if got := e.status(); got.Settings.ExitHop != pb.ExitHop_EXIT_HOP_NONE || got.ExitHop.State != pb.ExitHopState_EXIT_HOP_STATE_OFF {
		t.Fatalf("a refused change was saved: %v", got.ExitHop)
	}

	e.selectServer(json.RawMessage(`{"protocol":"freedom"}`))
	wantRefusal(t, e.setHop(on), codes.FailedPrecondition, "no proxy server")
}

// The registration service answers only behind the server, so a device proves which way the
// request went.
func TestExitHopRegistersOnceThroughTheServer(t *testing.T) {
	e := newExitTest(t, nil)
	e.selectServer(e.server.Outbound)
	on(t, e.Server)
	if err := e.setHop(pb.ExitHop_EXIT_HOP_WARP); err != nil {
		t.Fatal(err)
	}
	if err := e.setHop(pb.ExitHop_EXIT_HOP_NONE); err != nil {
		t.Fatal(err)
	}
	if st := e.status().ExitHop; st.State != pb.ExitHopState_EXIT_HOP_STATE_OFF || !st.HasDevice {
		t.Fatalf("turned off: %v", st)
	}
	if err := e.setHop(pb.ExitHop_EXIT_HOP_WARP); err != nil {
		t.Fatal(err)
	}
	if n := e.api.made(); n != 1 {
		t.Fatalf("registered %d devices, want 1", n)
	}
	e.wantState(pb.ExitHopState_EXIT_HOP_STATE_UP)
	first, err := warp.Load(e.dir)
	if err != nil || first.ID != "device-1" {
		t.Fatalf("saved %q, %v", first.ID, err)
	}

	// Another device is another registration. It replaces the first, which is given up.
	if _, err := e.RenewExitDevice(context.Background(), &pb.RenewExitDeviceRequest{}); err != nil {
		t.Fatal(err)
	}
	second, err := warp.Load(e.dir)
	if err != nil || second.ID != "device-2" || second.PrivateKey == first.PrivateKey {
		t.Fatalf("after a new device: %q, %v", second.ID, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		e.api.mu.Lock()
		deleted := strings.Join(e.api.deleted, ",")
		e.api.mu.Unlock()
		if deleted == "device-1" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("removed %q from Cloudflare, want device-1", deleted)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// What people read, copy and send has no secrets in it.
	config, err := e.GetXrayConfig(context.Background(), &pb.GetXrayConfigRequest{})
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.ReadFile(filepath.Join(e.dir, "xray.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(config.Json, "masque") {
		t.Fatal("the config doesn't show the hop")
	}
	settings, err := os.ReadFile(filepath.Join(e.dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	for where, text := range map[string]string{"the config": config.Json, "xray.json": string(file), "the settings": string(settings), "the status": e.status().String()} {
		for _, secret := range []string{first.PrivateKey, second.PrivateKey, first.Token, second.Token} {
			if strings.Contains(text, secret) {
				t.Errorf("%s holds a secret", where)
			}
		}
	}
}

// ownAddress serves WARP's registration service at an address this machine reaches without a
// server too, so that a request that goes out directly shows. Through the server the same
// address leads to e.api.
func (e *exitTest) ownAddress() (requests func() []string) {
	e.t.Helper()
	var mu sync.Mutex
	var seen []string
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path)
		mu.Unlock()
		http.StripPrefix("/api", e.api).ServeHTTP(w, r)
	}))
	e.t.Cleanup(web.Close)
	e.exitService.api = web.URL + "/api"
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

func (e *exitTest) logged(words string) bool {
	history, _, unsubscribe := e.logs.subscribeWithHistory()
	unsubscribe()
	return slices.ContainsFunc(history, func(l *pb.LogEntry) bool { return strings.Contains(l.Message, words) })
}

const noServer = `{"protocol":"freedom"}`

// A config without a proxy server can be selected while the hop is off, and it goes out from
// the person's own address. Neither a registration nor the removal of a device may use it.
func TestExitDeviceIsNeverRenewedDirectly(t *testing.T) {
	renew := func(e *exitTest) error {
		_, err := e.RenewExitDevice(context.Background(), &pb.RenewExitDeviceRequest{})
		return err
	}
	for name, selected := range map[string]subs.Active{
		"server":  {Outbound: json.RawMessage(noServer)},
		"profile": {Profile: &subs.OutboundProfile{Outbounds: []json.RawMessage{json.RawMessage(`{"tag":"free","protocol":"freedom"}`)}, Routing: json.RawMessage(`{}`)}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newExitTest(t, savedDevice)
			direct := e.ownAddress()
			e.selectActive(selected)
			on(t, e.Server)
			wantRefusal(t, renew(e), codes.FailedPrecondition, "no proxy server")
			if seen := direct(); len(seen) != 0 {
				t.Fatalf("left from the person's own address: %v", seen)
			}
			if d, err := warp.Load(e.dir); err != nil || d.ID != e.peer.Device.ID {
				t.Fatalf("a refused renewal left %q, %v", d.ID, err)
			}
		})
	}

	t.Run("selected during a renewal", func(t *testing.T) {
		e := newExitTest(t, savedDevice)
		direct := e.ownAddress()
		e.selectServer(e.server.Outbound)
		on(t, e.Server)
		asked, release := make(chan struct{}), make(chan struct{})
		e.api.pause(func() { close(asked); <-release })
		done := make(chan error, 1)
		go func() { done <- renew(e) }()
		<-asked
		e.selectServer(json.RawMessage(noServer))
		close(release)
		if err := <-done; err != nil {
			t.Fatalf("a registration that is already with Cloudflare: %v", err)
		}
		if d, err := warp.Load(e.dir); err != nil || d.ID != "device-1" {
			t.Fatalf("saved %q, %v", d.ID, err)
		}
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			if seen := direct(); len(seen) != 0 {
				t.Fatalf("left from the person's own address: %v", seen)
			}
			if e.logged("a WARP device that isn't used any more is still registered") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("nobody tried to remove the old device")
			}
		}
	})
}

// The first registration can take as long as Cloudflare does. A person who turns the hop off
// meanwhile has chosen last.
func TestExitHopTurnedOffDuringItsRegistration(t *testing.T) {
	for name, tc := range map[string]struct {
		then []pb.ExitHop // chosen while the first registration is under way
		want pb.ExitHop
	}{
		"off":              {[]pb.ExitHop{pb.ExitHop_EXIT_HOP_NONE}, pb.ExitHop_EXIT_HOP_NONE},
		"off and on again": {[]pb.ExitHop{pb.ExitHop_EXIT_HOP_NONE, pb.ExitHop_EXIT_HOP_WARP}, pb.ExitHop_EXIT_HOP_WARP},
		"on twice":         {[]pb.ExitHop{pb.ExitHop_EXIT_HOP_WARP}, pb.ExitHop_EXIT_HOP_WARP},
	} {
		t.Run(name, func(t *testing.T) {
			e := newExitTest(t, nil)
			e.selectServer(e.server.Outbound)
			on(t, e.Server)
			asked, release := make(chan struct{}), make(chan struct{})
			e.api.pause(func() { close(asked); <-release })
			first := make(chan error, 1)
			go func() { first <- e.setHop(pb.ExitHop_EXIT_HOP_WARP) }()
			<-asked
			var last chan error
			for _, hop := range tc.then {
				last = make(chan error, 1)
				if hop == pb.ExitHop_EXIT_HOP_WARP { // waits for the registration
					go func() { last <- e.setHop(hop) }()
					continue
				}
				last <- e.setHop(hop)
			}
			close(release)
			if err := <-last; err != nil {
				t.Fatalf("the last choice: %v", err)
			}
			if err := <-first; tc.then[0] == pb.ExitHop_EXIT_HOP_NONE {
				wantRefusal(t, err, codes.Aborted, "turned off while")
			} else if err != nil {
				t.Fatal(err)
			}
			st := e.status()
			if st.Settings.ExitHop != tc.want {
				t.Fatalf("the exit hop is %v, but %v was chosen last", st.Settings.ExitHop, tc.want)
			}
			if saved, err := store.Load(e.dir); err != nil || storeToPBExitHop(saved.Settings.ExitHop) != tc.want {
				t.Fatalf("saved %q, %v", saved.Settings.ExitHop, err)
			}
			// Cloudflare made the device, so the next time needs no other one.
			if !st.ExitHop.HasDevice || e.api.made() != 1 {
				t.Fatalf("has a device: %v, made %d", st.ExitHop.HasDevice, e.api.made())
			}
		})
	}
}

// The app takes a choice back by ending its request, and then sends the next one. The first
// may still wait for its turn here and must not come after it.
func TestExitHopChoiceThatWasTakenBack(t *testing.T) {
	e := newExitTest(t, savedDevice)
	e.selectServer(e.server.Outbound)
	if err := e.setHop(pb.ExitHop_EXIT_HOP_WARP); err != nil {
		t.Fatal(err)
	}
	ctx, takeBack := context.WithCancel(context.Background())
	hop := pb.ExitHop_EXIT_HOP_NONE
	done := make(chan error, 1)
	e.mu.Lock()
	go func() {
		_, err := e.UpdateSettings(ctx, &pb.UpdateSettingsRequest{ExitHop: &hop})
		done <- err
	}()
	takeBack()
	e.mu.Unlock()
	wantRefusal(t, <-done, codes.Canceled, "")
	if got := e.status().Settings.ExitHop; got != pb.ExitHop_EXIT_HOP_WARP {
		t.Fatalf("the exit hop is %v", got)
	}
}

func TestExitHopRegistrationFails(t *testing.T) {
	e := newExitTest(t, nil)
	e.selectServer(e.server.Outbound)
	on(t, e.Server)
	e.api.refuse(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
	wantRefusal(t, e.setHop(pb.ExitHop_EXIT_HOP_WARP), codes.Unavailable, "status 403")
	st := e.status()
	if st.Settings.ExitHop != pb.ExitHop_EXIT_HOP_NONE || st.ExitHop.State != pb.ExitHopState_EXIT_HOP_STATE_OFF ||
		!strings.Contains(st.ExitHop.Error, "status 403") || st.ExitHop.HasDevice || st.LastError != "" {
		t.Fatalf("after a refusal: %v, last error %q", st.ExitHop, st.LastError)
	}

	// The state says what the wait is for.
	release := make(chan struct{})
	e.api.refuse(func(http.ResponseWriter, *http.Request) { <-release })
	done := make(chan error, 1)
	go func() { done <- e.setHop(pb.ExitHop_EXIT_HOP_WARP) }()
	e.wantState(pb.ExitHopState_EXIT_HOP_STATE_REGISTERING)
	_, err := e.RenewExitDevice(context.Background(), &pb.RenewExitDeviceRequest{})
	wantRefusal(t, err, codes.Aborted, "already")
	wantRefusal(t, <-done, codes.Unavailable, "in time")
	close(release)

	e.api.refuse(nil)
	if err := e.setHop(pb.ExitHop_EXIT_HOP_WARP); err != nil {
		t.Fatal(err)
	}
	if st := e.status().ExitHop; !st.HasDevice {
		t.Fatalf("after it worked: %v", st)
	}
	// A device that couldn't be renewed is still the device.
	e.api.refuse(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) })
	_, err = e.RenewExitDevice(context.Background(), &pb.RenewExitDeviceRequest{})
	wantRefusal(t, err, codes.Unavailable, "too many requests")
	if d, err := warp.Load(e.dir); err != nil || d.ID != "device-1" {
		t.Fatalf("a failed renewal left %q, %v", d.ID, err)
	}
}

// The daemon makes the system's own TUN refuse IPv6, and WARP's tunnel is built on the same
// stack. Inside the tunnel IPv6 has to pass: names are looked up in WARP and their IPv6
// addresses are tried first, so in the real daemon the hop's own check hung on it.
func TestExitHopCarriesIPv6WhereTheTunRefusesIt(t *testing.T) {
	t.Setenv("MASIR_TUN_BLOCK_IPV6", "1") // as the daemon sets it
	e := newExitTest(t, func(dir string, peer *warptest.Peer) {
		peer.Device.Addresses = append(peer.Device.Addresses, "fd00::2/128")
		savedDevice(dir, peer)
	})
	e.exitService.trace = "http://[2001:db8::9]/cdn-cgi/trace"
	e.selectServer(e.server.Outbound)
	if err := e.setHop(pb.ExitHop_EXIT_HOP_WARP); err != nil {
		t.Fatal(err)
	}
	on(t, e.Server)
	e.wantState(pb.ExitHopState_EXIT_HOP_STATE_UP)
}

func TestExitHopStatusTellsTheExitFromTheServer(t *testing.T) {
	e := newExitTest(t, savedDevice)
	e.selectServer(e.server.Outbound)
	// With a device, nothing has to be registered, so masir may be off.
	if err := e.setHop(pb.ExitHop_EXIT_HOP_WARP); err != nil {
		t.Fatal(err)
	}
	e.wantState(pb.ExitHopState_EXIT_HOP_STATE_IDLE)
	on(t, e.Server)
	st := e.wantState(pb.ExitHopState_EXIT_HOP_STATE_UP)
	if st.Ip != warptest.ExitIP || st.Country != "NL" || st.Error != "" || st.CheckedAtMs == 0 {
		t.Fatalf("up: %v", st)
	}

	e.server.DropWARP(true)
	st = e.wantState(pb.ExitHopState_EXIT_HOP_STATE_EXIT_DOWN)
	if !strings.Contains(st.Error, "WARP behind it doesn't") || st.Ip != "" {
		t.Fatalf("without WARP: %v", st)
	}
	if e.status().LastError != "" {
		t.Fatal("a hop that is down isn't a config that failed")
	}
	e.server.DropWARP(false)
	e.wantState(pb.ExitHopState_EXIT_HOP_STATE_UP)

	e.server.Stop()
	e.wantState(pb.ExitHopState_EXIT_HOP_STATE_SERVER_DOWN)

	if err := e.setHop(pb.ExitHop_EXIT_HOP_NONE); err != nil {
		t.Fatal(err)
	}
	e.wantState(pb.ExitHopState_EXIT_HOP_STATE_OFF)
	if e.api.made() != 0 {
		t.Fatal("registered a device although one was saved")
	}
}

// Without a usable device the hop stays on and lets nothing out, and nothing registers
// another one behind the person's back.
func TestExitHopWithoutItsDevice(t *testing.T) {
	for name, content := range map[string]string{"missing": "", "damaged": `{"privateKey":"secr`,
		"WireGuard": `{"id":"device","token":"secret","privateKey":"` + strings.Repeat("A", 43) + `=","endpoint":"192.0.2.1:2408","addresses":["172.16.0.2/32"]}`} {
		t.Run(name, func(t *testing.T) {
			e := newExitTest(t, func(dir string, peer *warptest.Peer) {
				st, err := store.Load(dir)
				if err != nil {
					t.Fatal(err)
				}
				st.Settings.ExitHop, st.Settings.Power = store.ExitHopWARP, true
				if err := store.Save(dir, st); err != nil {
					t.Fatal(err)
				}
				if content != "" {
					if err := os.WriteFile(filepath.Join(dir, warp.File), []byte(content), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			})
			e.selectServer(e.server.Outbound)
			st := e.wantState(pb.ExitHopState_EXIT_HOP_STATE_NO_DEVICE)
			if st.Error == "" || strings.Contains(st.Error, "secr") || st.HasDevice {
				t.Fatalf("status: %v", st)
			}
			if _, err := e.askTrace(context.Background(), xray.Selected{Core: e.xray}.Dial, time.Second); err == nil {
				t.Fatal("traffic left without the hop")
			}
			if e.api.made() != 0 {
				t.Fatal("a device was registered without being asked for")
			}
			if _, err := e.RenewExitDevice(context.Background(), &pb.RenewExitDeviceRequest{}); err != nil {
				t.Fatal(err)
			}
			if st := e.status().ExitHop; !st.HasDevice || st.State == pb.ExitHopState_EXIT_HOP_STATE_NO_DEVICE {
				t.Fatalf("after a new device: %v", st)
			}
		})
	}
}

func TestExitHopCountsRulesThatLeaveElsewhere(t *testing.T) {
	e := newExitTest(t, savedDevice)
	e.selectServer(e.server.Outbound)
	ctx := context.Background()
	if _, err := e.AddOutbound(ctx, &pb.AddOutboundRequest{Tag: "mine", OutboundJson: trojan("mine.example.com")}); err != nil {
		t.Fatal(err)
	}
	for tag, target := range map[string]string{"a": "outbound:mine", "b": "proxy", "c": "direct"} {
		if _, err := e.AddRouting(ctx, &pb.AddRoutingRequest{RuleTag: tag, RuleJson: `{"domain":["` + tag + `.example.com"]}`, Target: target}); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.status().ExitHop.OtherExitRules; n != 0 {
		t.Fatalf("%d rules leave elsewhere although there is no hop", n)
	}
	if err := e.setHop(pb.ExitHop_EXIT_HOP_WARP); err != nil {
		t.Fatal(err)
	}
	if n := e.status().ExitHop.OtherExitRules; n != 1 {
		t.Fatalf("%d rules leave elsewhere, want 1", n)
	}
}

// An app from before the hop changes other settings without touching it, and settings saved
// by a daemon from before it read as none.
func TestExitHopIsLeftAloneByOlderVersions(t *testing.T) {
	e := newExitTest(t, savedDevice)
	e.selectServer(e.server.Outbound)
	if err := e.setHop(pb.ExitHop_EXIT_HOP_WARP); err != nil {
		t.Fatal(err)
	}
	lan := true
	res, err := e.UpdateSettings(context.Background(), &pb.UpdateSettingsRequest{AllowLan: &lan})
	if err != nil || res.Settings.ExitHop != pb.ExitHop_EXIT_HOP_WARP {
		t.Fatalf("another setting changed the hop: %v, %v", res, err)
	}
	st, err := store.Load(e.dir)
	if err != nil || st.Settings.ExitHop != store.ExitHopWARP {
		t.Fatalf("saved %q, %v", st.Settings.ExitHop, err)
	}
	path := filepath.Join(e.dir, "settings.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var old map[string]any
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatal(err)
	}
	delete(old, "exitHop")
	raw, _ = json.Marshal(old)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := store.Load(e.dir); err != nil || st.Settings.ExitHop != store.ExitHopNone {
		t.Fatalf("settings from before the hop read as %q, %v", st.Settings.ExitHop, err)
	}
}

// wantTransport waits until the hop works over want.
func (e *exitTest) wantTransport(want pb.ExitTransport) {
	e.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		st := e.status().ExitHop
		if st.State == pb.ExitHopState_EXIT_HOP_STATE_UP && st.Transport == want {
			return
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("exit hop is %v over %v (%s), want %v", st.State, st.Transport, st.Error, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// staysOn fails if the hop changes its transport in the next checks.
func (e *exitTest) staysOn(want pb.ExitTransport, during time.Duration) {
	e.t.Helper()
	for end := time.Now().Add(during); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if st := e.status().ExitHop; st.Transport != want {
			e.t.Fatalf("the hop went to %v (%v)", st.Transport, st.State)
		}
	}
}

// watchLeaks requests the trace page the way proxied traffic goes, all the time, and fails
// the test if any answer shows the server's own address.
func (e *exitTest) watchLeaks() (answered func() int64) {
	var seen atomic.Int64
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for ctx.Err() == nil {
				t, err := e.askTrace(ctx, xray.Selected{Core: e.xray}.Dial, 200*time.Millisecond)
				if err != nil {
					time.Sleep(time.Millisecond)
					continue
				}
				seen.Add(1)
				if t.ip != warptest.ExitIP {
					e.t.Errorf("a request left from %s", t.ip)
					return
				}
			}
		})
	}
	e.t.Cleanup(func() { cancel(); wg.Wait() })
	return seen.Load
}

// Every server here starts before masir is on: see warptest.NewPeer.
func TestExitHopChoosesItsTransport(t *testing.T) {
	const http3, http2 = pb.ExitTransport_EXIT_TRANSPORT_HTTP3, pb.ExitTransport_EXIT_TRANSPORT_HTTP2
	turnOn := func(t *testing.T, e *exitTest) {
		t.Helper()
		on(t, e.Server)
		if err := e.setHop(pb.ExitHop_EXIT_HOP_WARP); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("a server with UDP", func(t *testing.T) {
		e := newExitTest(t, savedDevice)
		e.selectServer(e.server.Outbound)
		turnOn(t, e)
		e.wantTransport(http3)
		e.staysOn(http3, time.Second)
		if n := e.server.Streams(); n != 0 {
			t.Errorf("tried HTTP/2 %d times although HTTP/3 works", n)
		}
	})

	t.Run("an HTTP proxy", func(t *testing.T) {
		e := newExitTest(t, savedDevice)
		web := warptest.NewHTTPServer(t, e.peer)
		e.selectServer(web.Outbound)
		turnOn(t, e)
		e.wantTransport(http2)
		if web.Packets() != 0 {
			t.Error("tried UDP through an HTTP proxy")
		}
	})

	t.Run("a server without UDP", func(t *testing.T) {
		e := newExitTest(t, savedDevice)
		second := warptest.NewServer(t, e.peer)
		e.server.DropUDP(true)
		e.selectServer(e.server.Outbound)
		turnOn(t, e)
		e.watchLeaks()
		e.wantTransport(http2)
		if !e.logged("HTTP/3 got no answer") || e.logged("doesn't carry") {
			t.Error("the log doesn't say what was seen, or says more")
		}
		e.staysOn(http2, time.Second)

		// The other server is a new question, and the answer about this one is kept.
		e.selectServer(second.Outbound)
		e.wantTransport(http3)
		before := e.server.Packets()
		e.selectServer(e.server.Outbound)
		e.wantTransport(http2)
		if n := e.server.Packets(); n != before {
			t.Errorf("tried UDP again (%d datagrams) on a server known to drop it", n-before)
		}
	})

	t.Run("UDP that stops and comes back", func(t *testing.T) {
		e := newExitTest(t, savedDevice)
		e.exitService.retryHTTP3 = 500 * time.Millisecond
		e.selectServer(e.server.Outbound)
		turnOn(t, e)
		answered := e.watchLeaks()
		e.wantTransport(http3)
		e.server.DropUDP(true)
		e.wantTransport(http2)
		// Trying HTTP/3 in vain doesn't touch the hop that works.
		streams := e.server.Streams()
		e.staysOn(http2, 2*time.Second)
		if n := e.server.Streams(); n != streams {
			t.Errorf("the hop connected %d more times while HTTP/3 was tried", n-streams)
		}
		e.server.DropUDP(false)
		e.wantTransport(http3)
		if answered() == 0 {
			t.Error("nothing got through all this time")
		}
	})

	t.Run("a server that is down", func(t *testing.T) {
		e := newExitTest(t, savedDevice)
		e.selectServer(e.server.Outbound)
		turnOn(t, e)
		e.wantTransport(http3)
		e.server.Stop()
		e.wantState(pb.ExitHopState_EXIT_HOP_STATE_SERVER_DOWN)
		e.staysOn(http3, 3*time.Second)
	})
}

// Each time HTTP/3 turns out not to last, it waits longer for its next chance.
func TestExitRouteBacksOff(t *testing.T) {
	svc := cloudflareExit
	now := time.Unix(1_700_000_000, 0)
	r := exitRoute{udp: true, over: warp.HTTP3}
	for i, want := range []time.Duration{10 * time.Minute, 20 * time.Minute, 40 * time.Minute, 80 * time.Minute, 160 * time.Minute, 320 * time.Minute, 6 * time.Hour, 6 * time.Hour} {
		r.move(warp.HTTP2, now, svc)
		if r.wait != want || !r.retry.Equal(now.Add(want)) {
			t.Fatalf("fall %d: waits %v, want %v", i+1, r.wait, want)
		}
		now = r.retry
		r.move(warp.HTTP3, now, svc)
		now = now.Add(time.Minute)
	}
	now = now.Add(7 * time.Hour)
	if r.move(warp.HTTP2, now, svc); r.wait != svc.retryHTTP3 {
		t.Fatalf("after it lasted: waits %v", r.wait)
	}
	if r.postpone(now, svc); r.wait != 2*svc.retryHTTP3 {
		t.Fatalf("after a try in vain: waits %v", r.wait)
	}
}

// Testing the latency of a profile runs its health checks too, in an Xray of their own.
func TestExitHopLatencyTestsStayOffTheOwnNetwork(t *testing.T) {
	if os.Getenv("MASIR_XRAY_SOURCE") == "" {
		t.Skip("needs the patched Xray; run through scripts/with-xray.sh")
	}
	e := newExitTest(t, savedDevice)
	direct := e.ownAddress()
	dead := warptest.NewServer(t, e.peer)
	dead.Stop()
	node := func(tag string, s *warptest.Server) json.RawMessage {
		return json.RawMessage(strings.Replace(string(s.Outbound), "{", `{"tag":"`+tag+`",`, 1))
	}
	// The test succeeds only once a health check has found the second server.
	profile := &subs.OutboundProfile{
		Outbounds: []json.RawMessage{node("node-1", dead), node("node-2", e.server), json.RawMessage(`{"tag":"free","protocol":"freedom"}`)},
		Routing: json.RawMessage(`{"rules":[{"network":"tcp,udp","balancerTag":"pool"}],
			"balancers":[{"tag":"pool","selector":["node"],"strategy":{"type":"leastPing"},"fallbackTag":"node-1"}]}`),
		Observatory: json.RawMessage(fmt.Sprintf(`{"subjectSelector":["node","free"],"probeURL":%q,"probeInterval":"50ms","enableConcurrency":true}`, e.exitService.api+"/probe")),
	}
	routed := &subs.OutboundProfile{
		Outbounds: []json.RawMessage{node("node", e.server), json.RawMessage(`{"tag":"free","protocol":"freedom"}`)},
		Routing:   json.RawMessage(`{"rules":[{"network":"tcp,udp","outboundTag":"free"}]}`),
	}
	e.selectServer(e.server.Outbound)
	for name, tc := range map[string]struct {
		profile *subs.OutboundProfile
		url     string
	}{
		"health checks": {profile, warptest.Site},
		// By name: Masir itself sends private addresses direct.
		"direct rule": {routed, strings.Replace(e.exitService.api, "127.0.0.1", "localhost", 1) + "/test"},
	} {
		t.Run(name, func(t *testing.T) {
			measure := func(hop pb.ExitHop) (left []string) {
				t.Helper()
				if err := e.setHop(hop); err != nil {
					t.Fatal(err)
				}
				before := len(direct())
				config, err := e.subs.BuildProbeProfile(subs.Config{Profile: tc.profile})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := xray.MeasureDelay(context.Background(), config, xray.LatencyOptions{URL: tc.url, BalancedProfile: true, Full: true}); err != nil {
					t.Fatal(err)
				}
				return direct()[before:]
			}
			if left := measure(pb.ExitHop_EXIT_HOP_NONE); len(left) == 0 {
				t.Fatal("without the hop the test goes where the provider says, and nothing left directly")
			}
			if left := measure(pb.ExitHop_EXIT_HOP_WARP); len(left) != 0 {
				t.Fatalf("with the hop on, a latency test left directly: %v", left)
			}
		})
	}
}

// What is saved can fail to run, by a port that is taken or a server that Xray can't use.
// Then the config from before goes on, with its hop. That hop may need the other transport,
// but trying what is saved can drop every connection, and retryLocked says how often.
func TestExitHopWhileTheSavedConfigFails(t *testing.T) {
	for name, breaks := range map[string]func(e *exitTest) (mend func()){
		"a taken port": func(e *exitTest) func() {
			busy, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				e.t.Fatal(err)
			}
			e.t.Cleanup(func() { _ = busy.Close() })
			next := e.state.Clone()
			if err := next.AddInbound("extra", fmt.Appendf(nil, `{"listen":"127.0.0.1","port":%d,"protocol":"socks"}`, busy.Addr().(*net.TCPAddr).Port)); err != nil {
				e.t.Fatal(err)
			}
			e.state = next
			return func() { _ = busy.Close() }
		},
		"a server that crashes Xray": func(e *exitTest) func() {
			set := func(outbound json.RawMessage) {
				if err := e.subs.SetActive(subs.Active{SubscriptionID: "sub", ConfigID: "one", Name: "One", Outbound: outbound}); err != nil {
					e.t.Fatal(err)
				}
			}
			set(json.RawMessage(`{"protocol":"vless","settings":{"address":"192.0.2.9","port":443,"id":"5b2f7f0e-6a47-4b0c-9d3e-0c9a6c1d7e11","encryption":"none"},
				"streamSettings":{"network":"xhttp","xhttpSettings":{"downloadSettings":{"network":"xhttp"}}}}`))
			return func() { set(e.server.Outbound) }
		},
		// As when a provider's list changes under the selection.
		"an entry that is no server any more": func(e *exitTest) func() {
			set := func(outbound json.RawMessage) {
				if err := e.subs.SetActive(subs.Active{SubscriptionID: "sub", ConfigID: "one", Name: "One", Outbound: outbound}); err != nil {
					e.t.Fatal(err)
				}
			}
			set(json.RawMessage(noServer))
			return func() { set(e.server.Outbound) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newExitTest(t, savedDevice)
			e.selectServer(e.server.Outbound)
			on(t, e.Server)
			if err := e.setHop(pb.ExitHop_EXIT_HOP_WARP); err != nil {
				t.Fatal(err)
			}
			e.wantTransport(pb.ExitTransport_EXIT_TRANSPORT_HTTP3)
			answered := e.watchLeaks()

			e.mu.Lock()
			mend := breaks(e)
			err := e.reconcileLocked(context.Background())
			e.mu.Unlock()
			if err == nil || !e.xray.Running() {
				t.Fatalf("setup: apply = %v, running = %v", err, e.xray.Running())
			}
			before := answered()
			e.wantTransport(pb.ExitTransport_EXIT_TRANSPORT_HTTP3)
			for deadline := time.Now().Add(10 * time.Second); answered() == before; time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the config from before doesn't carry traffic")
				}
			}
			if got := len(retries(e.Server, time.Minute)); got != 2 {
				t.Fatalf("retried %d times in a minute, want 2", got)
			}

			_, gen, _, _ := e.xray.OutboundTraffic(context.Background())
			e.server.DropUDP(true)
			e.wantState(pb.ExitHopState_EXIT_HOP_STATE_EXIT_DOWN)
			time.Sleep(time.Second) // several checks
			if _, now, _, _ := e.xray.OutboundTraffic(context.Background()); now != gen {
				t.Fatal("the hop's checks restarted Xray for a config that fails")
			}
			if e.logged("Going on over HTTP/2") {
				t.Fatal("the log says the hop moved")
			}

			mend()
			e.subscriptionsChanged(context.Background())
			if st := e.status(); st.LastError != "" {
				t.Fatalf("mended: %s", st.LastError)
			}
			e.wantTransport(pb.ExitTransport_EXIT_TRANSPORT_HTTP2)
		})
	}
}

// The server has another tag behind the hop. It is the same server to a person.
func TestExitHopServerTrafficCountsAsTheProxy(t *testing.T) {
	s := newTestServer(t)
	s.updateTraffic(map[string]xray.Traffic{xray.ProxyTag: {Up: 1, Down: 10}}, 1, true, "sub", "one", nil)
	s.updateTraffic(map[string]xray.Traffic{xray.ProxyTag: {Up: 1, Down: 10}, xray.ExitProxyTag: {Up: 2, Down: 20}}, 1, true, "sub", "one", nil)
	want := xray.Traffic{Up: 3, Down: 30}
	if got := s.serverTraffic("sub", "one"); got != want {
		t.Errorf("the server counts %+v, want %+v", got, want)
	}
	if got := s.cumulativeOutbound; len(got) != 1 || got[xray.ProxyTag] != want {
		t.Errorf("outbounds = %+v, want only the proxy with %+v", got, want)
	}
}

// A latency test runs its servers as it found them. One that began before the hop came on
// would go on sending a provider's health checks from the person's own address.
func TestLatencyTestEndsWhenTheExitHopComesOn(t *testing.T) {
	e := newExitTest(t, savedDevice)
	direct := e.ownAddress()
	silent, err := net.Listen("tcp", "127.0.0.1:0") // accepts and never answers
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = silent.Close() })
	res, err := e.ImportLocalConfigs(t.Context(), &pb.ImportLocalConfigsRequest{Text: fmt.Sprintf(`{"remarks":"Slow","outbounds":[
			{"tag":"node","protocol":"trojan","settings":{"address":"127.0.0.1","port":%d,"password":"x"},"streamSettings":{"security":"tls"}},
			{"tag":"free","protocol":"freedom"}],
		"routing":{"rules":[{"network":"tcp,udp","outboundTag":"node"}]},
		"observatory":{"subjectSelector":["node","free"],"probeURL":%q,"probeInterval":"100ms","enableConcurrency":true}}`,
		silent.Addr().(*net.TCPAddr).Port, e.exitService.api+"/probe")})
	if err != nil {
		t.Fatal(err)
	}
	e.selectServer(e.server.Outbound)
	done := make(chan error, 1)
	go func() {
		done <- e.TestSubscriptionLatency(&pb.TestSubscriptionLatencyRequest{SubscriptionId: res.SubscriptionId}, &testSubscriptionLatencyStream{ctx: t.Context()})
	}()
	for deadline := time.Now().Add(10 * time.Second); len(direct()) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the test sent no health check")
		}
	}
	if err := e.setHop(pb.ExitHop_EXIT_HOP_WARP); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		wantRefusal(t, err, codes.Aborted, "exit hop was turned on")
	case <-time.After(3 * time.Second):
		t.Fatal("the test goes on with the hop on")
	}
	before := len(direct())
	time.Sleep(time.Second)
	if n := len(direct()); n != before {
		t.Fatalf("%d health checks left directly with the hop on", n-before)
	}

	// The next one follows the hop, and turning it on again when it is on ends nothing.
	again := make(chan error, 1)
	go func() {
		again <- e.TestSubscriptionLatency(&pb.TestSubscriptionLatencyRequest{SubscriptionId: res.SubscriptionId}, &testSubscriptionLatencyStream{ctx: t.Context()})
	}()
	time.Sleep(500 * time.Millisecond)
	if err := e.setHop(pb.ExitHop_EXIT_HOP_WARP); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-again:
		t.Fatalf("a test that keeps to the servers ended: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if n := len(direct()); n != before {
		t.Fatal("a new test sent a health check directly")
	}
}

// A renewal can fail after Cloudflare has made the device. Nobody would know of it any more,
// so it is given up again, and the device from before stays.
func TestDeviceOfAFailedRenewalIsGivenUp(t *testing.T) {
	e := newExitTest(t, savedDevice)
	e.selectServer(e.server.Outbound)
	on(t, e.Server)
	if err := e.setHop(pb.ExitHop_EXIT_HOP_WARP); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	next := e.state.Clone()
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = busy.Close() })
	if err := next.AddInbound("extra", fmt.Appendf(nil, `{"listen":"127.0.0.1","port":%d,"protocol":"socks"}`, busy.Addr().(*net.TCPAddr).Port)); err != nil {
		t.Fatal(err)
	}
	e.state = next // can't run
	e.mu.Unlock()
	if _, err := e.RenewExitDevice(context.Background(), &pb.RenewExitDeviceRequest{}); err == nil {
		t.Fatal("the renewal worked")
	}
	if d, err := warp.Load(e.dir); err != nil || d.ID != e.peer.Device.ID {
		t.Fatalf("saved %q, %v", d.ID, err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		e.api.mu.Lock()
		deleted := slices.Clone(e.api.deleted)
		e.api.mu.Unlock()
		if slices.Equal(deleted, []string{"device-1"}) {
			return
		}
		if time.Now().After(deadline) || len(deleted) > 0 {
			t.Fatalf("gave up %v, want the new device", deleted)
		}
	}
}

// latencyResults keeps what a latency test reports.
type latencyResults struct {
	testSubscriptionLatencyStream
	mu   sync.Mutex
	seen map[string]string // the error by config; "" when it answered
}

func (r *latencyResults) Send(m *pb.TestSubscriptionLatencyResponse) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen[m.ConfigId] = m.Result.Error
	return nil
}

// A provider can list entries that are no servers, and a person can add one. Testing it means
// leaving directly, for an address that the provider chooses.
func TestExitHopLatencyTestsOnlyServers(t *testing.T) {
	e := newExitTest(t, savedDevice)
	direct := e.ownAddress()
	site := strings.TrimSuffix(strings.TrimPrefix(e.exitService.api, "http://"), "/api")
	through := func(tag, more string) string {
		return strings.Replace(string(e.server.Outbound), "{", `{"tag":"`+tag+`",`+more, 1)
	}
	entries := `{"tag":"plain","protocol":"freedom"},
		{"tag":"redirect","protocol":"Freedom","settings":{"redirect":"` + site + `"}},
		{"tag":"drop","protocol":"blackhole"},{"tag":"names","protocol":"dns"},{"tag":"again","protocol":"loopback","settings":{"inboundTag":"x"}},
		{"remarks":"chained","routing":{},"outbounds":[{"tag":"a","protocol":"freedom","streamSettings":{"sockopt":{"dialerProxy":"b"}}},{"tag":"b","protocol":"freedom"}]},
		{"outbounds":[` + through("behind", `"streamSettings":{"sockopt":{"dialerProxy":"b"}},`) + `,{"tag":"b","protocol":"freedom"}]},` + through("server", "")
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `[{"remarks":"no server","outbounds":[{"tag":"free","protocol":"freedom"}],"routing":{"rules":[]}},%s]`, entries)
	}))
	t.Cleanup(provider.Close)
	added, err := e.AddSubscription(t.Context(), &pb.AddSubscriptionRequest{Url: provider.URL})
	if err != nil {
		t.Fatal(err)
	}
	mine, err := e.ImportLocalConfigs(t.Context(), &pb.ImportLocalConfigsRequest{Text: `{"tag":"mine","protocol":"freedom"}`})
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{} // by config
	subOf := map[string]string{}
	for _, id := range []string{added.Subscription.Id, mine.SubscriptionId} {
		sub, err := e.GetSubscription(t.Context(), &pb.GetSubscriptionRequest{Id: id})
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range sub.Configs {
			names[c.Id], subOf[c.Id] = c.Name, id
		}
	}
	if len(names) != 10 {
		t.Fatalf("only %v were kept", names)
	}
	e.selectServer(e.server.Outbound)
	if err := e.setHop(pb.ExitHop_EXIT_HOP_WARP); err != nil {
		t.Fatal(err)
	}
	isServer := func(name string) bool { return name == "server" || name == "behind" }
	// By name: Masir itself sends private addresses direct.
	probe := strings.Replace(e.exitService.api, "127.0.0.1", "localhost", 1) + "/test"
	for _, id := range []string{added.Subscription.Id, mine.SubscriptionId} {
		got := &latencyResults{testSubscriptionLatencyStream: testSubscriptionLatencyStream{ctx: t.Context()}, seen: map[string]string{}}
		if err := e.TestSubscriptionLatency(&pb.TestSubscriptionLatencyRequest{SubscriptionId: id, ProbeUrl: probe}, got); err != nil {
			t.Fatal(err)
		}
		for config, failure := range got.seen {
			name := names[config]
			if isServer(name) && failure != "" && !strings.Contains(failure, "not tested") && os.Getenv("MASIR_XRAY_SOURCE") == "" {
				continue // stock Xray can't route a profile
			}
			if isServer(name) != (failure == "") || !isServer(name) && !strings.Contains(failure, "not tested") {
				t.Errorf("%s: %q", name, failure)
			}
			if c, err := e.subs.Config(id, config); err != nil || !isServer(name) && c.Latency != nil {
				t.Errorf("%s: saved %v, %v; it was not tested", name, c.Latency, err)
			}
		}
		for config, sub := range subOf {
			if _, ok := got.seen[config]; sub == id && !ok {
				t.Errorf("nothing about %s", names[config])
			}
		}
	}
	if seen := direct(); len(seen) != 0 {
		t.Errorf("with the hop on, latency tests left directly: %v", seen)
	}

	// Nor can one be selected, whether masir is on or off.
	for _, power := range []bool{false, true} {
		if _, err := e.SetPower(t.Context(), &pb.SetPowerRequest{On: power}); err != nil {
			t.Fatal(err)
		}
		for config, name := range names {
			_, err := e.SelectConfig(t.Context(), &pb.SelectConfigRequest{SubscriptionId: subOf[config], ConfigId: config})
			if isServer(name) {
				if err != nil {
					t.Errorf("select %s: %v", name, err)
				}
				continue
			}
			wantRefusal(t, err, codes.FailedPrecondition, "no proxy server")
		}
	}
	if seen := direct(); len(seen) != 0 {
		t.Errorf("selecting left directly: %v", seen)
	}
}

// The hop can go off and on again under a latency test that began with it on. What the test
// prepared in between may leave directly.
func TestLatencyTestEndsWhenTheExitHopComesBackOn(t *testing.T) {
	e := newExitTest(t, savedDevice)
	direct := e.ownAddress()
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = silent.Close() })
	res, err := e.ImportLocalConfigs(t.Context(), &pb.ImportLocalConfigsRequest{Text: fmt.Sprintf(`{"remarks":"Slow","outbounds":[
			{"tag":"node","protocol":"trojan","settings":{"address":"127.0.0.1","port":%d,"password":"x"},"streamSettings":{"security":"tls"}},
			{"tag":"free","protocol":"freedom"}],
		"routing":{"rules":[{"network":"tcp,udp","outboundTag":"node"}]},
		"observatory":{"subjectSelector":["node","free"],"probeURL":%q,"probeInterval":"100ms","enableConcurrency":true}}`,
		silent.Addr().(*net.TCPAddr).Port, e.exitService.api+"/probe")})
	if err != nil {
		t.Fatal(err)
	}
	e.selectServer(e.server.Outbound)
	if err := e.setHop(pb.ExitHop_EXIT_HOP_WARP); err != nil {
		t.Fatal(err)
	}
	prepare := e.subs.BuildProbeProfile
	e.subs.BuildProbeProfile = func(c subs.Config) ([]byte, error) {
		if err := e.setHop(pb.ExitHop_EXIT_HOP_NONE); err != nil {
			return nil, err
		}
		return prepare(c)
	}
	done := make(chan error, 1)
	go func() {
		done <- e.TestSubscriptionLatency(&pb.TestSubscriptionLatencyRequest{SubscriptionId: res.SubscriptionId}, &testSubscriptionLatencyStream{ctx: t.Context()})
	}()
	for deadline := time.Now().Add(10 * time.Second); len(direct()) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the test sent no health check while the hop was off")
		}
	}
	if err := e.setHop(pb.ExitHop_EXIT_HOP_WARP); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		wantRefusal(t, err, codes.Aborted, "exit hop was turned on")
	case <-time.After(3 * time.Second):
		t.Fatal("the test goes on with the hop on")
	}
	before := len(direct())
	time.Sleep(500 * time.Millisecond)
	if n := len(direct()); n != before {
		t.Fatalf("%d health checks left directly with the hop on", n-before)
	}
}

// Turning the hop off can fail to be saved, and then the config with the hop may not come back:
// the selected entry can have stopped being a server meanwhile. The setting still says WARP,
// so nothing proxied may leave, and direct traffic goes on.
func TestExitHopThatCannotComeBackBlocksTraffic(t *testing.T) {
	e := newExitTest(t, savedDevice)
	direct := e.ownAddress()
	site := strings.TrimSuffix(e.exitService.api, "/api") + "/seen"
	e.selectServer(e.server.Outbound)
	on(t, e.Server)
	if err := e.setHop(pb.ExitHop_EXIT_HOP_WARP); err != nil {
		t.Fatal(err)
	}
	e.wantState(pb.ExitHopState_EXIT_HOP_STATE_UP)
	e.mu.Lock()
	if err := e.subs.SetActive(subs.Active{SubscriptionID: "sub", ConfigID: "one", Name: "One", Outbound: json.RawMessage(noServer)}); err != nil {
		t.Fatal(err)
	}
	if err := e.reconcileLocked(context.Background()); err == nil {
		t.Fatal("setup: a config without a server runs with the hop on")
	}
	e.mu.Unlock()

	settings := filepath.Join(e.dir, "settings.json")
	saved, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(settings); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(settings, "x"), 0o755); err != nil { // can't be written
		t.Fatal(err)
	}
	wantRefusal(t, e.setHop(pb.ExitHop_EXIT_HOP_NONE), codes.Internal, "save state")

	get := func(dial func(ctx context.Context, network, addr string) (net.Conn, error)) error {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, site, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := throughDialer(dial).Do(r)
		if err == nil {
			_ = res.Body.Close()
		}
		return err
	}
	if err := get(xray.Selected{Core: e.xray}.Dial); err == nil || len(direct()) != 0 {
		t.Fatalf("proxied traffic got out: %v, %v left directly", err, direct())
	}
	if !e.xray.Running() {
		t.Fatal("Xray stopped, and with it the tunnel that holds the traffic")
	}
	st := e.status()
	if st.Settings.ExitHop != pb.ExitHop_EXIT_HOP_WARP || st.LastError == "" ||
		st.ExitHop.State != pb.ExitHopState_EXIT_HOP_STATE_EXIT_DOWN || !strings.Contains(st.ExitHop.Error, "couldn't bring") {
		t.Fatalf("status: %v, last error %q", st.ExitHop, st.LastError)
	}
	// A retry that fails too changes nothing.
	e.mu.Lock()
	_ = e.reconcileLocked(context.Background())
	e.mu.Unlock()
	if err := get(xray.Selected{Core: e.xray}.Dial); err == nil || len(direct()) != 0 {
		t.Fatalf("after a retry proxied traffic got out: %v, %v left directly", err, direct())
	}

	if err := os.RemoveAll(settings); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	e.selectServer(e.server.Outbound)
	e.wantState(pb.ExitHopState_EXIT_HOP_STATE_UP)
}

// Requests for the first registration wait for each other. One that was taken back meanwhile
// must not begin another when the one before it has failed: it would hold up the next.
func TestExitRegistrationThatNobodyWaitsFor(t *testing.T) {
	e := newExitTest(t, nil)
	e.selectServer(e.server.Outbound)
	on(t, e.Server)
	var asked atomic.Int64
	began, release := make(chan struct{}, 8), make(chan struct{})
	e.api.refuse(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		began <- struct{}{}
		<-release
		w.WriteHeader(http.StatusForbidden)
	})
	first := make(chan error, 1)
	go func() { first <- e.setHop(pb.ExitHop_EXIT_HOP_WARP) }()
	<-began
	ctx, takeBack := context.WithCancel(context.Background())
	second := make(chan error, 1)
	go func() {
		hop := pb.ExitHop_EXIT_HOP_WARP
		_, err := e.UpdateSettings(ctx, &pb.UpdateSettingsRequest{ExitHop: &hop})
		second <- err
	}()
	time.Sleep(100 * time.Millisecond) // it waits for the first
	takeBack()
	close(release)
	wantRefusal(t, <-first, codes.Unavailable, "status 403")
	wantRefusal(t, <-second, codes.Canceled, "")
	if n := asked.Load(); n != 1 {
		t.Fatalf("Cloudflare was asked %d times, want 1", n)
	}
	if st := e.status().ExitHop; !strings.Contains(st.Error, "status 403") {
		t.Errorf("the reason of the first is gone: %v", st)
	}
}
