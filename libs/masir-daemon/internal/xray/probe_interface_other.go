//go:build !darwin && !freebsd

package xray

func configureProbeInterface(string) error { return nil }
