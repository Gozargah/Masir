package paths

import (
	"os"
	"path/filepath"
	"runtime"
)

// ConfigDir is the current user's masir directory, created if missing.
func ConfigDir() (string, error) {
	dir, err := ConfigDirNoCreate()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// ConfigDirNoCreate is ConfigDir for readers: it resolves where the
// configuration lives without creating the directory, so a diagnostic command
// never leaves an empty one behind.
//
// Root's own directory comes from the passwd entry, as the daemon serving root finds it:
// `su` without a login shell leaves $HOME at the account it was run from.
func ConfigDirNoCreate() (string, error) {
	if RootIsPerson() {
		home, err := rootHome()
		if err != nil {
			return "", err
		}
		return ConfigDirOf(home), nil
	}
	// macOS and Windows keep os.UserConfigDir. Linux/Unix resolve the same
	// env-independent path as ConfigDirOf so the user's CLI and a root daemon
	// serving that user cannot choose different trees.
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return ConfigDirOf(home), nil
	}
	base, err := os.UserConfigDir() // ~/Library/Application Support on macOS, %AppData% on Windows
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "masir"), nil
}

// ConfigDirOf is where ConfigDir points for the user whose home is home, so a root
// daemon and that user's CLI agree. On Linux it always uses ~/.config/masir rather
// than honoring XDG_CONFIG_HOME: a root service cannot see the served user's shell
// environment, so an XDG-dependent CLI path would split the configuration in two.
func ConfigDirOf(home string) string {
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "masir")
	case "windows":
		return filepath.Join(home, "AppData", "Roaming", "masir")
	default:
		return filepath.Join(home, ".config", "masir")
	}
}
