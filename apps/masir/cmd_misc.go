package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
	"github.com/Gozargah/Masir/libs/masir-core/service"
	"github.com/Gozargah/Masir/libs/masir-core/stockxray"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// daemonLogPath is where the daemon wrote its startup output: the service's own log
// when it's installed, otherwise the background daemon's file in the config folder.
func daemonLogPath() string {
	if service.Installed() {
		switch runtime.GOOS {
		case "darwin", "freebsd":
			return "/var/log/masird.log"
		case "linux":
			return service.Output()
		case "windows":
			if dir := os.Getenv("ProgramData"); dir != "" {
				return filepath.Join(dir, "masir", "masir.log")
			}
		}
	}
	dir, _ := paths.ConfigDirNoCreate()
	return filepath.Join(dir, "masird.log")
}

func logLevelFilter(level string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "":
		return "", nil
	case "debug", "info", "warn", "warning", "error":
		return strings.ToLower(strings.TrimSpace(level)), nil
	}
	return "", fail("--level is debug, info, warn, or error")
}

func logLines(lines string) (int, error) {
	if strings.TrimSpace(lines) == "" {
		return 200, nil
	}
	n, err := strconv.Atoi(lines)
	if err != nil || n < 0 {
		return 0, fail("--lines is a non-negative whole number of entries")
	}
	return n, nil
}

func levelText(level string) string {
	lower := strings.ToLower(level)
	l := "[" + lower + "]"
	switch lower {
	case "error":
		return ui.Red(l)
	case "warn", "warning":
		return ui.Yellow(l)
	case "debug":
		return ui.Gray(l)
	}
	return ui.Blue(l)
}

const noConfigYet = "Xray isn't running, so there's no config yet."

func cmdGetConfig(a args) error {
	c, ok := runningDaemon() // none is started only to say that nothing runs
	if !ok && serviceIsInstalled() {
		return advised(noConfigYet, "The masir service is stopped. Start it with:", "masir daemon start")
	}
	if !ok {
		return advised(noConfigYet, "Start it with:", "masir connect")
	}
	ctx, cancel := rpc()
	defer cancel()
	res, err := c.GetXrayConfig(ctx, &pb.GetXrayConfigRequest{})
	if err != nil {
		return err
	}
	if res.Json == "" {
		return advised(noConfigYet, "Start it with:", "masir connect")
	}
	if a.boolean("raw", false) {
		var out bytes.Buffer
		if json.Indent(&out, []byte(res.Json), "", "  ") != nil {
			fmt.Println(res.Json)
			return nil
		}
		fmt.Println(out.String())
		return nil
	}
	config, err := stockxray.Export([]byte(res.Json), stockxray.Here())
	if err != nil {
		return fail("%v. `masir get-config --raw` prints it as it is", err)
	}
	fmt.Println(string(config.JSON))
	// Never on stdout, which is often a file.
	for _, note := range config.Notes {
		fmt.Fprintln(os.Stderr, "note: "+ui.Visual(note))
	}
	return nil
}
