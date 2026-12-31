package main

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/Gozargah/Masir/libs/masir-core/service"
	masird "github.com/Gozargah/Masir/libs/masir-daemon"
)

// installService registers bin as an automatically started service serving user (a
// SID), or updates the existing one, then starts it. The service restarts after a
// failure, and after a non-zero exit, which is how an update restarts into the new
// binary. Needs Administrator rights.
func installService(bin, user string) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	args := []string{"daemon", "run", "--user", user}
	s, err := m.OpenService(service.WindowsName)
	if err == nil {
		cfg, err := s.Config()
		if err != nil {
			s.Close()
			return err
		}
		cfg.BinaryPathName = commandLine(bin, args...)
		cfg.StartType = mgr.StartAutomatic
		if err := s.UpdateConfig(cfg); err != nil {
			s.Close()
			return err
		}
	} else {
		s, err = m.CreateService(service.WindowsName, bin, mgr.Config{
			DisplayName: "masir",
			Description: "masir daemon: Xray, routing rules and system-wide TUN",
			StartType:   mgr.StartAutomatic,
		}, args...)
		if err != nil {
			return err
		}
	}
	defer s.Close()
	restart := []mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 2 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 15 * time.Second},
	}
	if err := s.SetRecoveryActions(restart, uint32((24 * time.Hour).Seconds())); err != nil {
		return err
	}
	if err := s.SetRecoveryActionsOnNonCrashFailures(true); err != nil {
		return err
	}
	if err := stop(s); err != nil {
		return err
	}
	return s.Start()
}

func uninstallService() error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(service.WindowsName)
	if err != nil {
		return nil // not installed
	}
	defer s.Close()
	if err := stop(s); err != nil {
		return err
	}
	return s.Delete()
}

// restartCommand is for Unix, whose tools can refuse one command and allow another.
func restartCommand() []string { return nil }

func restartService() error {
	if !elevated() {
		return elevate("daemon", "restart")
	}
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(service.WindowsName)
	if err != nil {
		return err
	}
	defer s.Close()
	if err := stop(s); err != nil {
		return err
	}
	return s.Start()
}

// stopServiceForInstall stops a running service first: Windows can't replace the
// executable of a running program. It reports whether it actually stopped a running
// service so a caller that fails afterwards knows to start it again.
func stopServiceForInstall() (bool, error) {
	m, err := mgr.Connect()
	if err != nil {
		return false, err
	}
	defer m.Disconnect()
	s, err := m.OpenService(service.WindowsName)
	if err != nil {
		return false, nil // not installed
	}
	defer s.Close()
	st, err := s.Query()
	if err != nil {
		return false, err
	}
	if st.State == svc.Stopped {
		return false, nil
	}
	if err := stop(s); err != nil {
		return false, err
	}
	return true, nil
}

// stop asks the service to stop and waits up to 30 seconds for the SCM to report it
// stopped. The daemon answers the stop only after Xray's proxy and TUN are down, so
// a stopped service has released its ports.
func stop(s *mgr.Service) error {
	st, err := s.Query()
	if err != nil {
		return err
	}
	if st.State == svc.Stopped {
		return nil
	}
	if _, err := s.Control(svc.Stop); err != nil {
		if st2, qerr := s.Query(); qerr == nil && st2.State == svc.Stopped {
			return nil
		}
		return err
	}
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(300 * time.Millisecond) {
		st, err := s.Query()
		if err != nil {
			return err
		}
		if st.State == svc.Stopped {
			return nil
		}
	}
	return errors.New("the masir service didn't stop")
}

func commandLine(bin string, args ...string) string {
	line := windows.EscapeArg(bin)
	for _, a := range args {
		line += " " + windows.EscapeArg(a)
	}
	return line
}

// runDaemon runs the daemon; under the Service Control Manager it reports to it, so
// Windows can start, stop and restart it.
func runDaemon(opts masird.Options) error {
	if ok, err := svc.IsWindowsService(); err != nil || !ok {
		return masird.Run(opts)
	}
	if dir := os.Getenv("ProgramData"); dir != "" { // a service has no console for its log
		if err := os.MkdirAll(filepath.Join(dir, "masir"), 0o755); err == nil {
			if f, err := os.OpenFile(filepath.Join(dir, "masir", "masir.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
				log.SetOutput(f)
			}
		}
	}
	return svc.Run(service.WindowsName, &serviceHandler{opts: opts})
}

type serviceHandler struct{ opts masird.Options }

func (h *serviceHandler) Execute(_ []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts := h.opts
	opts.Context, opts.NoReexec = ctx, true
	done := make(chan error, 1)
	go func() { done <- masird.Run(opts) }()
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case c := <-req:
			switch c.Cmd {
			case svc.Interrogate:
				status <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				cancel()
				<-done
				return false, 0
			}
		case err := <-done:
			switch {
			case errors.Is(err, masird.ErrRestart):
				log.Println("restarting into the updated binary")
				return false, 1 // a non-zero exit: the recovery actions start the new binary
			case err != nil:
				log.Println(err)
				return false, 2
			}
			return false, 0 // a client stopped the daemon: stay stopped
		}
	}
}

// serviceDefinition is empty: the Service Control Manager keeps the service's
// configuration, not a file this can rewrite.
func serviceDefinition(string, int) string { return "" }

func applyServiceDefinition(string, string, bool) error { return nil }

func serviceDefinitionPath() string { return "" }
