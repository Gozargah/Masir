package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func serverMoveCommand() *cobra.Command {
	move := leaf("move <id|name> <where> [other]", "Move a server in its subscription: first, last, up, down, or before another one", cmdServerMove, cobra.RangeArgs(2, 3))
	move.ValidArgsFunction = completeServerMove
	move.Example = "# List this server above the others of its subscription\n" +
		"masir server move London first\n" +
		"# Put it right above another one\n" +
		"masir server move London before Frankfurt"
	return move
}

func subResetOrderCommand() *cobra.Command {
	reset := leaf("reset-order <name>", "List a subscription's servers in the provider's order again", cmdSubResetOrder, cobra.ExactArgs(1))
	reset.ValidArgsFunction = completeReorderedSubs
	reset.Example = "# Undo every `masir server move` in this subscription\n" +
		"masir sub reset-order Work"
	return reset
}

// cmdServerMove changes the order the servers of a subscription are listed in. It never
// reconnects: nothing that runs follows that order.
func cmdServerMove(a args) error {
	all, err := loadNodes()
	if err != nil {
		return err
	}
	s, cfg, err := resolveNode(all, a.arg(0))
	if err != nil {
		return err
	}
	before, err := serverPlace(all, s, cfg, strings.ToLower(a.arg(1)), a.arg(2))
	if err != nil {
		return err
	}
	_, err = call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.MoveConfigsResponse, error) {
		return c.MoveConfigs(ctx, &pb.MoveConfigsRequest{SubscriptionId: s.sub.Id, ConfigIds: []string{cfg.Id}, BeforeConfigId: before})
	})
	if status.Code(err) == codes.NotFound {
		return advised("The servers changed meanwhile, so nothing was moved.", "See them as they are now:", "masir server list")
	}
	if err != nil {
		return err
	}
	// Where it is now, by the list the move was made on.
	order := slices.DeleteFunc(configIDs(s), func(id string) bool { return id == cfg.Id })
	at := slices.Index(order, before)
	if at < 0 {
		at = len(order)
	}
	ui.Success(ui.Visual(fmt.Sprintf("Server %q is now #%d of %d in %q.", cfg.Name, at+1, len(s.configs), s.sub.Name)))
	return nil
}

// serverPlace returns the ID of the server of s that cfg goes before, or "" for the end.
func serverPlace(all []subNodes, s subNodes, cfg *pb.SubscriptionConfig, where, other string) (string, error) {
	if where != "before" {
		if other != "" {
			return "", fail("%q takes no other server; did you mean \"before\"?", where)
		}
		return namedPlace(configIDs(s), cfg.Id, where)
	}
	if other == "" {
		return "", fail("name the server to go before: masir server move %s before <other>", quoteArg(cfg.Name))
	}
	own := []subNodes{s}
	if len(matchNodes(own, other)) == 0 && len(matchNodes(all, other)) > 0 {
		return "", fail("%q isn't in %q; a server moves only among those of its own subscription", other, s.sub.Name)
	}
	_, o, err := resolveNode(own, other)
	if err != nil {
		return "", err
	}
	if o.Id == cfg.Id {
		return "", fail("a server can't go before itself")
	}
	return o.Id, nil
}

func configIDs(s subNodes) []string {
	ids := make([]string, len(s.configs))
	for i, c := range s.configs {
		ids[i] = c.Id
	}
	return ids
}

// cmdSubResetOrder undoes the moves of a subscription's servers.
func cmdSubResetOrder(a args) error {
	all, err := loadSubs()
	if err != nil {
		return err
	}
	s, ok := findSub(all, a.arg(0))
	if !ok {
		return fail("no subscription named %q", a.arg(0))
	}
	if s.sub.Local {
		return fail("%q has no provider: its order is only yours", s.sub.Name)
	}
	if !s.sub.CustomConfigOrder {
		ui.Info(ui.Visual(fmt.Sprintf("The servers of %q are in the provider's order.", s.sub.Name)))
		return nil
	}
	if _, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.ResetConfigOrderResponse, error) {
		return c.ResetConfigOrder(ctx, &pb.ResetConfigOrderRequest{SubscriptionId: s.sub.Id})
	}); err != nil {
		return err
	}
	ui.Success(ui.Visual(fmt.Sprintf("The servers of %q are in the provider's order again.", s.sub.Name)))
	return nil
}

// completeServerMove offers servers, then the places, then the other servers of the same
// subscription.
func completeServerMove(c *cobra.Command, args []string, typed string) ([]string, cobra.ShellCompDirective) {
	switch {
	case len(args) == 0:
		return completeNodes(c, args, typed)
	case len(args) == 1:
		return movePlaces, cobra.ShellCompDirectiveNoFileComp
	case len(args) > 2 || !strings.EqualFold(args[1], "before"):
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return serverMoveNeighbours(completionSubs(true), args[0]), cobra.ShellCompDirectiveNoFileComp
}

func serverMoveNeighbours(subs []*pb.Subscription, q string) []string {
	all := make([]subNodes, len(subs))
	for i, s := range subs {
		all[i] = subNodes{sub: s, configs: s.Configs}
	}
	s, cfg, err := resolveNode(all, q)
	if err != nil {
		return nil
	}
	var out []string
	for _, c := range s.configs {
		if c.Id != cfg.Id {
			out = append(out, c.Id+"\t"+strings.TrimSpace(c.Name))
		}
	}
	return out
}

// completeReorderedSubs offers the subscriptions that have an order to reset.
func completeReorderedSubs(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return reorderedSubs(completionSubs(false)), cobra.ShellCompDirectiveNoFileComp
}

func reorderedSubs(subs []*pb.Subscription) []string {
	var out []string
	for _, s := range subs {
		if s.CustomConfigOrder {
			out = append(out, s.Name+"\t"+ui.StripANSI(subHint(s)))
		}
	}
	return out
}

// completionSubs are the subscriptions of a daemon that runs already, or none.
func completionSubs(configs bool) []*pb.Subscription {
	c, ok := runningDaemon()
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(appCtx, rpcTimeoutShort)
	defer cancel()
	res, err := c.ListSubscriptions(ctx, &pb.ListSubscriptionsRequest{IncludeConfigs: configs})
	if err != nil {
		return nil
	}
	return res.Subscriptions
}
