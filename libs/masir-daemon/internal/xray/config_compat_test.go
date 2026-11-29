package xray

import (
	"encoding/json"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
)

func TestLegacyOutboundSettingsMatchFlatSettings(t *testing.T) {
	for _, tc := range []struct{ protocol, legacy, flat string }{
		{"vless", `{"vnext":[{"address":"127.0.0.1","port":443,"users":[{"id":"00000000-0000-4000-8000-000000000001","encryption":"none","level":2,"email":"test"}]}]}`, `{"address":"127.0.0.1","port":443,"id":"00000000-0000-4000-8000-000000000001","encryption":"none","level":2,"email":"test"}`},
		{"vmess", `{"vnext":[{"address":"127.0.0.1","port":443,"users":[{"id":"00000000-0000-4000-8000-000000000001","security":"auto","level":2}]}]}`, `{"address":"127.0.0.1","port":443,"id":"00000000-0000-4000-8000-000000000001","security":"auto","level":2}`},
		{"trojan", `{"servers":[{"address":"127.0.0.1","port":443,"password":"secret","level":2}]}`, `{"address":"127.0.0.1","port":443,"password":"secret","level":2}`},
		{"shadowsocks", `{"servers":[{"address":"127.0.0.1","port":443,"method":"aes-256-gcm","password":"secret"}]}`, `{"address":"127.0.0.1","port":443,"method":"aes-256-gcm","password":"secret"}`},
		{"socks", `{"servers":[{"address":"127.0.0.1","port":443,"users":[{"user":"name","pass":"secret","level":2}]}]}`, `{"address":"127.0.0.1","port":443,"user":"name","pass":"secret","level":2}`},
		{"http", `{"headers":{"X-Test":"kept"},"servers":[{"address":"127.0.0.1","port":443,"users":[{"user":"name","pass":"secret"}]}]}`, `{"address":"127.0.0.1","port":443,"user":"name","pass":"secret","headers":{"X-Test":"kept"}}`},
		{"socks", `{"servers":[{"address":"127.0.0.1","port":443}]}`, `{"address":"127.0.0.1","port":443}`},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			outbound := func(settings string) json.RawMessage {
				return json.RawMessage(`{"tag":"proxy","protocol":"` + tc.protocol + `","settings":` + settings + `,"streamSettings":{"network":"tcp"}}`)
			}
			want, err := buildOutbound(outbound(tc.flat))
			if err != nil {
				t.Fatal(err)
			}
			got, err := buildOutbound(outbound(tc.legacy))
			if err != nil {
				t.Fatal(err)
			}
			if !proto.Equal(got, want) {
				t.Fatal("legacy live handler differs from flat settings")
			}
			cfg, err := loadConfig(strings.NewReader(`{"outbounds":[` + string(outbound(tc.legacy)) + `]}`))
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.Outbound) != 1 || !proto.Equal(cfg.Outbound[0], want) {
				t.Fatal("bootstrap/probe handler differs from flat settings")
			}
		})
	}
}

func TestLegacyOutboundSettingsRejectAmbiguousEndpointsAndUsers(t *testing.T) {
	for _, settings := range []string{
		`{"vnext":[]}`, `{"vnext":[null]}`,
		`{"vnext":[{},{}]}`,
		`{"vnext":[{"address":"127.0.0.1","port":443,"users":[]}]}`,
		`{"vnext":[{"address":"127.0.0.1","port":443,"users":[{},{}]}]}`,
	} {
		if err := ValidateOutbound(json.RawMessage(`{"protocol":"vless","settings":` + settings + `}`)); err == nil {
			t.Fatalf("accepted %s", settings)
		}
	}
}

func TestFlatOutboundSettingsTakePrecedenceOverLegacySettings(t *testing.T) {
	if err := ValidateOutbound(json.RawMessage(`{"protocol":"socks","settings":{"address":"127.0.0.1","port":443,"servers":[{},{}]}}`)); err != nil {
		t.Fatal(err)
	}
}
