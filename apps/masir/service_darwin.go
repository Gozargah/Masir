package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/command"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	"github.com/Gozargah/Masir/libs/masir-core/service"
)

// The service exits 0 only when asked to (Shutdown), so KeepAlive restarts it after a
// crash but leaves it stopped after `masir daemon stop`. RunAtLoad brings it up at boot.
const plistTemplate = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <!-- Login Items groups a helper with its app when the Team ID matches. This build
       is ad-hoc (no Team ID), so the executable itself carries the name and Finder
       icon: it is installed as Masir with AppIcon.rsrc/FinderInfo.bin. -->
  <key>AssociatedBundleIdentifiers</key>
  <array><string>com.masir.app</string></array>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>daemon</string>
    <string>run</string>
    <string>--user</string>
    <string>%d</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key>
  <dict><key>SuccessfulExit</key><false/></dict>
  <key>StandardOutPath</key><string>/var/log/masird.log</string>
  <key>StandardErrorPath</key><string>/var/log/masird.log</string>
</dict>
</plist>
`

func servicePlist(bin string, uid int) string {
	return fmt.Sprintf(plistTemplate, service.Label, bin, uid)
}

// serviceDefinition is the file launchd reads for bin serving uid.
func serviceDefinition(bin string, uid int) string { return servicePlist(bin, uid) }

// applyServiceDefinition writes text to the plist and reloads launchd, so a changed
// definition applies now instead of at the next login. It must run as root.
func applyServiceDefinition(path, text string, _ bool) error {
	old, oldErr := os.ReadFile(path)
	hadOld := oldErr == nil
	if oldErr != nil && !errors.Is(oldErr, fs.ErrNotExist) {
		return oldErr
	}
	if hadOld && string(old) == text {
		return nil
	}
	priorRunning := false
	if hadOld {
		// Asked before anything changes: no answer is not "it isn't running".
		var err error
		if priorRunning, err = darwinServiceRunning(); err != nil {
			return err
		}
	}
	if err := writeFileAtomicDarwin(path, []byte(text), 0o644); err != nil {
		return err
	}
	// A provenance xattr makes launchd refuse the job; see installService.
	darwinClearXattr(path)
	// bootout waits for launchd to release the label and bootstrap retries error 5:
	// launchctl returns while the old daemon is still exiting.
	if err := darwinBootout(); err != nil {
		return putBackDarwinDefinition(path, old, hadOld, err)
	}
	if err := darwinBootstrap(); err != nil {
		restoreErr := restoreDarwinServiceDefinition(path, old, hadOld, priorRunning)
		if restoreErr != nil {
			return fmt.Errorf("%w (restoring the previous service failed: %v)", err, restoreErr)
		}
		if priorRunning {
			return serviceBackError{err}
		}
		return err
	}
	return nil
}

func writeFileAtomicDarwin(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".new"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func serviceDefinitionPath() string { return service.DefinitionPath() }

// Definition file and launchctl calls, replaceable in tests so failures don't
// touch the host's launchd service.
var (
	darwinDefinitionPath   = service.DefinitionPath
	defaultDarwinBootstrap = bootstrap
	darwinBootstrap        = defaultDarwinBootstrap
	darwinBootout          = bootout
	darwinClearXattr       = func(path string) {
		_ = command.Run(context.Background(), limits.Action, exec.Command("xattr", "-c", path))
	}
	darwinServiceRunning = func() (bool, error) {
		out, loaded, err := launchdPrint(context.Background())
		return loaded && strings.Contains(out, "state = running"), err
	}
	// Rollback must not depend on the canceled app context that ended the install.
	// Tests that replace darwinBootstrap still intercept both attempts.
	darwinRestoreBootstrap = func() error {
		if reflect.ValueOf(darwinBootstrap).Pointer() != reflect.ValueOf(defaultDarwinBootstrap).Pointer() {
			return darwinBootstrap()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return bootstrapWith(ctx)
	}
)

// putBackDarwinDefinition restores the definition that was there, or removes the new one,
// when launchd couldn't unload the job: it is asked for nothing more, and cause is why.
func putBackDarwinDefinition(path string, old []byte, hadOld bool, cause error) error {
	var err error
	if hadOld {
		err = writeFileAtomicDarwin(path, old, 0o644)
		darwinClearXattr(path)
	} else if err = os.Remove(path); errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return fmt.Errorf("%w (restoring the previous service failed: %v)", cause, err)
	}
	return cause
}

// restoreDarwinServiceDefinition removes a failed new plist or restores the previous
// one. When bootOld is set it reloads the old service with a fresh bootstrap context.
func restoreDarwinServiceDefinition(path string, old []byte, hadOld, bootOld bool) error {
	unloaded := darwinBootout()
	if !hadOld {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove the failed service definition: %w", err)
		}
		return nil
	}
	if err := writeFileAtomicDarwin(path, old, 0o644); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("restore the previous service definition: %w", err)
	}
	darwinClearXattr(path)
	if bootOld {
		if errors.Is(unloaded, service.ErrNoAnswer) { // loading it would wait for the same silence
			return fmt.Errorf("reload the previous service: %w", unloaded)
		}
		if err := darwinRestoreBootstrap(); err != nil {
			return fmt.Errorf("reload the previous service: %w", err)
		}
	}
	return nil
}

func installService(bin, user string) error {
	uid, err := strconv.Atoi(user)
	if err != nil {
		return fail("the service's user must be a uid, not %q", user)
	}
	path := darwinDefinitionPath()
	old, oldErr := os.ReadFile(path)
	hadOld := oldErr == nil
	if oldErr != nil && !errors.Is(oldErr, fs.ErrNotExist) {
		return oldErr
	}
	if err := writeFileAtomicDarwin(path, []byte(servicePlist(bin, uid)), 0o644); err != nil {
		return err
	}
	// A provenance xattr on a file written from a sandboxed or copied context makes
	// launchd refuse the job with "Bootstrap failed: 5: Input/output error".
	darwinClearXattr(path)
	if err := darwinBootout(); err != nil { // replace an earlier install
		return putBackDarwinDefinition(path, old, hadOld, err)
	}
	if err := darwinBootstrap(); err != nil {
		// An installed-but-unloaded plist would make service.Installed() true and
		// `daemon start` try to kickstart a job launchd doesn't know. Restore the
		// previous definition, or remove the new one.
		restoreErr := restoreDarwinServiceDefinition(path, old, hadOld, hadOld)
		if restoreErr != nil {
			return fmt.Errorf("%w (restoring the previous service failed: %v)", err, restoreErr)
		}
		return err
	}
	return nil
}

// launchdPrint is what launchd says about the job, and whether it has the job loaded. The
// error says that launchd gave no answer, which is not that the job isn't there.
func launchdPrint(ctx context.Context) (said string, loaded bool, err error) {
	var out strings.Builder
	err = service.Run(ctx, &out, io.Discard, "launchctl", "print", "system/"+service.Label)
	if errors.Is(err, service.ErrNoAnswer) || errors.Is(err, context.Canceled) {
		return "", false, err
	}
	return out.String(), err == nil, nil
}

// bootout unloads the service and waits until launchd has really let go of it:
// launchctl returns while the old daemon is still exiting, and a bootstrap in that
// window fails with error 5 (Input/output error).
func bootout() error {
	if _, loaded, err := launchdPrint(context.Background()); err != nil || !loaded {
		return err
	}
	err := service.Run(context.Background(), io.Discard, io.Discard, "launchctl", "bootout", "system/"+service.Label)
	if errors.Is(err, service.ErrNoAnswer) || errors.Is(err, context.Canceled) {
		return err
	}
	ctx, cancel := context.WithTimeout(appCtx, 15*time.Second)
	defer cancel()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, loaded, err := launchdPrint(context.Background()); err != nil || !loaded {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// bootstrap loads the service, retrying briefly on error 5, which launchd also returns
// for a moment after an unload.
func bootstrap() error { return bootstrapWith(appCtx) }

func bootstrapWith(ctx context.Context) error {
	var out strings.Builder
	var err error
	for i := 0; i < 20; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		out.Reset()
		err = service.Run(ctx, &out, &out, "launchctl", "bootstrap", "system", darwinDefinitionPath())
		var exit *exec.ExitError
		if err == nil || !errors.As(err, &exit) || exit.ExitCode() != 5 {
			break
		}
		t := time.NewTimer(500 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
	if errors.Is(err, service.ErrNoAnswer) || errors.Is(err, context.Canceled) {
		return fmt.Errorf("launchctl bootstrap: %w", err)
	}
	if err != nil {
		return fmt.Errorf("launchctl bootstrap: %s", strings.TrimSpace(out.String()))
	}
	return nil
}

func uninstallService() error {
	// The definition stays when launchd doesn't answer: the job may still be loaded.
	if err := bootout(); err != nil {
		return err
	}
	if err := os.Remove(service.DefinitionPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// restartCommand is what restartService runs as root.
func restartCommand() []string {
	return []string{"launchctl", "kickstart", "-k", "system/" + service.Label}
}

func restartService() error {
	argv := restartCommand()
	if elevated() {
		return run(argv[0], argv[1:]...)
	}
	return asRootDo(argv...)
}
