// Package daemonlog is what the clients that show the daemon's log share: telling its
// entries apart across a replay, and making their text fit to show.
package daemonlog

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/Gozargah/Masir/libs/masir-core/ansi"
	"github.com/Gozargah/Masir/libs/masir-core/diagnostics"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// History is how many recent entries a daemon keeps, and so the most it replays.
const History = 1000

// Key identifies a daemon occurrence across file reads and stream replay.
// The file reader prefixes the component, while the stream already omits it.
// Messages are hashed so retained deduplication state stays small, and holds no text.
func Key(e *pb.LogEntry) string {
	msg := strings.TrimPrefix(e.Message, "[daemon] ")
	sum := sha256.Sum256([]byte(msg))
	return fmt.Sprintf("%d\x00%s\x00%x", e.TimestampMs, e.Level, sum[:16])
}

// Window remembers the most recent shown daemon occurrences. Counts keep
// duplicate messages with the same timestamp distinct while replaying history.
type Window struct {
	limit  int
	counts map[string]int
	ring   []string
	next   int
}

func NewWindow(limit int) *Window {
	return &Window{limit: limit, counts: map[string]int{}, ring: make([]string, 0, limit)}
}

// Count is how many occurrences of key the window holds.
func (w *Window) Count(key string) int { return w.counts[key] }

func (w *Window) Add(key string) {
	if len(w.ring) < w.limit {
		w.ring = append(w.ring, key)
	} else {
		old := w.ring[w.next]
		if w.counts[old] <= 1 {
			delete(w.counts, old)
		} else {
			w.counts[old]--
		}
		w.ring[w.next] = key
		w.next = (w.next + 1) % w.limit
	}
	w.counts[key]++
}

// rpcPrefix is what gRPC puts before an error's own words.
var rpcPrefix = regexp.MustCompile(`rpc error: code = \w+ desc = `)

// Clean keeps terminal control sequences and control characters out of a message, and the
// words gRPC adds to an error. Newlines stay.
func Clean(msg string) string {
	msg = rpcPrefix.ReplaceAllString(ansi.Strip(msg), "")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t' || unicode.IsControl(r):
			return ' '
		}
		return r
	}, msg)
}

// named are the daemon's messages about a server or a subscription: what comes before its
// name, the name, and what comes after. It isn't quoted there, so general redaction can't
// tell it from the sentence. A name can hold anything these messages do, so each pattern
// is about the whole message, and takes the name to reach as far as it can. The last one
// goes with an error, and is for a daemon older than its diagnostics.
var named = []*regexp.Regexp{
	regexp.MustCompile(`(?s)^(proxy set to |server (?:duplicated|changed|deleted): |outbound (?:added|altered|removed): |subscription (?:altered|removed): )(.+)()$`),
	regexp.MustCompile(`(?s)^(subscription added: )(.+?)((?: \(\d+ configs\))?)$`),
	regexp.MustCompile(`(?s)^(subscription )(.+)( refreshed \(\d+ configs\))$`),
	regexp.MustCompile(`(?s)^(active config "(?:\\.|[^"\\])*" is no longer in )(.+)(; it keeps running)$`),
	regexp.MustCompile(`(?s)^(subscription )(.+)(: )`),
}

// Redact is Clean without what could identify a person or their servers: links, addresses,
// credentials, paths, quoted text and the names people give their servers. Cleaning comes
// first, or an escape sequence inside a secret would hide it.
func Redact(msg string) string {
	msg = Clean(msg)
	for _, re := range named {
		if re.MatchString(msg) {
			msg = re.ReplaceAllString(msg, "${1}<name>${3}")
			break
		}
	}
	return diagnostics.RedactToShare(msg)
}
