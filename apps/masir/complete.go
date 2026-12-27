package main

import (
	"context"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// Completions ask a daemon that's already running and never start one: pressing Tab
// shouldn't launch a background process.

func completeRules(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	c, ok := runningDaemon()
	if !ok {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	ctx, cancel := context.WithTimeout(appCtx, rpcTimeoutShort)
	defer cancel()
	res, err := c.ListRoutingRules(ctx, &pb.ListRoutingRulesRequest{})
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	out := make([]string, 0, len(res.Rules))
	for _, r := range res.Rules {
		out = append(out, r.RuleTag+"\t→ "+ui.StripANSI(ruleTargetText(r, nil)))
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

func completeSubs(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	c, ok := runningDaemon()
	if !ok {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	ctx, cancel := context.WithTimeout(appCtx, rpcTimeoutShort)
	defer cancel()
	res, err := c.ListSubscriptions(ctx, &pb.ListSubscriptionsRequest{})
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	out := make([]string, 0, len(res.Subscriptions))
	for _, s := range res.Subscriptions {
		out = append(out, s.Name+"\t"+ui.StripANSI(subHint(s)))
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

// completeNodes offers config ids, described by name and subscription.
func completeNodes(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	c, ok := runningDaemon()
	if !ok {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	ctx, cancel := context.WithTimeout(appCtx, rpcTimeoutShort)
	defer cancel()
	list, err := c.ListSubscriptions(ctx, &pb.ListSubscriptionsRequest{IncludeConfigs: true})
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var out []string
	for _, s := range list.Subscriptions {
		for _, cfg := range s.Configs {
			out = append(out, cfg.Id+"\t"+strings.TrimSpace(cfg.Name)+" ("+s.Name+")")
		}
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

func completeSettingKeys(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var out []string
	for _, s := range settingsTable {
		if s.deprecated {
			continue
		}
		out = append(out, s.key+"\t"+s.desc)
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

// completeSetting offers a setting's key, then the values it takes.
func completeSetting(c *cobra.Command, args []string, typed string) ([]string, cobra.ShellCompDirective) {
	if len(args) != 1 {
		return completeSettingKeys(c, args, typed)
	}
	s, err := findSetting(args[0])
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var out []string
	for _, v := range s.values() {
		out = append(out, v.Value+"\t"+v.Hint)
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

func completeRuleMove(c *cobra.Command, args []string, typed string) ([]string, cobra.ShellCompDirective) {
	if len(args) == 0 {
		return completeRules(c, args, typed)
	}
	if len(args) > 1 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return []string{"first\tchecked before every other rule", "last\tchecked after every other rule"}, cobra.ShellCompDirectiveNoFileComp
}
