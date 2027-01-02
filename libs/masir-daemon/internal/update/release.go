// Package update installs new versions of masir and fresh geo data. Every update runs
// as a job (see Runner) that a UI can watch, pause, resume and stop.
package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

const (
	// ReleaseRepo publishes masir's releases: one archive per OS and architecture,
	// plus checksums.txt.
	ReleaseRepo = "Gozargah/Masir"
	// GeoRepo publishes geosite.dat and geoip.dat, each with a .sha256sum: the v2fly
	// domain list with many more domains added (ads, regional lists), and every country.
	GeoRepo = "Loyalsoldier/v2ray-rules-dat"
)

// apiBase is GitHub's API; tests point it at a local server.
var apiBase = "https://api.github.com"

type Release struct {
	Tag        string    `json:"tag_name"`
	URL        string    `json:"html_url"`
	Draft      bool      `json:"draft"`
	Prerelease bool      `json:"prerelease"`
	Published  time.Time `json:"published_at"`
	Assets     []Asset   `json:"assets"`
}

type Asset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}

func (r *Release) Asset(name string) (Asset, bool) {
	for _, a := range r.Assets {
		if a.Name == name {
			return a, true
		}
	}
	return Asset{}, false
}

// Latest is repo's newest published stable release.
func Latest(ctx context.Context, c Clients, repo string) (*Release, error) {
	return LatestChannel(ctx, c, repo, false)
}

// LatestChannel returns repo's newest published release, optionally including pre-releases.
func LatestChannel(ctx context.Context, c Clients, repo string, includePrereleases bool) (*Release, error) {
	rel, _, _, err := LatestChannelConditional(ctx, c, repo, "", includePrereleases)
	return rel, err
}

// LatestConditional is Latest, telling GitHub which release it already has (etag) so an
// unchanged release comes back as a 304 with no body. It still counts against the
// unauthenticated rate limit, so callers keep a cadence rather than polling.
// notModified reports that the caller's copy is still current, and rel is nil then.
func LatestConditional(ctx context.Context, c Clients, repo, etag string) (rel *Release, newETag string, notModified bool, err error) {
	return LatestChannelConditional(ctx, c, repo, etag, false)
}

// LatestChannelConditional asks GitHub for the newest release on either the stable
// channel (/releases/latest) or the beta channel (/releases?per_page=100, choosing the
// highest non-draft semantic version).
func LatestChannelConditional(ctx context.Context, c Clients, repo, etag string, includePrereleases bool) (rel *Release, newETag string, notModified bool, err error) {
	endpoint := apiBase + "/repos/" + repo + "/releases/latest"
	var maxBody int64 = 4 << 20
	if includePrereleases {
		endpoint = apiBase + "/repos/" + repo + "/releases?per_page=100"
		maxBody = 16 << 20
	}
	// A multi-page validator is local to the daemon. Only send each page's
	// own ETag to GitHub. If any page changes, rebuild the whole maximum.
	var previous, tags []string
	if includePrereleases && strings.HasPrefix(etag, "[") {
		if err := json.Unmarshal([]byte(etag), &previous); err != nil {
			previous = nil
		}
		etag = ""
	}
	var best *Release
	base := endpoint
	for page := 1; ; page++ {
		if page <= len(previous) {
			etag = previous[page-1]
		}
		var more bool
		var body []byte
		err = c.do(ctx, firstShare(ctx), func(ctx context.Context, hc *http.Client, moved func()) error {
			notModified, newETag, body, more = false, "", nil, false
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
			if err != nil {
				return err
			}
			req.Header.Set("Accept", "application/vnd.github+json")
			req.Header.Set("User-Agent", c.userAgent())
			if etag != "" {
				req.Header.Set("If-None-Match", etag)
			}
			resp, err := hc.Do(req)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			moved()
			more = includePrereleases && strings.Contains(strings.Join(resp.Header.Values("Link"), ","), `rel="next"`)
			switch {
			case resp.StatusCode == http.StatusNotModified && etag != "":
				notModified, newETag = true, etag
				return nil
			case resp.StatusCode == http.StatusNotModified:
				// Nothing was sent to compare with: comparing again would answer the same.
				return &diagnosticError{errors.New("GitHub answered 304 to a check that sent no tag"), "release_invalid_response", 304}
			case resp.StatusCode == http.StatusNotFound:
				return &diagnosticError{fmt.Errorf("%s has no releases yet", repo), "release_not_found", 404}
			case resp.StatusCode != http.StatusOK:
				reason := "release_http_status"
				if resp.StatusCode == 429 || resp.StatusCode == 403 && resp.Header.Get("X-RateLimit-Remaining") == "0" {
					reason = "release_rate_limited"
				}
				return &diagnosticError{fmt.Errorf("GitHub answered %s", resp.Status), reason, resp.StatusCode}
			}
			newETag = resp.Header.Get("ETag")
			body, err = io.ReadAll(io.LimitReader(movingReader{resp.Body, moved}, maxBody))
			return err
		})
		if err != nil {
			return nil, "", false, err
		}
		if len(previous) > 0 {
			if !notModified || more != (page < len(previous)) {
				return LatestChannelConditional(ctx, c, repo, "", true)
			}
			if !more {
				data, _ := json.Marshal(previous)
				return nil, string(data), true, nil
			}
			endpoint = fmt.Sprintf("%s&page=%d", base, page+1)
			continue
		}
		if notModified && !more {
			return nil, newETag, true, nil
		}
		if notModified {
			// A first-page validator cannot cover subsequent pages.
			return LatestChannelConditional(ctx, c, repo, "", true)
		}
		if !includePrereleases {
			var r Release
			if err := json.Unmarshal(body, &r); err != nil {
				return nil, "", false, &diagnosticError{err, "release_invalid_response", 0}
			}
			if r.Tag == "" {
				return nil, "", false, &diagnosticError{errors.New("GitHub returned a release without a tag"), "release_invalid_response", 0}
			}
			return &r, newETag, false, nil
		}
		var releases []Release
		if err := json.Unmarshal(body, &releases); err != nil {
			return nil, "", false, &diagnosticError{err, "release_invalid_response", 0}
		}
		for i := range releases {
			r := &releases[i]
			if r.Draft || r.Tag == "" {
				continue
			}
			cand := canonical(r.Tag)
			if !semver.IsValid(cand) {
				continue
			}
			if best == nil || semver.Compare(cand, canonical(best.Tag)) > 0 {
				best = r
			}
		}
		tags = append(tags, newETag)
		if !more {
			if page > 1 {
				data, _ := json.Marshal(tags)
				newETag = string(data)
				for _, tag := range tags {
					if tag == "" {
						newETag = ""
						break
					}
				}
			}
			break
		}
		// Keep the configured API origin and advance GitHub's numbered pages.
		etag = ""
		endpoint = fmt.Sprintf("%s&page=%d", base, page+1)
	}
	if best == nil {
		return nil, "", false, &diagnosticError{fmt.Errorf("%s has no releases yet", repo), "release_not_found", 404}
	}
	return best, newETag, false, nil
}

// Newer reports whether release tag latest is newer than version current. Development
// builds ("dev", or anything that isn't a version) are never older than a release.
func Newer(latest, current string) bool {
	l, c := canonical(latest), canonical(current)
	return semver.IsValid(l) && semver.IsValid(c) && semver.Compare(l, c) > 0
}

// IsRelease reports whether version came from a release build.
func IsRelease(version string) bool { return semver.IsValid(canonical(version)) }

func canonical(v string) string {
	if !strings.HasPrefix(v, "v") {
		v = "v" + v
	}
	return v
}

// VersionTag checks that tag is a release version before it is used to name an archive
// and a work directory. GitHub tags are external input; a tag such as "../../x" must
// never reach filepath.Join.
func VersionTag(tag string) (string, error) {
	t := strings.TrimSpace(tag)
	if t == "" || strings.ContainsAny(t, `/\`) || strings.Contains(t, "..") || !semver.IsValid(canonical(t)) {
		return "", fmt.Errorf("release tag %q isn't a version", tag)
	}
	return t, nil
}

// safeDirName rejects a tag that can't be a single directory name. Third-party releases,
// such as the geo data, use date-like tags rather than versions.
func safeDirName(tag string) (string, error) {
	t := strings.TrimSpace(tag)
	if t == "" || t == "." || strings.ContainsAny(t, `/\`) || strings.Contains(t, "..") {
		return "", fmt.Errorf("release tag %q can't name a directory", tag)
	}
	return t, nil
}
