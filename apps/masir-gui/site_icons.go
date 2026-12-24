package main

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"golang.org/x/net/publicsuffix"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// siteIconAge is when a saved icon is fetched again.
const siteIconAge = 30 * 24 * time.Hour

// siteIcons are the icons of the websites in rules. The daemon fetches them through the
// selected server; a rule shows its letter until its icon is here. Main thread only.
type siteIcons struct {
	dir     string // where they are saved; empty keeps them in memory
	known   map[string]*ui.Bitmap
	settled map[string]bool // fetched, or known to have none, in this run
	loading bool
}

// iconSite is the website whose icon stands for a rule's domain, or empty. It is only the
// registrable name, and never one that isn't public, such as a machine at home or at work.
func iconSite(raw string) string {
	if strings.HasPrefix(raw, "keyword:") {
		return "" // part of a name, not a site
	}
	site, err := publicsuffix.EffectiveTLDPlusOne(cleanRuleDomain(raw))
	if err != nil {
		return ""
	}
	if suffix, icann := publicsuffix.PublicSuffix(site); !icann && !strings.Contains(suffix, ".") {
		return ""
	}
	return site
}

// loadSiteIcons reads the saved icons of the rules' websites and, while masir is
// connected, fetches the missing ones, one at a time. A failure leaves the rest for the
// next call, which comes when masir connects or the rules change.
func (a *app) loadSiteIcons() {
	if a.siteIcons.loading {
		return
	}
	var sites []string
	for _, r := range a.rules.rules {
		if site := a.metaFor(r).info.site; site != "" && !a.siteIcons.settled[site] && (a.connected() || a.siteIcons.known[site] == nil) {
			sites = append(sites, site)
		}
	}
	if len(sites) == 0 {
		return
	}
	a.siteIcons.loading = true
	dir, fetch := a.siteIcons.dir, a.connected()
	a.async(func() {
		for _, site := range sites {
			icon, fresh := readSiteIcon(dir, site)
			settled := icon != nil && fresh
			if fetch && !settled {
				var fetched *ui.Bitmap
				if fetched, settled, fetch = a.fetchSiteIcon(dir, site); fetched != nil {
					icon = fetched
				}
			}
			if icon == nil && !settled {
				continue
			}
			a.post(func() {
				a.siteIcons.settled[site] = settled
				if icon != nil {
					a.siteIcons.known[site] = icon
					bump(a.uiIcons)
				}
			})
		}
		a.post(func() { a.siteIcons.loading = false })
	})
}

// fetchSiteIcon reports whether the site is settled, and whether to go on with others.
func (a *app) fetchSiteIcon(dir, site string) (icon *ui.Bitmap, settled, more bool) {
	ctx, cancel := rpc() // no retries: the next working probe is one
	defer cancel()
	res, err := a.d.GetSiteIcon(ctx, &pb.GetSiteIconRequest{Site: site})
	switch status.Code(err) {
	case codes.OK:
	case codes.NotFound, codes.InvalidArgument:
		return nil, true, true
	default: // no connection, or a daemon that can't
		return nil, false, false
	}
	if icon, err = ui.DecodeBitmap(res.GetImage()); err != nil || icon == nil {
		return nil, true, true
	}
	if dir != "" && os.MkdirAll(dir, 0o700) == nil {
		_ = os.WriteFile(filepath.Join(dir, site), res.GetImage(), 0o600)
	}
	return icon, true, true
}

func readSiteIcon(dir, site string) (icon *ui.Bitmap, fresh bool) {
	if dir == "" {
		return nil, false
	}
	path := filepath.Join(dir, site)
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	if icon, err = ui.DecodeBitmap(raw); err != nil {
		return nil, false
	}
	fi, err := os.Stat(path)
	return icon, err == nil && time.Since(fi.ModTime()) < siteIconAge
}

func siteIconDir() string {
	dir, err := mygo.App.Path(mygo.PathCache)
	if err != nil || dir == "" {
		return ""
	}
	return filepath.Join(dir, "site-icons")
}
