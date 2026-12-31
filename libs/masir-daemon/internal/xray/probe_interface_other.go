//go:build !darwin && !windows

package xray

const probesAvoidTun = false

func configureProbeInterface(string) (bool, error) { return false, nil }
