//go:build darwin || (linux && !android)

package xray

import (
	"net"
	"syscall"

	"github.com/xtls/xray-core/proxy/tun"
	"github.com/xtls/xray-core/transport/internet"
)

// probeSocketBinder is supplied by the patched dependency. Detecting this API
// keeps stock builds working without coupling runtime binding to Go build tags.
type probeSocketBinder interface {
	BindSocket(string, string, syscall.RawConn) error
	SetExcludedTunIndex(int)
}

// newProbeBinder finds tunName and returns a binder that excludes it. A nil
// binder with nil error means no TUN is running or stock Xray is in use.
func newProbeBinder(tunName string) (probeSocketBinder, error) {
	if tunName == "" {
		return nil, nil
	}
	binder, ok := any(new(tun.InterfaceUpdater)).(probeSocketBinder)
	if !ok {
		return nil, nil // stock Xray
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	for _, iface := range interfaces {
		if iface.Name == tunName {
			binder.SetExcludedTunIndex(iface.Index)
			return binder, nil
		}
	}
	return nil, errProbeTunMissing
}

// Helpers have no TUN inbound and therefore install their own binding controller.
func configureProbeInterface(tunName string) error {
	binder, err := newProbeBinder(tunName)
	if err != nil || binder == nil {
		return err
	}
	return internet.RegisterDialerController(binder.BindSocket)
}

// DirectControl returns a net.Dialer.Control that binds direct sockets to the
// outbound interface, away from tunName. It returns nil when no TUN is known,
// the interface disappeared, or stock Xray is in use.
func DirectControl(tunName string) func(network, address string, c syscall.RawConn) error {
	binder, err := newProbeBinder(tunName)
	if err != nil || binder == nil {
		return nil
	}
	return binder.BindSocket
}
