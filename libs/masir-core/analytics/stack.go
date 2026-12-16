package analytics

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"
)

// StackFingerprint groups panics by code locations and function names, ignoring
// goroutine IDs, pointer arguments and absolute build roots that vary per run.
func StackFingerprint(stack []byte) string {
	lines := strings.Split(strings.ReplaceAll(string(stack), "\r\n", "\n"), "\n")
	var loc []string
	var fn string
	for _, raw := range lines {
		line := strings.TrimRight(raw, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "goroutine ") || strings.HasPrefix(trimmed, "created by ") {
			continue
		}
		if strings.HasPrefix(line, "\t") {
			file := trimmed
			if i := strings.Index(file, " +0x"); i >= 0 {
				file = file[:i]
			}
			if strings.Contains(file, ".go:") {
				file = normalizeStackFile(file)
				if file != "" {
					loc = append(loc, fn+"@"+file)
				}
				fn = ""
			}
			continue
		}
		if strings.HasSuffix(trimmed, ")") {
			if i := strings.LastIndexByte(trimmed, '('); i > 0 {
				fn = trimmed[:i]
			} else {
				fn = trimmed
			}
		}
	}
	if len(loc) == 0 {
		// Stable fallback for a non-standard stack: never hash raw goroutine IDs.
		loc = append(loc, "unknown")
	}
	sum := sha256.Sum256([]byte(strings.Join(loc, "\n")))
	return hex.EncodeToString(sum[:6])
}

func normalizeStackFile(file string) string {
	file = strings.ReplaceAll(file, "\\", "/")
	for _, marker := range []string{"/libs/", "/apps/"} {
		if i := strings.Index(file, marker); i >= 0 {
			return file[i+1:]
		}
	}
	if strings.HasPrefix(file, "libs/") || strings.HasPrefix(file, "apps/") {
		return file
	}
	if i := strings.Index(file, "/src/"); i >= 0 {
		return file[i+1:]
	}
	if strings.HasPrefix(file, "/") {
		return filepath.Base(file)
	}
	return file
}
