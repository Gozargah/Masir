package main

import "testing"

func TestExpectedPackageVersion(t *testing.T) {
	for _, tc := range []struct {
		format, in, want string
	}{
		{"deb", "0.1.15-beta.1", "0.1.15~beta.1"},
		{"deb", "0.1.15-rc-2", "0.1.15~rc.2"},
		{"deb", "1.2.3-beta--1", "1.2.3~beta..1"},
		{"rpm", "0.1.15-beta.1", "0.1.15~beta.1"},
		{"rpm", "1.2.3-beta--1", "1.2.3~beta__1"},
		{"rpm", "1.2.3-beta-", "1.2.3~beta_"},
	} {
		if got := expectedPackageVersion(tc.format, tc.in); got != tc.want {
			t.Errorf("expectedPackageVersion(%q, %q) = %q, want %q", tc.format, tc.in, got, tc.want)
		}
	}
}

func TestCompareInstalledPackageVersion(t *testing.T) {
	for _, tc := range []struct {
		name                              string
		format, cand, instPkg, origSemVer string
		wantCmp                           int
		wantOK                            bool
	}{
		{
			name:       "hyphenated prerelease uses original semver: rc-10 < rc-2",
			format:     "deb",
			cand:       "0.1.15-rc-10",
			instPkg:    "0.1.15~rc.2",
			origSemVer: "0.1.15-rc-2",
			wantCmp:    -1,
			wantOK:     true,
		},
		{
			name:       "hyphenated prerelease uses original semver: rc-3 > rc-2",
			format:     "deb",
			cand:       "0.1.15-rc-3",
			instPkg:    "0.1.15~rc.2",
			origSemVer: "0.1.15-rc-2",
			wantCmp:    1,
			wantOK:     true,
		},
		{
			name:       "hyphenated prerelease uses original semver: equal rc-2",
			format:     "deb",
			cand:       "0.1.15-rc-2",
			instPkg:    "0.1.15~rc.2",
			origSemVer: "0.1.15-rc-2",
			wantCmp:    0,
			wantOK:     true,
		},
		{
			name:    "lossy deb double-dot beta upgraded to stable without original semver",
			format:  "deb",
			cand:    "1.2.3",
			instPkg: "1.2.3~beta..1",
			wantCmp: 1,
			wantOK:  true,
		},
		{
			name:    "lossy deb double-dot beta equal repair without original semver",
			format:  "deb",
			cand:    "1.2.3-beta--1",
			instPkg: "1.2.3~beta..1",
			wantCmp: 0,
			wantOK:  true,
		},
		{
			name:    "lossy deb double-dot beta rejects older stable",
			format:  "deb",
			cand:    "1.2.2",
			instPkg: "1.2.3~beta..1",
			wantCmp: -1,
			wantOK:  true,
		},
		{
			name:    "rpm double-underscore prerelease upgraded to stable",
			format:  "rpm",
			cand:    "1.2.3",
			instPkg: "1.2.3~beta__1",
			wantCmp: 1,
			wantOK:  true,
		},
		{
			name:    "non-semver installed version with epoch permits update",
			format:  "deb",
			cand:    "0.1.16",
			instPkg: "1:0.1.15",
			wantCmp: 1,
			wantOK:  true,
		},
		{
			name:    "non-semver installed version with epoch and tilde permits update",
			format:  "deb",
			cand:    "0.1.16",
			instPkg: "1:0.1.15~beta.1",
			wantCmp: 1,
			wantOK:  true,
		},
		{
			name:    "invalid candidate rejected",
			format:  "deb",
			cand:    "not-a-version",
			instPkg: "0.1.15",
			wantCmp: 0,
			wantOK:  false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmp, ok := compareInstalledPackageVersion(tc.format, tc.cand, tc.instPkg, tc.origSemVer)
			if ok != tc.wantOK || cmp != tc.wantCmp {
				t.Fatalf("got (%d, %v), want (%d, %v)", cmp, ok, tc.wantCmp, tc.wantOK)
			}
		})
	}
}

func TestNewerVersionPreservesDevAsOlderThanRelease(t *testing.T) {
	if !newerVersion("0.1.15", "dev") {
		t.Fatal("0.1.15 should be newer than dev")
	}
	if newerVersion("dev", "0.1.15") {
		t.Fatal("dev should not be newer than 0.1.15")
	}
}
