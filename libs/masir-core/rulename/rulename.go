// Package rulename makes up the name of a rule that nobody named. A rule's name is its
// tag: the daemon tells rules apart by it, and `masir rules edit`, `move` and the rest take
// it. The app and the command line both call New, so one rule gets one name wherever it is
// made. The app also titles its rules with the words here.
package rulename

import (
	"fmt"
	"regexp"
	"strings"
)

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// longest is how much of the two a name keeps, before the number that tells twins apart.
const longest = 40

// New is the name of a rule that matches match, its Xray JSON, and sends it to where:
// proxy, direct, block, outbound:<tag>, or the name of the server it is pinned to. A
// "config:" target there says that the server's name isn't known. The name is one word a
// person can type, numbered when a rule has it already: the daemon refuses a name that is
// taken, and one starting with "masir-", which its own rules have.
func New(match, where string, taken func(string) bool) string {
	if strings.HasPrefix(where, "config:") {
		where = "pinned"
	}
	base := Slug(subject(match) + "-" + strings.TrimPrefix(where, "outbound:"))
	name := base
	for i := 2; taken(name); i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	return name
}

// Slug turns s into a name: lowercase Latin letters and digits, with dashes between them.
// Text with none of those is just "rule".
func Slug(s string) string {
	s = strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > longest {
		s = strings.Trim(s[:longest], "-")
	}
	// A second "masir" would be "masir-2".
	if s == "" || s == "masir" || strings.HasPrefix(s, "masir-") {
		s = "rule-" + s
	}
	return strings.TrimSuffix(s, "-")
}
