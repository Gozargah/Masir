//go:build !darwin && !linux && !windows

package systemdns

import (
	"context"
	"net"
)

// NetworkServers lists none: nothing asks them here, see package signin.
func NetworkServers(context.Context) ([]NetworkServer, error) { return nil, nil }

func (s NetworkServer) Dialer() *net.Dialer { return new(net.Dialer) }
