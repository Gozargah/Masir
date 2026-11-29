package xray

import (
	"encoding/json"
	"strings"
	"testing"

	xrayhttp "github.com/xtls/xray-core/proxy/http"
	xraysocks "github.com/xtls/xray-core/proxy/socks"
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

func TestLegacyOutboundSettingsMatchCaseInsensitiveFieldsAndKeepHeaders(t *testing.T) {
	vlessLegacy := json.RawMessage(`{"tag":"proxy","Protocol":"VLESS","Settings":{"Vnext":[{"Address":"127.0.0.1","Port":443,"Users":[{"ID":"00000000-0000-4000-8000-000000000001","Encryption":"none"}]}]},"streamSettings":{"network":"tcp"}}`)
	vlessFlat := json.RawMessage(`{"tag":"proxy","protocol":"vless","settings":{"address":"127.0.0.1","port":443,"id":"00000000-0000-4000-8000-000000000001","encryption":"none"},"streamSettings":{"network":"tcp"}}`)
	want, err := buildOutbound(vlessFlat)
	if err != nil {
		t.Fatal(err)
	}
	got, err := buildOutbound(vlessLegacy)
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(got, want) {
		t.Fatal("case-insensitive VLESS legacy settings differ from flat")
	}
	cfg, err := loadConfig(strings.NewReader(`{"outbounds":[` + string(vlessLegacy) + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Outbound) != 1 || !proto.Equal(cfg.Outbound[0], want) {
		t.Fatal("case-insensitive VLESS loadConfig differs from flat")
	}

	httpLegacy := json.RawMessage(`{"tag":"proxy","protocol":"http","Settings":{"Headers":{"X-Custom-Key":"Kept"},"Servers":[{"Address":"127.0.0.1","Port":8080,"Users":[{"User":"name","Pass":"secret"}]}]}}`)
	normalized, err := NormalizeOutbound(httpLegacy)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(normalized), `"X-Custom-Key":"Kept"`) {
		t.Fatalf("HTTP header key was altered: %s", normalized)
	}
	if strings.Contains(string(normalized), `"Servers"`) || strings.Contains(string(normalized), `"Users"`) {
		t.Fatalf("case-insensitive Servers/Users were not flattened: %s", normalized)
	}
	httpBuilt, err := buildOutbound(httpLegacy)
	if err != nil {
		t.Fatal(err)
	}
	httpNormBuilt, err := buildOutbound(normalized)
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(httpBuilt, httpNormBuilt) {
		t.Fatal("normalized case-insensitive HTTP differs from direct legacy build")
	}
}

func TestLegacyHTTPAndSOCKSEmptyUsernameAccounts(t *testing.T) {
	for _, protoName := range []string{"http", "socks"} {
		t.Run(protoName+"/empty-user-with-pass", func(t *testing.T) {
			legacy := json.RawMessage(`{"tag":"proxy","protocol":"` + protoName + `","settings":{"servers":[{"address":"127.0.0.1","port":8080,"users":[{"user":"","pass":"secret","level":2,"email":"e@test"}]}]}}`)
			normalized, err := NormalizeOutbound(legacy)
			if err != nil {
				t.Fatal(err)
			}
			for _, candidate := range []json.RawMessage{legacy, normalized} {
				built, err := buildOutbound(candidate)
				if err != nil {
					t.Fatal(err)
				}
				cfg, err := loadConfig(strings.NewReader(`{"outbounds":[` + string(candidate) + `]}`))
				if err != nil {
					t.Fatal(err)
				}
				if len(cfg.Outbound) != 1 || !proto.Equal(cfg.Outbound[0], built) {
					t.Fatal("loadConfig differs from buildOutbound")
				}
				inst, err := built.ProxySettings.GetInstance()
				if err != nil {
					t.Fatal(err)
				}
				switch c := inst.(type) {
				case *xrayhttp.ClientConfig:
					if c.Server.GetUser() == nil || c.Server.User.Level != 2 || c.Server.User.Email != "e@test" {
						t.Fatalf("missing HTTP user metadata: %+v", c.Server.GetUser())
					}
					accInst, err := c.Server.User.Account.GetInstance()
					if err != nil {
						t.Fatal(err)
					}
					acc := accInst.(*xrayhttp.Account)
					if acc.Username != "" || acc.Password != "secret" {
						t.Fatalf("HTTP account = %+v, want empty username with secret", acc)
					}
				case *xraysocks.ClientConfig:
					if c.Server.GetUser() == nil || c.Server.User.Level != 2 || c.Server.User.Email != "e@test" {
						t.Fatalf("missing SOCKS user metadata: %+v", c.Server.GetUser())
					}
					accInst, err := c.Server.User.Account.GetInstance()
					if err != nil {
						t.Fatal(err)
					}
					acc := accInst.(*xraysocks.Account)
					if acc.Username != "" || acc.Password != "secret" {
						t.Fatalf("SOCKS account = %+v, want empty username with secret", acc)
					}
				}
			}
		})

		t.Run(protoName+"/absent-users-stays-anonymous", func(t *testing.T) {
			anon := json.RawMessage(`{"tag":"proxy","protocol":"` + protoName + `","settings":{"servers":[{"address":"127.0.0.1","port":8080}]}}`)
			built, err := buildOutbound(anon)
			if err != nil {
				t.Fatal(err)
			}
			inst, err := built.ProxySettings.GetInstance()
			if err != nil {
				t.Fatal(err)
			}
			switch c := inst.(type) {
			case *xrayhttp.ClientConfig:
				if c.Server.GetUser() != nil {
					t.Fatalf("unexpected HTTP user on anonymous outbound: %+v", c.Server.GetUser())
				}
			case *xraysocks.ClientConfig:
				if c.Server.GetUser() != nil {
					t.Fatalf("unexpected SOCKS user on anonymous outbound: %+v", c.Server.GetUser())
				}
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
