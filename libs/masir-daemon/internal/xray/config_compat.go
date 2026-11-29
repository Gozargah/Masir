package xray

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/infra/conf"
	confserial "github.com/xtls/xray-core/infra/conf/serial"
)

// loadConfig keeps stored profiles and libXray share-link output compatible with
// Xray's flat outbound settings. Apply the same conversion to live handlers below.
func loadConfig(reader io.Reader) (*core.Config, error) {
	cfg, err := confserial.DecodeJSONConfig(reader)
	if err != nil {
		return nil, err
	}
	for i := range cfg.OutboundConfigs {
		if err := flattenOutbound(&cfg.OutboundConfigs[i]); err != nil {
			return nil, fmt.Errorf("outbound %q: %w", cfg.OutboundConfigs[i].Tag, err)
		}
	}
	return cfg.Build()
}

// Xray removed vnext/servers in November 2026. Convert only the single endpoint
// and user the previous version accepted; never silently choose among several.
func flattenOutbound(out *conf.OutboundDetourConfig) error {
	var key string
	var userRequired, userOptional bool
	switch strings.ToLower(out.Protocol) {
	case "vless", "vmess":
		key, userRequired = "vnext", true
	case "trojan", "shadowsocks":
		key = "servers"
	case "socks", "http":
		key, userOptional = "servers", true
	default:
		return nil
	}
	if out.Settings == nil {
		return nil
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(*out.Settings, &settings); err != nil {
		return err
	}
	if address := settings["address"]; len(address) > 0 && string(address) != "null" {
		return nil
	}
	raw, ok := settings[key]
	if !ok {
		return nil
	}
	var endpoints []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &endpoints); err != nil {
		return err
	}
	if len(endpoints) != 1 || endpoints[0] == nil {
		return fmt.Errorf("%s settings require exactly one %s endpoint", out.Protocol, key)
	}
	endpoint := endpoints[0]
	if userRequired || userOptional {
		var users []map[string]json.RawMessage
		if err := json.Unmarshal(endpoint["users"], &users); err != nil && len(endpoint["users"]) > 0 {
			return err
		}
		if len(users) > 1 || userRequired && (len(users) != 1 || users[0] == nil) {
			return fmt.Errorf("%s settings require a single user", out.Protocol)
		}
		if len(users) == 1 {
			if strings.ToLower(out.Protocol) == "vless" && len(users[0]["reverse"]) > 0 && string(users[0]["reverse"]) != "null" {
				return fmt.Errorf("VLESS reverse requires flat settings")
			}
			for k, v := range users[0] {
				settings[k] = v
			}
		}
	}
	for k, v := range endpoint {
		if k != "users" {
			settings[k] = v
		}
	}
	delete(settings, key)
	converted, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	convertedRaw := json.RawMessage(converted)
	out.Settings = &convertedRaw
	return nil
}

// NormalizeOutbound preserves the outbound JSON while translating legacy endpoint
// settings for composed configs consumed outside Core (including exported configs).
func NormalizeOutbound(raw json.RawMessage) (json.RawMessage, error) {
	var out conf.OutboundDetourConfig
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if err := flattenOutbound(&out); err != nil {
		return nil, err
	}
	if out.Settings == nil {
		return raw, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	fields["settings"] = *out.Settings
	return json.Marshal(fields)
}
