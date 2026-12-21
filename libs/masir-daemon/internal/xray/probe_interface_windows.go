//go:build windows

package xray

import (
	"errors"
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
	Update()
	Get() *net.Interface
}

// newProbeBinder finds tunName and resolves the physical outbound interface on
// Windows, where the binder keeps its interface in updater.iface. A nil binder
// with nil error means no TUN is running or stock Xray is in use.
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
			binder.Update()
			if binder.Get() == nil {
				return nil, errors.New("probe outbound interface not found")
			}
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
