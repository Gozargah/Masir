package analytics

import (
	"os"
	"regexp"
	"testing"
)

// docs/telemetry.md promises to list everything masir can send.
func TestEveryEventIsDocumented(t *testing.T) {
	doc, err := os.ReadFile("../../../../docs/telemetry.md")
	if err != nil {
		t.Fatal(err)
	}
	for event := range knownEvents {
		// A whole word: power_changed_failed doesn't document power_changed.
		if !regexp.MustCompile(`\b` + regexp.QuoteMeta(event) + `\b`).Match(doc) {
			t.Errorf("docs/telemetry.md doesn't mention %s", event)
		}
	}
}
