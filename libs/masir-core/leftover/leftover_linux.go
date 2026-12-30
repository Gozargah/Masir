package leftover

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
	"github.com/Gozargah/Masir/libs/masir-core/service"
	"github.com/Gozargah/Masir/libs/masir-core/tunroute"
)

// These are replaced in tests.
var (
	runDir       = paths.PrivilegedRunDir
	proc         = "/proc"
	serviceEnded = service.Ended
	redirected   = lookupsRedirected
	ipRules      = func(ctx context.Context, family string) string {
		out, _ := exec.CommandContext(ctx, "ip", family, "rule", "show").Output()
		return string(out)
	}
)

// Look finds what a killed daemon left. What a tunnel uses, or will in a moment, isn't left.
func Look(ctx context.Context) Found {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	// Before and after: a daemon may be setting this up or removing it right now.
	if InUse(ctx) != nil {
		return Found{}
	}
	f := traces(ctx)
	if !f.Any() || InUse(ctx) != nil {
		return Found{}
	}
	return f
}

func traces(ctx context.Context) Found {
	var f Found
	for _, family := range []string{"-4", "-6"} {
		rules := ipRules(ctx, family)
		f.Routes = f.Routes || strings.Contains(rules, fmt.Sprintf("lookup %d", tunroute.Table))
	}
	if _, err := os.Stat(filepath.Join(runDir, DNSNote)); err == nil {
		f.DNS = redirected(ctx) // a reload of the firewall may have removed the table since
	}
	return f
}

// InUse returns why what is there isn't left over, or nil: a daemon has its tunnel up or is
// about to, or an update holds traffic for the next one.
func InUse(ctx context.Context) error {
	if held, err := lockHeld("dns.lock"); err != nil {
		return err
	} else if held {
		return errors.New("a running masir has its tunnel up")
	}
	return InUseBesidesLock(ctx)
}

// InUseBesidesLock is InUse for whoever has the DNS lock.
func InUseBesidesLock(ctx context.Context) error {
	if held, err := lockHeld("hold.lock"); err != nil {
		return err
	} else if held {
		return errors.New("an update holds traffic until the new version runs")
	}
	if resolverListens() {
		return errors.New("masir's resolver is running") // a daemon from before that lock
	}
	if service.Installed() && !serviceEnded(ctx) {
		return errors.New("the masir service is running or about to start again")
	}
	return nil
}

// lockHeld reports whether a process has the lock called name. Only root can open the file,
// and everybody can read which files are locked. Other files with the same number, on
// another file system, count too: then nothing is removed.
func lockHeld(name string) (bool, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(filepath.Join(runDir, name), &st); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	locks, err := os.ReadFile(filepath.Join(proc, "locks"))
	if err != nil {
		return false, err
	}
	for line := range strings.Lines(string(locks)) {
		// 1: FLOCK  ADVISORY  WRITE 1234 00:19:567 0 EOF
		f := strings.Fields(line)
		if len(f) > 5 && f[1] == "FLOCK" && strings.HasSuffix(f[5], fmt.Sprintf(":%d", st.Ino)) {
			return true, nil
		}
	}
	return false, nil
}

// resolverListens reports whether something has Masir's own address for its resolver. One
// that listens on every address doesn't count: it isn't Masir's.
func resolverListens() bool {
	sockets, _ := os.ReadFile(filepath.Join(proc, "net", "udp"))
	return strings.Contains(string(sockets), " 0202007F:0035 ") // 127.0.2.2:53
}

// lookupsRedirected asks an address that nobody has (RFC 5737). Masir's table sends that to
// its resolver, where the system refuses it at once; without the table nothing comes back.
func lookupsRedirected(ctx context.Context) bool {
	conn, err := (&net.Dialer{}).DialContext(ctx, "udp4", "192.0.2.53:53")
	if err != nil {
		return true // there is no network to ask in, so go by the note
	}
	defer conn.Close()
	// The name servers of the root.
	query := []byte{0x4d, 0x53, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 2, 0, 1}
	for range 2 {
		_ = conn.SetDeadline(time.Now().Add(300 * time.Millisecond))
		if _, err = conn.Write(query); err == nil {
			_, err = conn.Read(make([]byte, 512))
		}
		if err == nil || errors.Is(err, syscall.ECONNREFUSED) {
			return true
		}
	}
	return false
}
