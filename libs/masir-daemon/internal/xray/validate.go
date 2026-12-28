package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strings"

	"github.com/xtls/xray-core/app/proxyman"
	"github.com/xtls/xray-core/app/router"
	routingsession "github.com/xtls/xray-core/app/router/session"
	"github.com/xtls/xray-core/common"
	corenet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/reflect"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/infra/conf"
	"github.com/xtls/xray-core/proxy/wireguard"
	"github.com/xtls/xray-core/transport/internet/splithttp"
)

var (
	ErrNotRunning = errors.New("xray is not running")
	ErrInvalid    = errors.New("invalid argument")
)

type RouteQuery struct {
	Domain     string
	IP         string
	Port       uint32
	Network    string // "tcp" (default) or "udp"
	InboundTag string
}

type RouteResult struct {
	RuleTag     string
	OutboundTag string
	Matched     bool // false means no rule matched and Xray falls back to the first outbound
}

func (c *Core) TestRoute(ctx context.Context, q RouteQuery) (RouteResult, error) {
	rc := &routeContext{
		InboundTag:   q.InboundTag,
		TargetDomain: q.Domain,
		TargetPort:   q.Port,
	}
	switch strings.ToLower(q.Network) {
	case "", "tcp":
		rc.Network = corenet.Network_TCP
	case "udp":
		rc.Network = corenet.Network_UDP
	default:
		return RouteResult{}, fmt.Errorf("network %q: %w", q.Network, ErrInvalid)
	}
	if q.IP != "" {
		ip := net.ParseIP(q.IP)
		if ip == nil {
			return RouteResult{}, fmt.Errorf("ip %q: %w", q.IP, ErrInvalid)
		}
		if v4 := ip.To4(); v4 != nil {
			ip = v4 // Xray's IP matchers treat a 16-byte address as IPv6
		}
		rc.TargetIPs = []corenet.IP{ip}
	}
	if q.Domain == "" && q.IP == "" {
		return RouteResult{}, fmt.Errorf("domain or ip is required: %w", ErrInvalid)
	}

	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.inst == nil {
		return RouteResult{}, ErrNotRunning
	}
	if err := ctx.Err(); err != nil {
		return RouteResult{}, err
	}
	res, err := c.inst.routes.PickRoute(rc)
	if err != nil {
		if errors.Is(err, common.ErrNoClue) {
			return RouteResult{OutboundTag: firstTag(c.cur.outbounds)}, nil
		}
		return RouteResult{}, err
	}
	tag := rc.outerRuleTag
	if tag == "" {
		tag = res.GetRuleTag()
	}
	return RouteResult{RuleTag: tag, OutboundTag: res.GetOutboundTag(), Matched: true}, nil
}

// ValidateOutbound reports whether Xray can build raw as an outbound and run it.
func ValidateOutbound(raw json.RawMessage) error {
	built, err := buildOutbound(raw)
	if err != nil {
		return err
	}
	return checkOutbound(built)
}

// CheckOutbounds validates the outbounds that Apply(p) would add. A saved server was
// validated by the version that saved it, which may have accepted what this one doesn't.
func (c *Core) CheckOutbounds(p *Profile) error {
	c.mu.RLock()
	var runs map[string]item
	if c.cur != nil {
		runs = byTag(c.cur.outbounds)
	}
	c.mu.RUnlock()
	for _, o := range p.outbounds {
		// Building one logs Xray's warnings about it, which must not repeat at every change.
		if have, ok := runs[o.Tag]; ok && bytes.Equal(have.JSON, o.JSON) {
			continue
		}
		if err := ValidateOutbound(o.JSON); err != nil {
			return fmt.Errorf("outbound %q: %w", o.Tag, err)
		}
	}
	return nil
}

// checkOutbound refuses what Xray builds and then can't use. The XHTTP dialer panics on
// the first connection, in a goroutine of Xray's that nothing can recover, so it must
// never get there.
func checkOutbound(built *core.OutboundHandlerConfig) error {
	settings, err := built.ProxySettings.GetInstance()
	if err != nil {
		return err
	}
	if wg, ok := settings.(*wireguard.DeviceConfig); ok {
		// Nothing beyond what Xray asks for at start: a stricter check would refuse a
		// server that works.
		if len(wg.Peers) == 0 {
			return errors.New("WireGuard has no peers")
		}
		for _, peer := range wg.Peers {
			if peer.PublicKey == "" {
				return errors.New("a WireGuard peer has no publicKey")
			}
			if peer.Endpoint == "" {
				return errors.New("a WireGuard peer has no endpoint")
			}
		}
		for _, address := range wg.Endpoint {
			if _, err := netip.ParseAddr(address); err == nil {
				continue
			}
			if _, err := netip.ParsePrefix(address); err != nil {
				return fmt.Errorf("WireGuard address %q isn't an IP address or prefix", address)
			}
		}
	}
	if built.SenderSettings == nil {
		return nil
	}
	sender, err := built.SenderSettings.GetInstance()
	if err != nil {
		return err
	}
	cfg, ok := sender.(*proxyman.SenderConfig)
	if !ok || cfg.StreamSettings.GetEffectiveProtocol() != "xhttp" {
		return nil
	}
	transport, err := cfg.StreamSettings.GetEffectiveTransportSettings()
	if err != nil {
		return err
	}
	if xhttp, ok := transport.(*splithttp.Config); ok && xhttp.DownloadSettings != nil {
		if xhttp.DownloadSettings.Address == nil {
			return errors.New("XHTTP downloadSettings has no address")
		}
		if xhttp.DownloadSettings.GetEffectiveProtocol() != "xhttp" {
			return errors.New("XHTTP downloadSettings uses another transport than XHTTP")
		}
	}
	return nil
}

// DescribeOutbound renders what Xray builds from raw, so two outbounds that are written
// differently but run the same give the same text.
func DescribeOutbound(raw json.RawMessage) ([]byte, error) {
	built, err := buildOutbound(raw)
	if err != nil {
		return nil, err
	}
	text, ok := reflect.MarshalToJson(built, true)
	if !ok {
		return nil, errors.New("can't describe the outbound")
	}
	return []byte(text), nil
}

// ValidateInbound reports whether Xray can build raw as an inbound.
func ValidateInbound(raw json.RawMessage) error {
	_, err := buildInbound(raw)
	return err
}

// ValidateRule reports whether Xray can build raw as a routing rule.
func ValidateRule(raw json.RawMessage) error {
	cfg, err := buildRule(raw)
	if err != nil {
		return err
	}
	if err := validateRuleAttributes(cfg); err != nil {
		return err
	}
	_, err = cfg.Rule[0].BuildCondition()
	return err
}

// ValidateRuleMatch validates a saved rule match object (without target fields)
// by temporarily attaching a dummy outboundTag for Xray's rule builder.
func ValidateRuleMatch(match json.RawMessage) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(match, &m); err != nil || m == nil {
		return errors.New("not a JSON object")
	}
	m["outboundTag"] = json.RawMessage(`"direct"`)
	full, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return ValidateRule(full)
}

// Xray's condition builder assumes attribute expressions are valid.
func validateRuleAttributes(cfg *router.Config) error {
	for i, rule := range cfg.Rule {
		for _, pattern := range rule.Attributes {
			if _, err := regexp.Compile(pattern); err != nil {
				return fmt.Errorf("routing rule %d has an invalid attribute expression", i+1)
			}
		}
	}
	return nil
}

func buildInbound(raw json.RawMessage) (*core.InboundHandlerConfig, error) {
	var ic conf.InboundDetourConfig
	if err := json.Unmarshal(raw, &ic); err != nil {
		return nil, err
	}
	return ic.Build()
}

func buildOutbound(raw json.RawMessage) (_ *core.OutboundHandlerConfig, err error) {
	defer recoverXray(&err) // a null in a list of peers or noises is dereferenced
	var oc conf.OutboundDetourConfig
	if err := json.Unmarshal(raw, &oc); err != nil {
		return nil, err
	}
	return buildOutboundCompat(&oc)
}

func buildRule(raw json.RawMessage) (*router.Config, error) {
	rc := conf.RouterConfig{RuleList: []json.RawMessage{raw}}
	return rc.Build() // resolves geosite/geoip here, so the daemon needs the .dat files
}

// routeContext supplies query fields without depending on RPC configuration messages.
// Empty session fields preserve Xray's defaults for the remaining routing inputs.
type routeContext struct {
	routingsession.Context
	outerRuleTag string
	InboundTag   string
	TargetDomain string
	TargetPort   uint32
	TargetIPs    []corenet.IP
	Network      corenet.Network
}

func (c *routeContext) GetInboundTag() string       { return c.InboundTag }
func (c *routeContext) GetTargetDomain() string     { return c.TargetDomain }
func (c *routeContext) GetTargetPort() corenet.Port { return corenet.Port(c.TargetPort) }
func (c *routeContext) GetTargetIPs() []corenet.IP  { return c.TargetIPs }
func (c *routeContext) GetNetwork() corenet.Network { return c.Network }
