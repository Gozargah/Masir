package xray

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/xtls/xray-core/app/router"
	"github.com/xtls/xray-core/common"
	xserial "github.com/xtls/xray-core/common/serial"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/features/routing"
	"github.com/xtls/xray-core/infra/conf"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

type scopedRouter struct {
	*router.Router
	publication     sync.Mutex
	readers         atomic.Int64
	cleanupPending  atomic.Bool
	active          atomic.Pointer[routeTable]
	onIdle          func()
	staging         bool
	observersOnIdle func()
	profiles        map[string]*profileRouter // updated under Core.mu or before the instance starts
	retiredProfiles []*profileRouter          // closed after publication readers drain
}

type routeTable struct {
	outer    *router.Router
	profiles map[string]*profileRouter
}

// This bit prevents reader registration while retired routing state is closed.
const cleaningRoutes = 1 << 62

var registerScopedRouter = sync.OnceFunc(func() {
	common.Must(common.RegisterConfig((*wrapperspb.StringValue)(nil), func(ctx context.Context, value interface{}) (interface{}, error) {
		raw, err := base64.StdEncoding.DecodeString(value.(*wrapperspb.StringValue).Value)
		if err != nil {
			return nil, err
		}
		cfg := new(router.Config)
		if err := proto.Unmarshal(raw, cfg); err != nil {
			return nil, err
		}
		native, err := common.CreateObject(ctx, cfg)
		if err != nil {
			return nil, err
		}
		r := &scopedRouter{Router: native.(*router.Router)}
		r.publishTable()
		return r, nil
	}))
})

func installScopedRouter(cfg *core.Config) {
	registerScopedRouter()
	name := string((&router.Config{}).ProtoReflect().Descriptor().FullName())
	for i, app := range cfg.App {
		if app.Type == name {
			cfg.App[i] = xserial.ToTypedMessage(wrapperspb.String(base64.StdEncoding.EncodeToString(app.Value)))
			return
		}
	}
}

func (r *scopedRouter) PickRoute(ctx routing.Context) (routing.Route, error) {
	for r.readers.Add(1) >= cleaningRoutes {
		r.releaseRoute()
		// Cleanup holds publication and excludes new lookups.
		r.publication.Lock()
		r.publication.Unlock()
	}
	defer r.releaseRoute()
	table := r.active.Load()
	route, err := table.outer.PickRoute(ctx)
	if err != nil {
		return nil, err
	}
	if scope := table.profiles[route.GetOutboundTag()]; scope != nil {
		// A test query needs the Masir rule that selected the provider.
		// The provider's own router returns a different rule tag.
		if query, ok := ctx.(*routeContext); ok {
			query.outerRuleTag = route.GetRuleTag()
		}
		picked := scope.pick(ctx)
		switch route.GetRuleTag() {
		case SelectedInboundTag, DNSUpstreamRuleTag:
			// The provider's rules may send this destination direct, which would show
			// the person's address. A server takes it instead.
			if scope.direct[picked.GetOutboundTag()] {
				return &localRoute{Context: ctx, tag: scope.serverOrBlock()}, nil
			}
		}
		return picked, nil
	}
	return route, nil
}

func (r *scopedRouter) releaseRoute() {
	if r.readers.Add(-1) == 0 && r.cleanupPending.Load() {
		r.publication.Lock()
		defer r.publication.Unlock()
		r.cleanupIfIdle()
	}
}

// publishTable runs under Core.mu or before the instance is bound.
func (r *scopedRouter) publishTable() {
	r.active.Store(&routeTable{outer: r.Router, profiles: r.profiles})
}

type profileRouter struct {
	router        *router.Router
	prefix        string
	firstOutbound string
	loopbacks     map[string]string
	firstServer   string
	direct        map[string]bool // outbounds that leave without a server
	scope         json.RawMessage
}

func (p *profileRouter) serverOrBlock() string {
	if p.firstServer == "" {
		return "block"
	}
	return p.firstServer
}

var closeProfileRouter = func(r *router.Router) error {
	if r == nil {
		return nil
	}
	return r.Close()
}

var startProfileRouter = func(r *router.Router) error {
	if r == nil {
		return nil
	}
	return r.Start()
}

func (p *profileRouter) close() error {
	if p == nil {
		return nil
	}
	return closeProfileRouter(p.router)
}

type profileRouteContext struct {
	routing.Context
	inbound  string
	loopback bool
}

func (c profileRouteContext) GetInboundTag() string { return c.inbound }
func (c profileRouteContext) GetSkipDNSResolve() bool {
	return c.loopback || c.Context.GetSkipDNSResolve()
}

type localRoute struct {
	routing.Context
	tag string
}

func (r *localRoute) GetOutboundTag() string       { return r.tag }
func (*localRoute) GetOutboundGroupTags() []string { return nil }
func (*localRoute) GetRuleTag() string             { return "" }

func (p *profileRouter) pick(ctx routing.Context) routing.Route {
	request := profileRouteContext{Context: ctx, inbound: p.prefix + "client"}
	var seen map[string]bool
	for range 64 {
		route, err := p.router.PickRoute(request)
		tag := p.firstOutbound
		switch {
		case err == nil:
			tag = route.GetOutboundTag()
		case !errors.Is(err, common.ErrNoClue) || tag == "":
			return &localRoute{Context: ctx, tag: "block"}
		}
		step := p.loopbacks[tag]
		if step == "" {
			if route != nil {
				return route
			}
			return &localRoute{Context: ctx, tag: tag}
		}
		if seen == nil {
			seen = make(map[string]bool)
		}
		if seen[step] {
			break
		}
		seen[step] = true
		request.inbound = p.prefix + "step/" + step
		request.loopback = true
	}
	return &localRoute{Context: ctx, tag: "block"}
}

func (r *scopedRouter) configureScopes(inst *core.Instance, p *Profile) error {
	next := make(map[string]*profileRouter, len(p.scopes))
	var created []*profileRouter
	closeCreated := func() {
		for _, scope := range created {
			_ = scope.close()
		}
	}
	for tag, raw := range p.scopes {
		if existing := r.profiles[tag]; existing != nil && bytes.Equal(existing.scope, raw) {
			next[tag] = existing
			continue
		}
		var settings struct {
			conf.RouterConfig
			FirstOutbound string            `json:"firstOutbound"`
			Loopbacks     map[string]string `json:"loopbacks"`
			FirstServer   string            `json:"firstServer"`
			Direct        map[string]bool   `json:"direct"`
		}
		if err := json.Unmarshal(raw, &settings); err != nil {
			closeCreated()
			return err
		}
		cfg, err := settings.Build()
		if err != nil {
			closeCreated()
			return fmt.Errorf("build provider routing: %w", err)
		}
		if err := validateRuleAttributes(cfg); err != nil {
			closeCreated()
			return err
		}
		obj, err := core.CreateObject(inst, cfg)
		if err != nil {
			closeCreated()
			return fmt.Errorf("prepare provider routing: %w", err)
		}
		scope := obj.(*router.Router)
		if err := startProfileRouter(scope); err != nil {
			_ = closeProfileRouter(scope)
			closeCreated()
			return err
		}
		createdScope := &profileRouter{
			router: scope, prefix: strings.TrimPrefix(tag, "masir-profile-route/"),
			firstOutbound: settings.FirstOutbound, loopbacks: settings.Loopbacks,
			firstServer: settings.FirstServer, direct: settings.Direct,
			scope: append(json.RawMessage(nil), raw...),
		}
		created = append(created, createdScope)
		next[tag] = createdScope
	}
	var retired []*profileRouter
	for tag, existing := range r.profiles {
		if next[tag] != existing {
			retired = append(retired, existing)
		}
	}
	r.publication.Lock()
	r.profiles = next
	r.publishTable()
	r.retiredProfiles = append(r.retiredProfiles, retired...)
	r.publication.Unlock()
	return nil
}

// retainScopes runs under the publication lock before publishing the new table.
func (r *scopedRouter) retainScopes(p *Profile) {
	next := make(map[string]*profileRouter, len(p.scopes))
	for tag := range p.scopes {
		next[tag] = r.profiles[tag]
	}
	for tag, existing := range r.profiles {
		if _, keep := p.scopes[tag]; !keep {
			r.retiredProfiles = append(r.retiredProfiles, existing)
		}
	}
	r.profiles = next
}

// cleanupIfIdle runs under publication and keeps route lookups independent of
// each other, including DNS lookups that re-enter routing.
func (r *scopedRouter) cleanupIfIdle() {
	if r.staging || !r.cleanupPending.Load() || !r.readers.CompareAndSwap(0, cleaningRoutes) {
		return
	}
	defer r.readers.Add(-cleaningRoutes)
	r.cleanupPending.Store(false)
	if r.onIdle != nil {
		r.onIdle()
		r.onIdle = nil
	}
	if r.observersOnIdle != nil {
		r.observersOnIdle()
		r.observersOnIdle = nil
	}
	if len(r.retiredProfiles) != 0 {
		retired := r.retiredProfiles
		r.retiredProfiles = nil
		for _, scope := range retired {
			_ = scope.close()
		}
	}
}

// Close releases the profile routers along with the outer router when Xray stops.
func (r *scopedRouter) Close() error {
	r.publication.Lock()
	profiles := r.profiles
	r.profiles = nil
	retired := r.retiredProfiles
	r.retiredProfiles = nil
	r.publication.Unlock()
	var err error
	seen := make(map[*profileRouter]bool)
	closeScope := func(scope *profileRouter) {
		if scope == nil || seen[scope] {
			return
		}
		seen[scope] = true
		err = errors.Join(err, scope.close())
	}
	for _, scope := range profiles {
		closeScope(scope)
	}
	for _, scope := range retired {
		closeScope(scope)
	}
	if r.Router != nil {
		err = errors.Join(err, r.Router.Close())
	}
	return err
}
