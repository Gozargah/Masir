package daemon

import (
	"context"
	"io"
	"log"
	"os"
	"strconv"

	xlog "github.com/xtls/xray-core/common/log"

	"github.com/Gozargah/Masir/libs/masir-core/service"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/hold"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/identity"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/wintun"
)

// HoldDir is where a hold on Windows keeps its wintun.dll if it can't be beside it.
func HoldDir() string { return service.InstallDir() + "-hold" }

// RunHold keeps traffic from leaving around the tunnel until the daemon on socket has been
// replaced by one whose tunnel runs, or until its limit. It is what `masir daemon hold` does.
func RunHold(ctx context.Context, socket string, ready io.WriteCloser) error {
	if err := wintun.Ensure(assetDir()); err != nil {
		// The masir that installs an update can run from a directory of the user's. Not the
		// service's DLL: an update may have to move that directory.
		if err := wintun.Load(HoldDir()); err != nil {
			log.Printf("load wintun.dll: %v", err)
		}
	}
	xlog.RegisterHandler(holdLogger{}) // Xray's own writes to stdout, which is ready's
	self, _ := os.Executable()
	return hold.Run(ctx, hold.Options{
		Socket:  socket,
		KeepDNS: !service.Installed() || sameFile(self, service.BinaryPath()),
		Ready:   ready,
	})
}

func sameFile(a, b string) bool {
	x, errA := os.Stat(a)
	y, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(x, y)
}

type holdLogger struct{}

func (holdLogger) Handle(m xlog.Message) {
	if g, ok := m.(*xlog.GeneralMessage); ok && g.Severity <= xlog.Severity_Warning {
		log.Print(g)
	}
}

// HoldTraffic starts that in a process of its own, for whoever is about to restart the
// service, and returns once traffic is held. exe is a masir that
// has this command. Without a tunnel it does nothing. Call the result if the restart failed.
func HoldTraffic(exe, user string) (release func()) {
	// No output: whoever waits for the end of ours would wait for the hold too.
	h, err := hold.Start(exe, user, nil)
	if err != nil {
		log.Printf("hold traffic during the restart: %v", err)
	}
	return h.Release
}

// holdTraffic is that for a daemon that restarts itself. exe is the new version by now.
// Without a hold the restart goes on as it did before there was one: an update must not
// depend on it.
func holdTraffic(exe string, id identity.Identity) {
	user := ""
	if id.UID >= 0 {
		user = strconv.Itoa(id.UID)
	}
	h, err := hold.Start(exe, user, os.Stderr)
	switch {
	case err != nil:
		log.Printf("hold traffic during the restart: %v; it may leave directly until the new version runs", err)
	case h != nil:
		log.Println("holding traffic until the new version runs")
	}
}
