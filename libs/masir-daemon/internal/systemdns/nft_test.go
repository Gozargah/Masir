package systemdns

import "testing"

func TestNftProblem(t *testing.T) {
	for out, want := range map[string]string{
		"": "",
		"/dev/stdin:4:3-14: Error: Could not process rule: No such file or directory\n\t\tct direction reply accept\n\t\t^^^^^^^^^^^^\n/dev/stdin:5:3-5: Error: another\nx\n^\n": "Could not process rule: No such file or directory (ct direction reply accept)",
		"Error: Could not process rule: Operation not supported\n":               "Could not process rule: Operation not supported",
		"netlink: Error: cache initialization failed: Operation not permitted\n": "cache initialization failed: Operation not permitted",
		"sh: something else\nand more":                                           "sh: something else",
	} {
		if got := NftProblem([]byte(out)); got != want {
			t.Errorf("NftProblem(%q) = %q, want %q", out, got, want)
		}
	}
}
