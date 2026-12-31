package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/diagnostics"
	"github.com/Gozargah/Masir/libs/masir-core/failure"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
	"google.golang.org/grpc/status"
)

var verboseErrors bool
var cliLogEnabled bool
var jsonDiagnosticMode bool

// Only the ordinary CLI writes a user log. The daemon and elevated helpers
// have their own output and must never append to an unprivileged path.
func cliDiagnostic(action string, err error) {
	if err == nil || cancelled(err) || errors.Is(err, errReported) {
		return
	}
	if action == "" {
		action = "Command failed"
	}
	if verboseErrors && !jsonDiagnosticMode {
		fmt.Fprintln(os.Stderr, ui.Visual(diagnostics.Redact(diagnostics.Detail(err))))
	}
	if !cliLogEnabled {
		return
	}
	dir, e := paths.ConfigDir()
	if e == nil {
		e = diagnostics.Append(filepath.Join(dir, "masir-cli.log"), diagnostics.Entry{Time: time.Now(), Level: "error", Component: "cli", Action: action, Detail: diagnostics.Detail(err), Version: version})
	}
	if e != nil && verboseErrors && !jsonDiagnosticMode {
		fmt.Fprintln(os.Stderr, "Could not write the CLI log.")
	}
}

func actionMessage(err error, fallback string) string {
	if ue, ok := asUserError(err); ok {
		return ue.headline
	}
	if errorReason(err) == "ROOT_REQUIRED" {
		if containedFn() {
			return "The tunnel needs a daemon that runs as root."
		}
		return "The tunnel needs the background service."
	}
	return failure.Hint(err, fallback)
}

func subscriptionFailure(err error) string {
	if s, ok := status.FromError(err); ok && strings.Contains(s.Message(), "connection error") {
		return "Couldn't reach the background service."
	}
	return failure.RefreshHint(err, false)
}

func actionAdvice(err error) advice {
	if errorReason(err) == "ROOT_REQUIRED" {
		if containedFn() {
			return containerRootAdvice
		}
		return advice{"Install the background service:", []string{"masir daemon enable"}}
	}
	if strings.Contains(err.Error(), "connection error") {
		return advice{"Start the background service:", []string{"masir daemon start"}}
	}
	return explain(err.Error())
}
