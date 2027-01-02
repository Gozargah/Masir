package stockxray

import (
	"context"
	"os/exec"
	"runtime"
	"time"
)

// Here describes the machine this runs on.
func Here() Machine {
	m := Machine{OS: runtime.GOOS}
	if m.OS == "linux" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		m.Resolved = exec.CommandContext(ctx, "resolvectl", "dns").Run() == nil // as Xray does
	}
	return m
}
