// Package service names the daemon's OS service, shared by the daemon (to report whether
// it's installed) and the CLI (to install it).
package service

import (
	"sync"
	"time"
)

// Label is the launchd label of the daemon's service on macOS.
const Label = "com.masir.masird"

// WindowsName is the daemon's service name in the Windows Service Control Manager.
const WindowsName = "masir"

// Info is the service as the OS sees it. Installed says its definition exists, Running
// says the service manager is running it now, and Enabled says the user hasn't turned it
// off (macOS Login Items, systemd enablement). The three are different: a plist that
// exists is not a daemon that runs, and a daemon that runs is not one that starts at
// boot.
type Info struct {
	Installed bool
	Running   bool
	Enabled   bool
}

// LegacyDarwinDir and LegacyDarwinBinary identify the fixed pre-migration
// location. Do not execute them: a Homebrew-owned parent can replace that tree.
const LegacyDarwinDir = "/usr/local/lib/masir"
const LegacyDarwinBinary = LegacyDarwinDir + "/Masir"

// statusCache keeps the UI's status stream from starting a subprocess or SCM RPC
// for every change. The answer changes only when the person or the service manager
// acts, and a few seconds of staleness is invisible.
var statusCache struct {
	mu   sync.Mutex
	at   time.Time
	info Info
}

const statusTTL = 2 * time.Second

// Status reports what the OS service manager knows. It never returns Running or Enabled
// for an OS without a service.
func Status() Info {
	statusCache.mu.Lock()
	defer statusCache.mu.Unlock()
	if !statusCache.at.IsZero() && time.Since(statusCache.at) < statusTTL {
		return statusCache.info
	}
	info := queryStatus()
	statusCache.at, statusCache.info = time.Now(), info
	return info
}
