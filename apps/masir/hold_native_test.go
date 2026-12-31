package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/client"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
	"github.com/Gozargah/Masir/libs/masir-core/service"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// A new version that never gets as far as serving. Everything but `daemon run` still works,
// because the hold is the new version's too.
const nativeHangingVersion = `package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

func main() {
	if len(os.Args) > 2 && os.Args[2] == "run" {
		time.Sleep(10 * time.Minute)
	}
	self, _ := os.Executable()
	cmd := exec.Command(filepath.Join(filepath.Dir(self), "works.exe"), os.Args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if cmd.Run() != nil {
		os.Exit(1)
	}
}
`

// TestUpdateHoldsTrafficNative restarts a real service with a real tunnel as an update does,
// and watches which address a new connection would leave from: the network's own means that
// it would go around the tunnel. scripts/lima/guest-test.sh counts packets on Linux.
//
// masir is in direct mode, so the runner stays reachable through the tunnel. Like the
// lifecycle test it only runs on disposable CI runners.
func TestUpdateHoldsTrafficNative(t *testing.T) {
	if os.Getenv("MASIR_OFFLINE_NATIVE") != "1" || os.Getenv("GITHUB_ACTIONS") != "true" {
		t.Skip("disposable native CI only")
	}
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("covered by the Lima fixture")
	}
	if service.Installed() {
		t.Fatal("refusing to replace a pre-existing service")
	}
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	config := paths.ConfigDirOf(u.HomeDir)
	if _, err := os.Stat(config); !os.IsNotExist(err) {
		t.Fatal("refusing to modify an existing user profile")
	}
	command := func(args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		return exec.CommandContext(ctx, args[0], args[1:]...).CombinedOutput()
	}
	run := func(args ...string) {
		t.Helper()
		if out, err := command(args...); err != nil {
			t.Fatalf("%q: %v\n%s", args, err, out)
		}
	}
	root := func(args ...string) []string {
		if runtime.GOOS == "darwin" {
			return append([]string{"sudo", "-n"}, args...)
		}
		return args
	}

	dir := t.TempDir()
	masir := filepath.Join(dir, "masir")
	hanging := filepath.Join(dir, "hanging")
	if runtime.GOOS == "windows" {
		masir, hanging = masir+".exe", hanging+".exe"
	}
	run("go", "build", "-o", masir, ".")
	source := filepath.Join(dir, "hanging.go")
	if err := os.WriteFile(source, []byte(nativeHangingVersion), 0o600); err != nil {
		t.Fatal(err)
	}
	run("go", "build", "-o", hanging, source)
	for _, name := range []string{"geoip.dat", "geosite.dat"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "build", "geo", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	subscription := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, "vless://b831381d-6324-4d53-ad4f-8cda48b30811@www.example.com:443?encryption=none&security=tls&sni=www.example.com&type=tcp#native")
	}))
	defer subscription.Close()

	t.Cleanup(func() {
		out, _ := os.ReadFile(daemonLogPath())
		if runtime.GOOS == "darwin" {
			out, _ = command("sudo", "-n", "cat", daemonLogPath())
		}
		t.Logf("service log:\n%s", out)
		// The version that hangs leaves nothing to stop, so this may complain.
		if out, err := command(root(masir, "daemon", "disable")...); err != nil {
			t.Logf("service cleanup: %v %s", err, out)
		}
	})
	if err := os.MkdirAll(config, 0o700); err != nil {
		t.Fatal(err)
	}
	network := leavesFrom()
	if network == "" {
		t.Fatal("the runner has no network")
	}
	run(root(masir, "daemon", "enable", "--user", u.Uid)...)
	run(masir, "sub", "add", subscription.URL, "--name", "native")
	run(masir, "use", "native")
	run(masir, "mode", "direct")
	// The server is made up, so the connection can't work, and connect would exit with 30.
	run(masir, "connect", "--no-check")

	conn, daemon, err := client.Dial()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	status := func() *pb.Status {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		r, err := daemon.GetStatus(ctx, &pb.GetStatusRequest{})
		if err != nil {
			return nil
		}
		return r.GetStatus()
	}
	tunnelAfter := func(before int64) {
		t.Helper()
		for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if st := status(); st.GetTunRunning() && st.GetStartedAtMs() != before {
				return
			}
		}
		t.Fatalf("the tunnel didn't come up: %v", status())
	}
	tunnelAfter(0)
	if from := leavesFrom(); from == network {
		t.Fatalf("connections leave from %s although the tunnel runs", from)
	}

	if runtime.GOOS == "windows" && asksLocalResolver(network) {
		t.Error("lookups can reach the local resolver although the tunnel runs, so the counts below say nothing")
	}

	// watch reports how often a connection would have gone around the tunnel meanwhile.
	// On Windows it also counts lookups that could reach the local network's resolver. The
	// other systems' own resolver settings stay as they are meanwhile.
	watch := func(during func()) (around, lookups, looks int) {
		var stop atomic.Bool
		var wg sync.WaitGroup
		wg.Go(func() {
			for !stop.Load() {
				looks++
				if leavesFrom() == network {
					around++
				}
				time.Sleep(time.Millisecond)
			}
		})
		if runtime.GOOS == "windows" {
			wg.Go(func() {
				for !stop.Load() {
					if asksLocalResolver(network) {
						lookups++
					}
					time.Sleep(time.Millisecond)
				}
			})
		}
		during()
		time.Sleep(time.Second)
		stop.Store(true)
		wg.Wait()
		return around, lookups, looks
	}
	newVersion := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := daemon.Restart(ctx, &pb.RestartRequest{}); err != nil {
			t.Fatal(err)
		}
	}

	before := status().GetStartedAtMs()
	around, lookups, looks := watch(func() {
		if runtime.GOOS == "darwin" {
			run("sudo", "-n", "launchctl", "kickstart", "-k", "system/"+service.Label)
		} else {
			run("powershell", "-Command", "Restart-Service", service.WindowsName)
		}
		tunnelAfter(before)
	})
	t.Logf("plain restart: %d of %d looks around the tunnel, %d lookups", around, looks, lookups)
	if around == 0 || runtime.GOOS == "windows" && lookups == 0 {
		t.Fatal("nothing went around the tunnel during a plain restart, so the next checks prove nothing")
	}

	// The masir that installs an update isn't the service's, and on Windows its directory
	// isn't one that the driver may be loaded from.
	t.Run("from another directory", func(t *testing.T) {
		argv := root(masir, "daemon", "hold", "--user", u.Uid)
		cmd := exec.Command(argv[0], argv[1:]...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		limit := time.AfterFunc(20*time.Second, func() { _ = cmd.Process.Kill() })
		defer limit.Stop()
		said, _ := bufio.NewReader(stdout).ReadString('\n')
		if from := leavesFrom(); strings.TrimSpace(said) != "holding" || !strings.HasPrefix(from, "192.0.2.") {
			t.Errorf("said %q, and connections leave from %s", said, from)
		}
		if runtime.GOOS == "darwin" {
			run("sudo", "-n", "pkill", "-f", "masir daemon hold")
		} else {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
		t.Logf("its messages: %s", stderr.String())
		for deadline := time.Now().Add(5 * time.Second); strings.HasPrefix(leavesFrom(), "192.0.2."); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("its routes outlive it")
			}
		}
		if from := leavesFrom(); from == network {
			t.Error("the tunnel's routes are gone")
		}
	})

	before = status().GetStartedAtMs()
	var dials sync.WaitGroup
	around, lookups, looks = watch(func() {
		began := time.Now()
		dials.Go(func() { // connections that programs open while traffic is held
			for time.Since(began) < 5*time.Second {
				at := time.Since(began).Round(time.Millisecond)
				dials.Go(func() {
					start := time.Now()
					c, err := net.DialTimeout("tcp4", "1.1.1.1:80", 20*time.Second)
					if took := time.Since(start).Round(time.Millisecond); err != nil || took > 500*time.Millisecond {
						t.Logf("a connection opened at %s took %s: %v", at, took, err)
						if took > 10*time.Second {
							t.Error("it hung instead of failing at once")
						}
					}
					if err == nil {
						c.Close()
					}
				})
				time.Sleep(100 * time.Millisecond)
			}
		})
		newVersion()
		tunnelAfter(before)
		t.Logf("the tunnel was back after %s", time.Since(began).Round(time.Millisecond))
	})
	dials.Wait()
	t.Logf("new version: %d of %d looks around the tunnel, %d lookups", around, looks, lookups)
	if around != 0 || lookups != 0 {
		t.Errorf("%d connections and %d lookups went around the tunnel while a new version started", around, lookups)
	}

	// The network has to come back without the tunnel when the new version doesn't work.
	bin := service.BinaryPath()
	if runtime.GOOS == "darwin" {
		run("sudo", "-n", "mv", bin, filepath.Join(filepath.Dir(bin), "works.exe"))
		run("sudo", "-n", "cp", hanging, bin)
	} else {
		if err := os.Rename(bin, filepath.Join(filepath.Dir(bin), "works.exe")); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(hanging)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bin, raw, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	around, _, looks = watch(func() {
		newVersion()
		time.Sleep(20 * time.Second)
	})
	t.Logf("hanging version: %d of %d looks around the tunnel", around, looks)
	if around != 0 {
		t.Errorf("connections went around the tunnel %d times before the limit", around)
	}
	for deadline := time.Now().Add(80 * time.Second); leavesFrom() != network; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no network after a version that hangs: connections leave from %q", leavesFrom())
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "curl", "-sS", "-m", "15", "-o", os.DevNull, "https://github.com/").CombinedOutput(); err != nil {
		t.Errorf("no name or no connection after a version that hangs: %v %s", err, out)
	}
}

// asksLocalResolver reports whether a lookup could be sent to the first address of the
// local network, where routers are. Windows only tells a program that a filter is in the
// way for TCP, and at once; no answer means that nothing was.
func asksLocalResolver(network string) bool {
	const wsaeacces = syscall.Errno(10013)
	ip := net.ParseIP(network).To4()
	c, err := net.DialTimeout("tcp4", net.IPv4(ip[0], ip[1], ip[2], 1).String()+":53", 100*time.Millisecond)
	if err == nil {
		c.Close()
	}
	return !errors.Is(err, wsaeacces)
}

// leavesFrom is the address that a connection to the internet gets now, or "". It sends
// nothing: connecting a UDP socket only picks the route.
func leavesFrom() string {
	c, err := net.Dial("udp4", "1.0.0.1:9")
	if err != nil {
		return ""
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP.String()
}
