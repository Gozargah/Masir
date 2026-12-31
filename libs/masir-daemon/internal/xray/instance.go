package xray

import (
	"context"
	"fmt"
	"log"
	"runtime/debug"
	"slices"
	"sync/atomic"

	"github.com/xtls/xray-core/app/dispatcher"
	appdns "github.com/xtls/xray-core/app/dns"
	"github.com/xtls/xray-core/app/outbound"
	proxyman "github.com/xtls/xray-core/app/proxyman/outbound"
	"github.com/xtls/xray-core/app/router"
	"github.com/xtls/xray-core/app/routing"
	clog "github.com/xtls/xray-core/common/log"
	xserial "github.com/xtls/xray-core/common/serial"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/transport/internet"
)

// instance is an Xray whose DNS client, router and observers can be replaced while it runs.
type instance struct {
	*core.Instance
	routes    *scopedRouter
	observers *liveObservatory
	dns       *liveDNS // nil when the config has no DNS section
	dnsHeard  atomic.Int64
	finishing []outbound.Handler // removed outbounds that may still carry connections
	liveRules bool               // the dispatcher follows routes when it is replaced
	// leaving holds, for each outbound tag that has no count of its connections, the
	// contexts of the handlers it was taken from. One ends when its handler closes.
	leaving map[string][]context.Context
}

// routerSetter is supplied by the patched dependency. Stock Xray routes with its own router,
// which knows neither provider rules nor a router replaced while it runs.
type routerSetter interface {
	SetRouter(interface {
		PickRoute(routing.Context) (routing.Route, error)
	})
}

// newInstance builds cfg around Masir's own parts. Handlers keep the DNS client and the
// dispatcher they were built with, so those parts go in before any handler does.
func newInstance(cfg *core.Config) (*instance, error) {
	var routes *router.Config
	var dns *appdns.Config
	for _, app := range cfg.App {
		settings, err := app.GetInstance()
		if err != nil {
			return nil, err
		}
		switch settings := settings.(type) {
		case *router.Config:
			routes = settings
		case *appdns.Config:
			dns = settings
		}
	}
	base := &core.Config{Extension: cfg.Extension}
	base.App = slices.DeleteFunc(slices.Clone(cfg.App), func(app *xserial.TypedMessage) bool {
		return app.Type == routerConfigType || app.Type == dnsConfigType
	})
	errorLog, err := takeErrorLog(base)
	if err != nil {
		return nil, err
	}
	inst, err := core.New(base)
	if err != nil {
		return nil, err
	}
	if errorLog != nil {
		tee, err := newErrorLog(errorLog, inst.Logger)
		if err != nil {
			_ = inst.Close()
			return nil, err
		}
		inst.AddComponents(tee)
		clog.RegisterHandler(tee)
	}
	i := &instance{Instance: inst, observers: new(liveObservatory), routes: &scopedRouter{Router: inst.Router}}
	if err := i.assemble(cfg, routes, dns); err != nil {
		_ = inst.Close()
		return nil, err
	}
	return i, nil
}

// recoverXray turns a panic of Xray's into err. Xray panics on some values it could refuse,
// and one bad server must not take the daemon down with it. Defer it directly.
func recoverXray(err *error) {
	if r := recover(); r != nil {
		log.Printf("xray panicked: %v\n%s", r, debug.Stack())
		*err = fmt.Errorf("xray panicked: %v", r)
	}
}

// A panic becomes an error here, so that newInstance closes what was already built.
func (i *instance) assemble(cfg *core.Config, routes *router.Config, dns *appdns.Config) (err error) {
	defer recoverXray(&err)
	dispatch, ok := i.Dispatcher.(*dispatcher.DefaultDispatcher)
	if !ok {
		return fmt.Errorf("unexpected Xray dispatcher %T", i.Dispatcher)
	}
	if dns != nil {
		client, err := i.newDNS(dns)
		if err != nil {
			return err
		}
		i.dns = newLiveDNS(client, &i.dnsHeard)
		i.DNS = i.dns
		i.AddComponents(i.dns)
	}
	i.Observatory = i.observers
	i.AddComponents(i.observers)
	if routes != nil {
		if err := i.Router.Init(i.Ctx, routes, i.DNS, i.Outbound, i.observers); err != nil {
			return err
		}
	}
	i.routes.publishTable()
	i.AddComponents(i.routes)
	dispatch.Init(i.Outbound, i.Router, i.Policy, i.Stats, i.FakeDNS)
	if custom, ok := any(dispatch).(routerSetter); ok {
		custom.SetRouter(i.routes)
		i.liveRules = true
	}
	internet.InitSystemDialer(i.DNS, i.Outbound)

	for _, in := range cfg.Inbound {
		if err := core.AddInboundHandler(i.Instance, in); err != nil {
			return err
		}
	}
	for _, out := range cfg.Outbound {
		if err := core.AddOutboundHandler(i.Instance, out); err != nil {
			return err
		}
	}
	return nil
}

// Xray's own RemoveHandler cuts the connections that still use a handler. The patched
// dependency has one that lets them finish; stock Xray can only leave an outbound open.
func (i *instance) removeOutbound(tag string) {
	handler := i.Outbound.GetHandler(tag)
	if handler == nil {
		return
	}
	i.rememberDrained(handler)
	if m, ok := any(i.Outbound).(interface{ DrainHandler(outbound.Handler) }); ok {
		m.DrainHandler(handler)
	} else {
		i.Outbound.RemoveHandlerIfCurrent(handler)
	}
	if h, ok := handler.(*proxyman.Handler); ok && isProfileOutbound(tag) && profileFlows(tag) == "" {
		if i.leaving == nil {
			i.leaving = make(map[string][]context.Context)
		}
		i.leaving[tag] = append(slices.DeleteFunc(i.leaving[tag], ended), h.Ctx)
	}
}

func ended(ctx context.Context) bool { return ctx.Err() != nil }

// drained reports whether every handler removed under tag has closed, which each does
// once its last connection has ended.
func (i *instance) drained(tag string) bool {
	return !slices.ContainsFunc(i.leaving[tag], func(ctx context.Context) bool { return !ended(ctx) })
}

func (i *instance) removeInbound(ctx context.Context, tag string) error {
	if m, ok := any(i.Inbound).(interface {
		DrainHandler(context.Context, string) error
	}); ok {
		return m.DrainHandler(ctx, tag)
	}
	return i.Inbound.RemoveHandler(ctx, tag)
}

func (i *instance) newDNS(cfg *appdns.Config) (*appdns.DNS, error) {
	return appdns.New(i.Ctx, cfg, dnsDispatcher{i.Dispatcher, &i.dnsHeard}, i.FakeDNS)
}

func (i *instance) newRouter(cfg *router.Config) (*router.Router, error) {
	r := new(router.Router)
	if err := r.Init(i.Ctx, cfg, i.DNS, i.Outbound, i.observers); err != nil {
		return nil, err
	}
	return r, nil
}

var (
	routerConfigType = xserial.GetMessageType(new(router.Config))
	dnsConfigType    = xserial.GetMessageType(new(appdns.Config))
)
