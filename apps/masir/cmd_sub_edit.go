package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/failure"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// cmdSubEdit changes a subscription's name, address or refresh interval, with flags or from
// a menu.
func cmdSubEdit(a args) error {
	all, err := loadSubs()
	if err != nil {
		return err
	}
	req := &pb.AlterSubscriptionRequest{}
	if a.has("rename") {
		name := strings.TrimSpace(a.str("rename"))
		req.Name = &name
	}
	if a.has("url") {
		url := a.str("url")
		if err := validateURL(url); err != nil {
			return err
		}
		req.Url = &url
	}
	if a.has("interval") {
		if req.CustomUpdateIntervalMinutes, err = parseInterval(a.str("interval")); err != nil {
			return err
		}
	}
	byFlags := req.Name != nil || req.Url != nil || req.CustomUpdateIntervalMinutes != nil
	if !byFlags && !ui.Interactive() {
		return advised("Without a terminal, changes must be passed as flags.", "See them:", "masir sub edit --help")
	}

	var s subNodes
	if q := a.arg(0); q != "" {
		var ok bool
		if s, ok = findSub(all, q); !ok {
			return fail("no subscription named %q", q)
		}
	} else if s, err = pickSub(all, "Which subscription do you want to change?"); err != nil {
		return err
	}
	if s.sub.Local {
		return advised("These are servers you added; there is nothing to refresh.", "Change one of them with:", "masir server edit")
	}
	if !byFlags {
		if err := askSubChange(s.sub, req); err != nil {
			return err
		}
	}
	if req.Name != nil {
		if other, ok := findSub(all, *req.Name); ok && other.sub.Id != s.sub.Id {
			return fail("another subscription is already named %q", *req.Name)
		}
	}
	req.Id = s.sub.Id

	var sp *ui.Spinner
	if req.Url != nil { // the new address is fetched before it is saved
		sp = ui.Spin(fmt.Sprintf("Fetching %q from its new address", ui.Visual(s.sub.Name)))
	}
	res, err := callLimited(limits.Action, func(ctx context.Context, c pb.DaemonServiceClient) (*pb.AlterSubscriptionResponse, error) {
		return c.AlterSubscription(ctx, req)
	})
	if err != nil {
		if sp != nil {
			note := "It still uses its old address."
			if strings.Contains(err.Error(), failure.AddressSilent) {
				note = "" // which says so
			}
			failWith(sp, "Couldn't change the subscription. ", &userError{headline: subscriptionFailure(err), note: note, cause: err})
			return errReported
		}
		return err
	}
	sub := res.Subscription
	done := fmt.Sprintf("Saved %q: %s, refreshed every %s.", ui.Visual(sub.Name), counted(int(sub.ConfigCount), "server"), minutes(sub.UpdateIntervalMinutes))
	if sp != nil {
		sp.Stop(done)
	} else {
		ui.Success(done)
	}
	return nil
}

// parseInterval reads minutes, or "default" for the provider's choice or the subInterval
// setting.
func parseInterval(v string) (*uint32, error) {
	var n uint32
	if strings.EqualFold(strings.TrimSpace(v), "default") {
		return &n, nil
	}
	if err := validateMinutes(v); err != nil {
		return nil, fail("--interval: %v, or \"default\"", err)
	}
	m, _ := strconv.Atoi(strings.TrimSpace(v))
	n = uint32(m)
	return &n, nil
}

func pickSub(all []subNodes, msg string) (subNodes, error) {
	var opts []ui.Option[string]
	for _, s := range all {
		if !s.sub.Local {
			opts = append(opts, ui.Option[string]{Label: s.sub.Name, Hint: ui.StripANSI(subHint(s.sub)), Value: s.sub.Id})
		}
	}
	if len(opts) == 0 {
		return subNodes{}, advised("There are no subscriptions yet.", "Add one:", "masir sub add <url>")
	}
	if !ui.Interactive() {
		return subNodes{}, fail("name the subscription")
	}
	id, err := ui.Select(msg, opts, opts[0].Value)
	if err != nil {
		return subNodes{}, err
	}
	s, _ := findSub(all, id)
	return s, nil
}

func askSubChange(sub *pb.Subscription, req *pb.AlterSubscriptionRequest) error {
	what, err := ui.Select("What do you want to change?", []ui.Option[string]{
		{Label: "Its name", Hint: sub.Name, Value: "name"},
		{Label: "Its address", Hint: hostOf(sub.Url), Value: "url"},
		{Label: "How often it refreshes", Hint: "every " + minutes(sub.UpdateIntervalMinutes), Value: "interval"},
	}, "name")
	if err != nil {
		return err
	}
	switch what {
	case "name":
		v, err := ui.Text("New name", "", func(v string) error {
			if strings.TrimSpace(v) == "" {
				return fail("enter a name")
			}
			return nil
		})
		req.Name = &v
		return err
	case "url":
		v, err := ui.Text("New subscription URL", "", validateURL)
		req.Url = &v
		return err
	}
	v, err := ui.Text("Refresh every how many minutes? (or \"default\")", strconv.Itoa(int(sub.UpdateIntervalMinutes)), func(v string) error {
		_, err := parseInterval(v)
		return err
	})
	if err != nil {
		return err
	}
	req.CustomUpdateIntervalMinutes, err = parseInterval(v)
	return err
}
