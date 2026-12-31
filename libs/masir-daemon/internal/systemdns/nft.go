package systemdns

import "strings"

// NftProblem is the first error in nft's output, with the line of the rules that it is about.
// One thing that the kernel doesn't support makes nft complain about every line that follows.
func NftProblem(out []byte) string {
	text := strings.TrimSpace(string(out))
	_, after, found := strings.Cut(text, "Error: ")
	if !found {
		line, _, _ := strings.Cut(text, "\n")
		return line
	}
	lines := strings.SplitN(after, "\n", 4)
	problem := strings.TrimSpace(lines[0])
	// nft quotes the line and underlines a part of it.
	if len(lines) > 2 && strings.HasPrefix(strings.TrimSpace(lines[2]), "^") {
		problem += " (" + strings.TrimSpace(lines[1]) + ")"
	}
	return problem
}
