//go:build !darwin && !freebsd && !linux && !windows

package hold

import (
	"errors"
	"io"
)

func block(bool) (io.Closer, error) { return nil, errors.ErrUnsupported }
