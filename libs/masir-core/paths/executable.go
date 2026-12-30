package paths

import "os"

var executable, executableErr = os.Executable()

// Executable is the file this process was started from. FreeBSD answers os.Executable by
// looking the running file up, which fails for good once an update has replaced it, so a
// process that outlives an update has to have asked before.
func Executable() (string, error) { return executable, executableErr }
