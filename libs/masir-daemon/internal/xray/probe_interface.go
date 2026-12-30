//go:build darwin || windows

package xray

import (
	"errors"
	"net"
	"os"
	"sync"
	"syscall"

	"github.com/xtls/xray-core/proxy/tun"
	"github.com/xtls/xray-core/transport/internet"
)

const probesAvoidTun = true

// probeSocketBinder is supplied by the patched dependency. Detecting this API
// keeps stock builds working without coupling runtime binding to Go build tags.
type probeSocketBinder interface {
	BindSocket(string, string, syscall.RawConn) error
	SetExcludedTunIndex(int)
}

// configureProbeInterface keeps the helper's sockets out of the TUN named tunName, and
// reports whether it does. Helpers have no TUN inbound and therefore install their own
// binding controller.
func configureProbeInterface(tunName string) (bool, error) {
	if tunName == "" {
		return false, nil
	}
	binder, ok := any(new(tun.InterfaceUpdater)).(probeSocketBinder)
	if !ok {
		return false, nil // stock Xray
	}
	if _, err := interfaceIndex(tunName); err != nil {
		return false, err
	}
	// Nothing was measured yet, so the daemon can start over with the TUN there is by then.
	gone := func() { os.Exit(probeTunMissingExit) }
	return true, internet.RegisterDialerController(bindOutside(tunName, binder, interfaceIndex, gone))
}

// bindOutside looks the TUN up again for every socket: an apply can recreate it while the
// probe runs, and under its old index the new one would pass for a physical interface.
func bindOutside(tunName string, binder probeSocketBinder, index func(string) (int, error), gone func()) func(string, string, syscall.RawConn) error {
	var mu sync.Mutex // one socket at a time, so none is bound with the index another looked up
	return func(network, address string, conn syscall.RawConn) error {
		mu.Lock()
		defer mu.Unlock()
		tunIndex, err := index(tunName)
		if err != nil {
			if errors.Is(err, errProbeTunMissing) {
				gone()
			}
			return err
		}
		binder.SetExcludedTunIndex(tunIndex)
		refreshOutbound(binder)
		return binder.BindSocket(network, address, conn)
	}
}

func interfaceIndex(name string) (int, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return 0, err
	}
	for _, iface := range interfaces {
		if iface.Name == name {
			return iface.Index, nil
		}
	}
	return 0, errProbeTunMissing
}
