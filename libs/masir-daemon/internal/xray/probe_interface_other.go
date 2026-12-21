//go:build !darwin && !windows && (!linux || android)

package xray

import "syscall"

func configureProbeInterface(string) error { return nil }

func DirectControl(string) func(network, address string, c syscall.RawConn) error { return nil }
