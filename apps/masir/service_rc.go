//go:build !windows

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/Gozargah/Masir/libs/masir-core/service"
)

// rcScriptTemplate is the FreeBSD service. daemon(8) supervises masir: -r starts it again
// after a crash, and masir itself tells daemon(8) when an exit was asked for
// (service.EndSupervision), so a stopped daemon stays stopped as on Linux and macOS.
//
// The shell in between is replaced by masir, which writes its own log: daemon(8) would make
// one that only root can read, and that nothing keeps small (see tidyOutput).
const rcScriptTemplate = `#!/bin/sh
#
# PROVIDE: masird
# REQUIRE: NETWORKING syslogd ldconfig
# KEYWORD: shutdown
#
# Written by "masir daemon enable", and rewritten when masir is updated.
# rc.conf turns the service on at boot: masird_enable="YES"

. /etc/rc.subr

name="masird"
desc="masir daemon"
rcvar="masird_enable"

load_rc_config $name
: ${masird_enable:="NO"}

pidfile="%[3]s"
procname="%[4]s"
command="%[4]s"
command_args="-f -r -R 2 -P ${pidfile} -t ${name} /bin/sh -c 'umask 077; exec %[1]s daemon run --user %[2]d >>/var/log/masird.log 2>&1'"
stop_cmd="masird_stop"

# The daemon ends its streams and exits on SIGTERM. The wait only bounds a stop that can't
# finish (a wedged Xray, say), so shutting down never hangs on it.
masird_stop()
{
	local child waited

	if [ -z "$rc_pid" ]; then
		_run_rc_notrunning
		return 1
	fi
	echo "Stopping ${name}."
	child=$(/bin/pgrep -P "$rc_pid")
	kill -TERM "$rc_pid" 2>/dev/null
	waited=0
	while kill -0 "$rc_pid" 2>/dev/null; do
		if [ "$waited" -ge 100 ]; then
			[ -z "$child" ] || kill -KILL $child 2>/dev/null
			sleep 1
			kill -KILL "$rc_pid" 2>/dev/null
			masird_dns
			break
		fi
		sleep 0.1
		waited=$((waited + 1))
	done
	return 0
}

# A daemon that had to be killed left the system asking its tunnel for names.
masird_dns()
{
	local i

	for i in $(resolvconf -i 2>/dev/null); do
		case "$i" in
		masir[0-9]*) resolvconf -f -d "$i" ;;
		esac
	done
}

run_rc_command "$1"
`

// rcScript is the rc.d script for bin serving uid.
func rcScript(bin string, uid int) string {
	return fmt.Sprintf(rcScriptTemplate, bin, uid, service.RCPidFile, service.RCSupervisor)
}

// rcService changes the FreeBSD service. Tests replace its calls.
type rcService struct {
	path    string
	run     func(name string, args ...string) error
	ok      func(name string, args ...string) bool // a question, answered without output
	running func() bool
}

// restart starts the service, stopping it first when it runs.
func (s rcService) restart() error {
	return s.run("service", service.RCName, rcRestartVerb(s.running()))
}

// rcRestartVerb uses the "one" form: a person may start a service that rc.conf keeps off at
// boot. Restarting a service that is stopped complains that it doesn't run.
func rcRestartVerb(running bool) string {
	if running {
		return "onerestart"
	}
	return "onestart"
}

func (s rcService) enabled() bool { return s.ok("service", service.RCName, "enabled") }

func (s rcService) enable() error {
	return s.run("sysrc", "-q", service.RCName+"_enable=YES")
}

// forget drops the rc.conf line, and doesn't mind when there is none.
func (s rcService) forget() error {
	return s.run("sysrc", "-iqx", service.RCName+"_enable")
}

// read returns the script that is there now, or nil.
func (s rcService) read() ([]byte, error) {
	old, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return old, err
}

func (s rcService) write(text []byte) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".new"
	if err := os.WriteFile(tmp, text, 0o755); err != nil {
		return err
	}
	// The umask of whoever runs this must not make a script that rc can't run.
	err := os.Chmod(tmp, 0o755)
	if err == nil {
		err = os.Rename(tmp, s.path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// install writes the script, turns the service on at boot and starts it. When that fails,
// what was there before comes back.
func (s rcService) install(text string) error {
	old, err := s.read()
	if err != nil {
		return err
	}
	wasEnabled, wasRunning := old != nil && s.enabled(), old != nil && s.running()
	if err := s.write([]byte(text)); err != nil {
		return err
	}
	err = s.enable()
	if err == nil {
		err = s.restart()
	}
	if err == nil {
		return nil
	}
	return s.rolledBack(err, old, !wasEnabled, wasRunning)
}

// apply writes text when it differs from the script that is there, and then restarts a
// running service, so the new definition counts from now on. retry restarts it either way.
func (s rcService) apply(text string, retry bool) error {
	old, err := s.read()
	if err != nil {
		return err
	}
	running := s.running()
	if string(old) == text {
		if retry && running {
			return s.restart()
		}
		return nil
	}
	if err := s.write([]byte(text)); err != nil {
		return err
	}
	if !running {
		return nil
	}
	if err := s.restart(); err != nil {
		return s.rolledBack(err, old, false, true)
	}
	return nil
}

// rolledBack restores the script old, or removes the new one, and returns cause with
// whatever went wrong on the way.
func (s rcService) rolledBack(cause error, old []byte, forget, restart bool) error {
	var errs []error
	if forget {
		errs = append(errs, s.forget())
	}
	if old == nil {
		// The new script is what can stop whatever it started.
		if s.running() {
			errs = append(errs, s.run("service", service.RCName, "onestop"))
		}
		if err := os.Remove(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	} else {
		errs = append(errs, s.write(old))
		if restart {
			errs = append(errs, s.restart())
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%w (restoring the previous service failed: %v)", cause, err)
	}
	if old != nil && restart {
		return serviceBackError{cause}
	}
	return cause
}

// uninstall stops the service and removes its script and its rc.conf line.
func (s rcService) uninstall() error {
	if s.running() {
		// Asked over its socket before, the daemon may be leaving on its own just now.
		if err := s.run("service", service.RCName, "onestop"); err != nil && s.running() {
			return err
		}
	}
	if err := s.forget(); err != nil {
		return err
	}
	if err := os.Remove(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
