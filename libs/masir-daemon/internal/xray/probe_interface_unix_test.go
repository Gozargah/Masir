//go:build darwin || (linux && !android)

package xray

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/xtls/xray-core/proxy/tun"
)

func TestPreparedProbeBindingAvailable(t *testing.T) {
	if os.Getenv("MASIR_XRAY_SOURCE") == "" {
		t.Skip("stock dependency build")
	}
	if _, ok := any(new(tun.InterfaceUpdater)).(probeSocketBinder); !ok {
		t.Fatal("prepared dependency is missing the socket binding API")
	}
}

func TestProbeRetriesWhenTunDisappears(t *testing.T) {
	if _, ok := any(new(tun.InterfaceUpdater)).(probeSocketBinder); !ok {
		t.Skip("stock dependency build")
	}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer target.Close()
	snapshots := 0
	_, err := MeasureDelay(context.Background(), []byte(`{"outbounds":[{"protocol":"freedom"}]}`), LatencyOptions{
		URL: target.URL, Attempts: 1, CurrentTunName: func() string {
			snapshots++
			if snapshots == 1 {
				return "masir-test-interface-that-does-not-exist"
			}
			return ""
		},
	})
	if err != nil || snapshots != 2 {
		t.Fatalf("expected successful retry without TUN, snapshots=%d err=%v", snapshots, err)
	}
}

func TestProbeBindingIgnoresEmptyTunName(t *testing.T) {
	if err := configureProbeInterface(""); err != nil {
		t.Fatalf("empty tun name must leave probes unbound: %v", err)
	}
}

func TestProbeBindingReportsMissingTun(t *testing.T) {
	if _, ok := any(new(tun.InterfaceUpdater)).(probeSocketBinder); !ok {
		t.Skip("stock dependency build")
	}
	if err := configureProbeInterface("masir-test-interface-that-does-not-exist"); !errors.Is(err, errProbeTunMissing) {
		t.Fatalf("missing TUN: got %v, want errProbeTunMissing", err)
	}
}

func TestDirectControlSkipsMissingOrEmptyTun(t *testing.T) {
	if control := DirectControl(""); control != nil {
		t.Fatal("empty tun name must not install a control")
	}
	if control := DirectControl("masir-test-interface-that-does-not-exist"); control != nil {
		t.Fatal("missing TUN must not install a control")
	}
}

func TestMasirTunName(t *testing.T) {
	for name, want := range map[string]bool{
		"utun0":   true,
		"utun852": true,
		"tun0":    false,
		"utun":    false,
		"utunx":   false,
		"en0":     false,
		"":        false,
	} {
		if got := isMasirTunName(name); got != want {
			t.Errorf("isMasirTunName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestProbeRetriesWhenTunRecreatedWithSameName(t *testing.T) {
	if _, ok := any(new(tun.InterfaceUpdater)).(probeSocketBinder); !ok {
		t.Skip("stock dependency build")
	}
	snapshots := 0
	_, err := MeasureDelay(context.Background(), []byte(`{"outbounds":[{"protocol":"freedom"}]}`), LatencyOptions{
		URL: "http://127.0.0.1:1", Attempts: 1, CurrentTunName: func() string {
			snapshots++
			return "masir-test-interface-that-does-not-exist"
		},
	})
	if !errors.Is(err, errProbeTunMissing) || snapshots != 2 {
		t.Fatalf("expected same-name retry to stop after two snapshots, snapshots=%d err=%v", snapshots, err)
	}
}
