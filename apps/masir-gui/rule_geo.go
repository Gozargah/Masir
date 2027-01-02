package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-core/rulename"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

type ruleGeoOption struct {
	code, title, titleKey, flag, search, count string
	popular                                    bool
}

// ruleGeoState is what is known of the lists of websites, or of addresses.
type ruleGeoState struct {
	all, short      []ruleGeoOption // short stands in for all until that is loaded
	known           map[string]bool
	err             string
	loading, loaded bool
	rev             int // counts the loads
}

func geoWebsiteTitle(code string) (string, string) {
	title, flag, _, ok := humanizeGeosite("geosite:" + code)
	if !ok {
		title = rulename.Topic(strings.TrimPrefix(code, "category-"))
	}
	return title, flag
}

func geoWebsiteOption(code string, count uint32) ruleGeoOption {
	title, flag := geoWebsiteTitle(code)
	v := ruleGeoOption{code: code, title: title, flag: flag}
	v.titleKey = strings.ToLower(title)
	v.search = strings.ToLower(title + " " + code + " geosite:" + code)
	if count > 0 {
		if count > 1 {
			v.count = fmt.Sprintf("%d domains", count)
		} else {
			v.count = "1 domain"
		}
	}
	return v
}

// ruleGeoCatalog is one of the two kinds of lists. They share their pages and how they load.
type ruleGeoCatalog struct {
	prefix, noun string
	kind         pb.GeoKind
}

func geoCatalog(key string) ruleGeoCatalog {
	if key == "ip" {
		return ruleGeoCatalog{"geoip:", "address lists", pb.GeoKind_GEO_KIND_IP}
	}
	return ruleGeoCatalog{"geosite:", "website lists", pb.GeoKind_GEO_KIND_SITE}
}

func (a *app) geoState(key string) *ruleGeoState {
	if key == "ip" {
		return &a.ruleGeoIP
	}
	return &a.ruleGeo
}

func geoCatalogOption(key, code string, count uint32) ruleGeoOption {
	if key != "ip" {
		return geoWebsiteOption(code, count)
	}
	title, flag, _, ok := humanizeGeoIP("geoip:" + code)
	if !ok {
		title = rulename.Topic(code)
	}
	v := ruleGeoOption{code: code, title: title, flag: flag, titleKey: strings.ToLower(title)}
	v.search = strings.ToLower(title + " " + code + " geoip:" + code)
	if count == 1 {
		v.count = "1 range"
	} else if count > 1 {
		v.count = fmt.Sprintf("%d ranges", count)
	}
	return v
}

// Cache metadata across editors, but revalidate on opening: the daemon already
// indexes installed files by modification time and size. No geo data enters a frame.
func (a *app) prepareRuleGeo() {
	for _, key := range []string{"domain", "ip"} {
		a.loadRuleGeoFor(key)
	}
}

func (a *app) loadRuleGeoFor(key string) {
	catalog := geoCatalog(key)
	st := a.geoState(key)
	if st.loading {
		return
	}
	st.loading, st.err = true, ""
	d := a.d
	a.async(func() {
		ctx, cancel := rpc()
		defer cancel()
		res, err := d.ListGeoCategories(ctx, &pb.ListGeoCategoriesRequest{Kind: catalog.kind})
		var all []ruleGeoOption
		known := map[string]bool{}
		if err == nil && res != nil {
			popular := popularCodes(key)
			for _, cat := range res.Categories {
				code := strings.ToLower(strings.TrimSpace(cat.Code))
				if code == "" || known[code] {
					continue
				}
				known[code] = true
				v := geoCatalogOption(key, code, cat.Entries)
				v.popular = slices.Contains(popular, code)
				all = append(all, v)
			}
			slices.SortFunc(all, func(a, b ruleGeoOption) int {
				if title := strings.Compare(a.titleKey, b.titleKey); title != 0 {
					return title
				}
				return strings.Compare(a.code, b.code)
			})
		}
		a.postUI(func() {
			st.loading = false
			if err == nil && len(all) == 0 {
				err = errors.New("the installed data has no " + catalog.noun)
			}
			if err != nil {
				recordFailure("Load geo categories", err.Error())
				st.err = "Couldn't load the " + catalog.noun + "."
				return
			}
			st.all, st.known, st.loaded = all, known, true
			st.rev++
		})
	})
}
