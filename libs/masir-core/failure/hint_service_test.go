package failure

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-core/service"
)

// The app runs the command line as an administrator and gets back only what it printed, which
// the administrator prompt wraps in words of its own.
func TestHintSaysTheServiceManagerDidNotAnswer(t *testing.T) {
	for _, err := range []error{
		fmt.Errorf("launchctl bootstrap: %w", service.ErrNoAnswer),
		errors.New("exit status 1: 0:93: execution error: " + service.ErrNoAnswer.Error() + ". (1)"),
	} {
		if got := Hint(err, "Couldn't do it"); !strings.EqualFold(got, service.ErrNoAnswer.Error()+".") {
			t.Errorf("Hint(%q) = %q", err, got)
		}
	}
}
