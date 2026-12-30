package paths

import "errors"

// RootIsPerson is always false: Windows has no root, and an elevated process keeps its
// account.
func RootIsPerson() bool { return false }

func rootHome() (string, error) { return "", errors.New("Windows has no root account") }
