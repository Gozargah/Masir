package xray

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// localFileKeys are config keys that make Xray read or write a path on this machine:
// a TLS key log, certificate and key files, and the directory a masquerade serves.
// Names are compared in lower case, as Xray's own JSON decoding does.
var localFileKeys = map[string]string{
	"masterkeylog":    "writes TLS session keys to a file",
	"certificatefile": "reads a certificate from a file",
	"keyfile":         "reads a private key from a file",
	"dir":             "serves a directory of files",
}

// CheckNoLocalFiles refuses a config that would make Xray touch local files. A daemon
// with root rights runs configs it didn't write (a subscription's servers, custom
// inbounds and outbounds), and a path in one would be opened with those rights.
func CheckNoLocalFiles(config []byte) error {
	var v any
	if err := json.Unmarshal(config, &v); err != nil {
		return err
	}
	if segs, msg := walk(v); msg != "" {
		return fmt.Errorf("%s %s", formatPath(segs), msg)
	}
	return nil
}

func formatPath(segs []string) string {
	var b strings.Builder
	for i := len(segs) - 1; i >= 0; i-- {
		b.WriteByte('/')
		b.WriteString(segs[i])
	}
	return b.String()
}

func walk(v any) ([]string, string) {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if why, bad := localFileKeys[strings.ToLower(k)]; bad {
				return []string{k}, why + ", which masir doesn't allow while it runs with root rights"
			}
			if strings.EqualFold(k, "listen") {
				if s, ok := child.(string); ok && strings.HasPrefix(s, "/") {
					return []string{k}, "listens on a socket file, which masir doesn't allow while it runs with root rights"
				}
			}
			if segs, msg := walk(child); msg != "" {
				return append(segs, k), msg
			}
		}
	case []any:
		for i, child := range t {
			if segs, msg := walk(child); msg != "" {
				return append(segs, strconv.Itoa(i)), msg
			}
		}
	}
	return nil, ""
}
