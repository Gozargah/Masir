package main

// Exit codes the desktop app reads from `masir desktop ...`; 1 is any other failure.
const (
	exitMismatch               = 10 // the package isn't the signed release
	exitInstallerBusy          = 11 // the system package manager is in use
	exitInstallFailed          = 12 // the package manager refused the package
	exitServicePending         = 13 // the installed service hasn't taken the new version
	exitNotNewer               = 14 // the package isn't newer than what is installed
	exitAuthorizationCancelled = 15 // the administrator dismissed the prompt
	exitUnitPending            = 16 // the installed service unit needs reconciliation
	exitUnreachable            = 20 // the release host couldn't be reached
)

// Exit codes of `masir apply`, for scripts. 0 is a setup that is in place, whether or not it
// needed changes. All of the others but exitSetupChanged mean that nothing was changed.
const (
	exitInvalidSetup = 40 // the file can't be applied here
	exitSetupChanged = 42 // with --exit-code: something changed, or would with --dry-run
	exitSetupFetch   = 43 // a subscription couldn't be downloaded; the same file may work later
)

// codedError is an error that picks the process's exit status.
type codedError struct {
	code int
	err  error
}

func (e *codedError) Error() string { return e.err.Error() }
func (e *codedError) Unwrap() error { return e.err }

func coded(code int, err error) error { return &codedError{code, err} }
