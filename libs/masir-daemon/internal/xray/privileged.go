package xray

import (
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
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

// managedLogBase is the only log file path Masir composes for its own daemon.
const managedLogBase = "xray-error.log"

// CheckNoLocalFiles refuses a config that would make Xray touch local files. A daemon
// with root rights runs configs it didn't write (a subscription's servers, custom
// inbounds and outbounds), and a path in one would be opened with those rights.
// managedLogPaths are the exact daemon error-log paths the caller allows; with none
// given, only Masir's protected privileged log path is recognized.
func CheckNoLocalFiles(config []byte, managedLogPaths ...string) error {
	var v any
	if err := json.Unmarshal(config, &v); err != nil {
		return err
	}
	if segs, msg := walk(v, true, managedLogPaths...); msg != "" {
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

func managedLogPath(p string, expected ...string) bool {
	if p == "" || filepath.Base(p) != managedLogBase || filepath.Dir(p) == "." {
		return false
	}
	if len(expected) > 0 {
		for _, want := range expected {
			if want != "" && p == want {
				return true
			}
		}
		return false
	}
	return defaultManagedLogPath(p)
}

// defaultManagedLogPath matches only the protected log directory Masir creates for a
// privileged daemon serving a numeric uid. Other xray-error.log paths are provider data.
func defaultManagedLogPath(p string) bool {
	slashed := path.Clean(filepath.ToSlash(p))
	if !strings.HasSuffix(slashed, "/"+managedLogBase) {
		return false
	}
	dir, name := path.Split(strings.TrimSuffix(slashed, "/"+managedLogBase))
	dir = strings.TrimSuffix(dir, "/")
	if name == "" || !allDigits(name) {
		return false
	}
	roots := []string{"/var/run/masir", filepath.ToSlash(filepath.Clean(paths.PrivilegedRunDir))}
	for _, root := range roots {
		if dir == strings.TrimSuffix(root, "/") {
			return true
		}
	}
	return false
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func walk(v any, root bool, managedLogs ...string) ([]string, string) {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			lower := strings.ToLower(k)
			if why, bad := localFileKeys[lower]; bad {
				return []string{k}, why + ", which masir doesn't allow while it runs with root rights"
			}
			if root {
				switch lower {
				case "env":
					return []string{k}, "sets process environment variables, which masir doesn't allow while it runs with root rights"
				case "geodata":
					return []string{k}, "downloads or replaces geo data files, which masir doesn't allow while it runs with root rights"
				case "log":
					if entries, ok := child.(map[string]any); ok {
						for field, raw := range entries {
							switch strings.ToLower(field) {
							case "access":
								if s, ok := raw.(string); ok && s != "" && s != "none" {
									return []string{field, k}, "writes an access log to a file, which masir doesn't allow while it runs with root rights"
								}
							case "error":
								if s, ok := raw.(string); ok && s != "" && s != "none" && !managedLogPath(s, managedLogs...) {
									return []string{field, k}, "writes an error log to a file masir doesn't manage, which masir doesn't allow while it runs with root rights"
								}
							}
						}
					}
				}
			}
			if strings.EqualFold(k, "listen") {
				if s, ok := child.(string); ok && strings.HasPrefix(s, "/") {
					return []string{k}, "listens on a socket file, which masir doesn't allow while it runs with root rights"
				}
			}
			if segs, msg := walk(child, false, managedLogs...); msg != "" {
				return append(segs, k), msg
			}
		}
	case []any:
		for i, child := range t {
			if segs, msg := walk(child, false, managedLogs...); msg != "" {
				return append(segs, strconv.Itoa(i)), msg
			}
		}
	}
	return nil, ""
}
