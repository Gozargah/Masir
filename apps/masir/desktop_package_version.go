package main

import (
	"regexp"
	"strings"

	"golang.org/x/mod/semver"
)

var rpmPackageVersionUnsafeRe = regexp.MustCompile(`[^A-Za-z0-9._+~^]`)

// newerVersion compares release semantic versions (for example from --version output).
func newerVersion(a, b string) bool {
	canon := func(v string) string { return "v" + strings.TrimPrefix(strings.TrimSpace(v), "v") }
	return semver.IsValid(canon(a)) && semver.Compare(canon(a), canon(b)) > 0
}

func expectedPackageVersion(format, version string) string {
	v := strings.TrimPrefix(version, "v")
	if format == "rpm" {
		v, build, _ := strings.Cut(v, "+")
		if base, pre, ok := strings.Cut(v, "-"); ok {
			v = base + "~" + pre
		}
		if build != "" {
			v += "+" + build
		}
		return rpmPackageVersionUnsafeRe.ReplaceAllString(v, "_")
	}
	if base, pre, ok := strings.Cut(v, "-"); ok {
		v = base + "~" + strings.ReplaceAll(pre, "-", ".")
	}
	return strings.ReplaceAll(v, "+", "~")
}

func normalizePackageVersion(v string) string {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if base, rest, ok := strings.Cut(v, "~"); ok {
		rest = strings.ReplaceAll(rest, "_", "-")
		if pre, build, hasBuild := strings.Cut(rest, "~"); hasBuild {
			return base + "-" + pre + "+" + build
		}
		return base + "-" + rest
	}
	return v
}

// compareInstalledPackageVersion compares candidateSemVer against the installed Linux
// package version. It prefers the installed binary's original SemVer when its mapped
// metadata matches installedPkg, then reversible normalized SemVer, then Debian-like
// comparison for lossy prerelease metadata, and treats non-SemVer distro versions (such
// as epochs) as older than a valid SemVer candidate.
func compareInstalledPackageVersion(format, candidateSemVer, installedPkg, installedOrigSemVer string) (int, bool) {
	candV := "v" + strings.TrimPrefix(strings.TrimSpace(candidateSemVer), "v")
	if !semver.IsValid(candV) {
		return 0, false
	}
	instTrim := strings.TrimPrefix(strings.TrimSpace(installedPkg), "v")
	if installedOrigSemVer != "" {
		origV := "v" + strings.TrimPrefix(strings.TrimSpace(installedOrigSemVer), "v")
		if semver.IsValid(origV) && expectedPackageVersion(format, origV) == instTrim {
			return semver.Compare(candV, origV), true
		}
	}
	instNorm := "v" + normalizePackageVersion(instTrim)
	if semver.IsValid(instNorm) {
		return semver.Compare(candV, instNorm), true
	}
	if base, _, hasTilde := strings.Cut(instTrim, "~"); hasTilde && semver.IsValid("v"+base) {
		candNoBuild, _, _ := strings.Cut(strings.TrimPrefix(candV, "v"), "+")
		return compareDebLikeVersion(expectedPackageVersion(format, candNoBuild), instTrim), true
	}
	return 1, true
}

func compareDebLikeVersion(a, b string) int {
	debCharRank := func(s string, idx int) int {
		if idx >= len(s) {
			return 0
		}
		c := s[idx]
		switch {
		case c == '~':
			return -1
		case (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z'):
			return int(c)
		default:
			return int(c) + 256
		}
	}
	isDigit := func(b byte) bool { return b >= '0' && b <= '9' }

	i, j := 0, 0
	for i < len(a) || j < len(b) {
		na, nb := i, j
		for na < len(a) && !isDigit(a[na]) {
			na++
		}
		for nb < len(b) && !isDigit(b[nb]) {
			nb++
		}
		for i < na || j < nb {
			ra, rb := debCharRank(a[:na], i), debCharRank(b[:nb], j)
			if ra != rb {
				if ra < rb {
					return -1
				}
				return 1
			}
			i++
			j++
		}
		da, db := i, j
		for da < len(a) && isDigit(a[da]) {
			da++
		}
		for db < len(b) && isDigit(b[db]) {
			db++
		}
		numA := strings.TrimLeft(a[i:da], "0")
		numB := strings.TrimLeft(b[j:db], "0")
		if len(numA) != len(numB) {
			if len(numA) < len(numB) {
				return -1
			}
			return 1
		}
		if numA != numB {
			if numA < numB {
				return -1
			}
			return 1
		}
		i, j = da, db
	}
	return 0
}
