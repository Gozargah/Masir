package xray

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/xtls/xray-core/common/protocol"
	"github.com/xtls/xray-core/common/serial"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/infra/conf"
	confserial "github.com/xtls/xray-core/infra/conf/serial"
	xrayhttp "github.com/xtls/xray-core/proxy/http"
	xraysocks "github.com/xtls/xray-core/proxy/socks"
)

type outboundAccountCompat struct {
	protocol string
	user     string
	pass     string
	level    uint32
	email    string
}

// loadConfig keeps stored profiles and libXray share-link output compatible with
// Xray's flat outbound settings. Apply the same conversion to live handlers below.
func loadConfig(reader io.Reader) (_ *core.Config, err error) {
	defer recoverXray(&err)
	cfg, err := confserial.DecodeJSONConfig(reader)
	if err != nil {
		return nil, err
	}
	compats := make([]*outboundAccountCompat, len(cfg.OutboundConfigs))
	for i := range cfg.OutboundConfigs {
		compat, _, err := flattenOutbound(&cfg.OutboundConfigs[i])
		if err != nil {
			return nil, fmt.Errorf("outbound %q: %w", cfg.OutboundConfigs[i].Tag, err)
		}
		compats[i] = compat
	}
	built, err := cfg.Build()
	if err != nil {
		return nil, err
	}
	for i, compat := range compats {
		if compat != nil && i < len(built.Outbound) {
			if err := applyAccountCompat(built.Outbound[i], compat); err != nil {
				return nil, fmt.Errorf("outbound %q: %w", cfg.OutboundConfigs[i].Tag, err)
			}
		}
	}
	return built, nil
}

func buildOutboundCompat(out *conf.OutboundDetourConfig) (*core.OutboundHandlerConfig, error) {
	compat, _, err := flattenOutbound(out)
	if err != nil {
		return nil, err
	}
	built, err := out.Build()
	if err != nil {
		return nil, err
	}
	if compat != nil {
		if err := applyAccountCompat(built, compat); err != nil {
			return nil, err
		}
	}
	return built, nil
}

// lookupField resolves a JSON schema field case-insensitively (preferring an exact
// match, matching encoding/json struct decoding) without altering nested map keys
// such as HTTP headers.
func lookupField(m map[string]json.RawMessage, name string) (string, json.RawMessage, bool) {
	if v, ok := m[name]; ok {
		return name, v, true
	}
	for k, v := range m {
		if strings.EqualFold(k, name) {
			return k, v, true
		}
	}
	return "", nil, false
}

// Xray removed vnext/servers in November 2026. Convert only the single endpoint
// and user the previous version accepted; never silently choose among several.
func flattenOutbound(out *conf.OutboundDetourConfig) (*outboundAccountCompat, bool, error) {
	protoName := strings.ToLower(out.Protocol)
	var key string
	var userRequired, userOptional bool
	switch protoName {
	case "vless", "vmess":
		key, userRequired = "vnext", true
	case "trojan", "shadowsocks":
		key = "servers"
	case "socks", "http":
		key, userOptional = "servers", true
	default:
		return nil, false, nil
	}
	if out.Settings == nil {
		return nil, false, nil
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(*out.Settings, &settings); err != nil {
		return nil, false, err
	}
	changed := false
	hasLegacyUser := false
	_, address, hasAddress := lookupField(settings, "address")
	if !hasAddress || len(address) == 0 || string(address) == "null" {
		_, raw, ok := lookupField(settings, key)
		if !ok {
			return nil, false, nil
		}
		var endpoints []map[string]json.RawMessage
		if err := json.Unmarshal(raw, &endpoints); err != nil {
			return nil, false, err
		}
		if len(endpoints) != 1 || endpoints[0] == nil {
			return nil, false, fmt.Errorf("%s settings require exactly one %s endpoint", out.Protocol, key)
		}
		endpoint := endpoints[0]
		if protoName == "http" || protoName == "socks" {
			// The legacy builder reads credentials only from the endpoint's user.
			// Remove every spelling so ignored outer fields cannot supply defaults
			// or override nested fields during case-insensitive struct decoding.
			for k := range settings {
				if strings.EqualFold(k, "user") || strings.EqualFold(k, "pass") ||
					strings.EqualFold(k, "level") || strings.EqualFold(k, "email") {
					delete(settings, k)
				}
			}
		}
		if userRequired || userOptional {
			var users []map[string]json.RawMessage
			if _, usersRaw, hasUsers := lookupField(endpoint, "users"); hasUsers && len(usersRaw) > 0 {
				if err := json.Unmarshal(usersRaw, &users); err != nil {
					return nil, false, err
				}
			}
			if len(users) > 1 || userRequired && (len(users) != 1 || users[0] == nil) {
				return nil, false, fmt.Errorf("%s settings require a single user", out.Protocol)
			}
			if len(users) == 1 {
				hasLegacyUser = true
				if protoName == "vless" {
					if _, rev, ok := lookupField(users[0], "reverse"); ok && len(rev) > 0 && string(rev) != "null" {
						return nil, false, fmt.Errorf("VLESS reverse requires flat settings")
					}
				}
				for k, v := range users[0] {
					settings[k] = v
				}
			}
		}
		for k, v := range endpoint {
			if !strings.EqualFold(k, "users") {
				settings[k] = v
			}
		}
		changed = true
	}
	// Xray refuses the old field even beside the flat ones, which some providers send for
	// older apps.
	for k := range settings {
		if strings.EqualFold(k, key) {
			delete(settings, k)
			changed = true
		}
	}
	if changed {
		converted, err := json.Marshal(settings)
		if err != nil {
			return nil, false, err
		}
		convertedRaw := json.RawMessage(converted)
		out.Settings = &convertedRaw
	}
	if protoName == "http" || protoName == "socks" {
		var creds struct {
			User  string `json:"user"`
			Pass  string `json:"pass"`
			Level uint32 `json:"level"`
			Email string `json:"email"`
		}
		if err := json.Unmarshal(*out.Settings, &creds); err == nil && creds.User == "" && (hasLegacyUser || creds.Pass != "") {
			return &outboundAccountCompat{
				protocol: protoName,
				user:     creds.User,
				pass:     creds.Pass,
				level:    creds.Level,
				email:    creds.Email,
			}, changed, nil
		}
	}
	return nil, changed, nil
}

// applyAccountCompat restores HTTP/SOCKS accounts whose username is empty. Xray's flat
// conf builder creates Server.User only when len(Username) > 0, whereas the prior
// servers[0].users builder created an account (e.g. Basic ":secret") whenever a user entry
// was present.
func applyAccountCompat(built *core.OutboundHandlerConfig, compat *outboundAccountCompat) error {
	if built == nil || built.ProxySettings == nil || compat == nil {
		return nil
	}
	inst, err := built.ProxySettings.GetInstance()
	if err != nil {
		return err
	}
	var account *serial.TypedMessage
	var server **protocol.ServerEndpoint
	switch cfg := inst.(type) {
	case *xrayhttp.ClientConfig:
		server = &cfg.Server
		account = serial.ToTypedMessage(&xrayhttp.Account{Username: compat.user, Password: compat.pass})
	case *xraysocks.ClientConfig:
		server = &cfg.Server
		account = serial.ToTypedMessage(&xraysocks.Account{Username: compat.user, Password: compat.pass})
	default:
		return nil
	}
	if *server == nil || (*server).User != nil {
		return nil
	}
	(*server).User = &protocol.User{
		Level:   compat.level,
		Email:   compat.email,
		Account: account,
	}
	built.ProxySettings = serial.ToTypedMessage(inst)
	return nil
}

// NormalizeOutbound preserves the outbound JSON while translating legacy endpoint
// settings for composed configs consumed outside Core (including exported configs).
// Legacy HTTP/SOCKS outbounds with an empty username and password keep their
// legacy endpoint so later Core loading preserves the explicit empty account.
func NormalizeOutbound(raw json.RawMessage) (json.RawMessage, error) {
	var out conf.OutboundDetourConfig
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	compat, changed, err := flattenOutbound(&out)
	if err != nil {
		return nil, err
	}
	if !changed || (compat != nil && compat.user == "" && compat.pass == "") || out.Settings == nil {
		return raw, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	if settingsKey, _, ok := lookupField(fields, "settings"); ok {
		fields[settingsKey] = *out.Settings
	} else {
		fields["settings"] = *out.Settings
	}
	return json.Marshal(fields)
}
