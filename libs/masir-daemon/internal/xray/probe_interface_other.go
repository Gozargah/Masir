//go:build !darwin && (!linux || android)

package xray

func configureProbeInterface(string) error { return nil }
