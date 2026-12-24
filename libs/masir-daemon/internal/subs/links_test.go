package subs

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const linkUser = "11111111-2222-3333-4444-555555555555"

func vmessWith(t *testing.T, body string) string {
	t.Helper()
	return "vmess://" + base64.StdEncoding.EncodeToString([]byte(body))
}

func TestParseLocalLinksKeepsJSON(t *testing.T) {
	links := map[string]string{
		"vless":   "vless://" + linkUser + "@a.test:443?security=tls&type=ws&path=%2Fws&host=cdn.test#%F0%9F%87%A9%F0%9F%87%AA%20One",
		"reality": "vless://" + linkUser + "@1.2.3.4:443?security=reality&flow=xtls-rprx-vision&pbk=7xhH4b_VkliBxGulljcyPOH-bYUA2dl-XAdZAsfhk04&fp=chrome&sni=y.test&sid=6ba85179#R",
		"vmess":   vmessWith(t, `{"v":"2","ps":"VM","add":"b.test","port":"443","id":"`+linkUser+`","aid":"0","scy":"auto","net":"ws","host":"h.test","path":"/p","tls":"tls","sni":"s.test"}`),
		"trojan":  "trojan://pa%40ss@a.test:443?type=grpc&serviceName=svc&sni=a.test#T",
		"ss":      "ss://" + base64.RawURLEncoding.EncodeToString([]byte("aes-256-gcm:pw")) + "@1.2.3.4:8388#S",
		"hy2":     "hysteria2://auth@a.test:443?sni=a.test&obfs=salamander&obfs-password=x&mport=5000-6000#H",
		"ipv6":    "vless://" + linkUser + "@[2001:db8::1]:443?security=tls&sni=a.test#Six",
		"socks":   "socks://dXNlcjpwYXNz@1.2.3.4:1080#SO",
		"wg":      "wireguard://yAnz5TF%2BlXXJte14tji3zlMNq%2Bhd2rYUIgJBgB3fBmk%3D@1.2.3.4:51820?publickey=bmXOC%2BF1FxEMF9dyiK2H5%2F1SUtzH0JuVo51h2wPfgyo%3D&address=172.16.0.2%2F32&mtu=1280&reserved=1%2C2%2C3#W",
	}
	for name, link := range links {
		t.Run(name, func(t *testing.T) {
			got, skipped, err := ParseLocal(t.Context(), []byte(" "+link+"\r\n"))
			if err != nil || skipped != 0 || len(got) != 1 {
				t.Fatalf("%d servers, %d skipped, %v", len(got), skipped, err)
			}
			c := got[0]
			if c.Name == "" || !json.Valid(c.SourceJSON) || strings.Contains(string(c.SourceJSON), `"method":"tcp"`) {
				t.Fatalf("%q kept as %s", c.Name, c.SourceJSON)
			}
			// The JSON alone gives the same server, so it can be edited from here on.
			if again, err := parseEdited(c.SourceJSON); err != nil || again.ContentID() != c.ContentID() {
				t.Fatalf("from its JSON: %v", err)
			}
			shared, err := ShareLink(t.Context(), c)
			if err != nil {
				t.Fatalf("share: %v\n%s", err, c.SourceJSON)
			}
			back, _, err := ParseLocal(t.Context(), []byte(shared))
			if err != nil || back[0].Name != c.Name || back[0].Address != c.Address {
				t.Fatalf("%s gives %+v, %v", shared, back, err)
			}
		})
	}
}

func TestParseLocalLinkLists(t *testing.T) {
	one := "trojan://p@a.test:443?sni=a.test#A"
	two := "trojan://p@b.test:443?sni=b.test#B"
	for name, tc := range map[string]struct {
		in            string
		want, skipped int
		err           string
	}{
		"lines":        {in: "# mine\n" + one + "\n\n" + two + "\n", want: 2},
		"base64":       {in: base64.StdEncoding.EncodeToString([]byte(one + "\n" + two)), want: 2},
		"same twice":   {in: one + "\n" + one, want: 1},
		"some bad":     {in: one + "\ntuic://x\nhello", want: 1, skipped: 2},
		"subscription": {in: "https://a.test/sub/x", err: "this is a subscription link"},
		"unknown":      {in: "tuic://x@y:1", err: "Unsupported link protocol"},
		"words":        {in: "hello there", err: "neither a share link nor Xray JSON"},
		"empty":        {in: "  ", err: "neither a share link nor Xray JSON"},
		"too many":     {in: strings.Repeat(one+"\n", maxSharedLinks+1), err: "can be added at once"},
	} {
		t.Run(name, func(t *testing.T) {
			got, skipped, err := ParseLocal(t.Context(), []byte(tc.in))
			if tc.err != "" {
				if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err != nil || len(got) != tc.want || skipped != tc.skipped {
				t.Fatalf("%d servers, %d skipped, %v", len(got), skipped, err)
			}
		})
	}
}

// Providers write the same server in many shapes. Each must give a link to that server,
// or none.
func TestShareLinkOfProviderJSON(t *testing.T) {
	vnext := func(user, stream string) string {
		return `{"tag":"proxy","protocol":"vless","settings":{"vnext":[{"address":"a.test","port":443,"users":[{"id":"` + linkUser + `","encryption":"none","level":8,"email":"x"` + user + `}]}]},"streamSettings":` + stream + `,"mux":{"enabled":false,"concurrency":-1}}`
	}
	full := func(outbound, extra string) string {
		return `{"remarks":"Full","log":{},"dns":{"servers":["1.1.1.1"]},"inbounds":[],"outbounds":[` + outbound + `,{"tag":"direct","protocol":"freedom"},{"tag":"block","protocol":"blackhole"}` + extra + `]}`
	}
	ws := `{"network":"ws","security":"tls","wsSettings":{"path":"/p?ed=2048","headers":{"Host":"cdn.test"}},"tlsSettings":{"serverName":"s.test","fingerprint":"chrome","alpn":["h2","http/1.1"],"show":false}}`
	for name, tc := range map[string]struct {
		in   string
		want []string // parts of the link
		err  error
	}{
		"ws":           {in: vnext("", ws), want: []string{"@a.test:443?", "type=ws", "host=cdn.test", "path=%2Fp%3Fed%3D2048", "sni=s.test", "fp=chrome", "alpn=h2%2Chttp%2F1.1", "#proxy"}},
		"full config":  {in: full(vnext("", ws), ""), want: []string{"type=ws", "#Full"}},
		"no sni":       {in: vnext("", `{"network":"ws","security":"tls","wsSettings":{"host":"cdn.test"}}`), want: []string{"sni=a.test"}},
		"raw reality":  {in: vnext(`,"flow":"xtls-rprx-vision"`, `{"network":"raw","security":"reality","rawSettings":{"header":{"type":"none"}},"realitySettings":{"serverName":"y.test","fingerprint":"chrome","password":"7xhH4b_VkliBxGulljcyPOH-bYUA2dl-XAdZAsfhk04","shortId":"6ba8"}}`), want: []string{"security=reality", "pbk=7xh", "flow=xtls-rprx-vision"}},
		"xhttp":        {in: vnext("", `{"network":"splithttp","security":"tls","splithttpSettings":{"path":"/x","host":"h.test","mode":"auto","xPaddingBytes":"100-1000"},"tlsSettings":{"serverName":"s.test"}}`), want: []string{"type=xhttp", "xPaddingBytes"}},
		"grpc":         {in: vnext("", `{"network":"grpc","security":"tls","grpcSettings":{"serviceName":"svc","multiMode":true,"idle_timeout":60},"tlsSettings":{"serverName":"s.test"}}`), want: []string{"type=grpc", "serviceName=svc", "mode=multi"}},
		"sockopt":      {in: vnext("", `{"network":"tcp","sockopt":{"tcpNoDelay":true}}`), want: []string{"@a.test:443"}},
		"tcp http":     {in: vnext("", `{"network":"tcp","tcpSettings":{"header":{"type":"http","request":{"version":"1.1","method":"GET","path":["/"],"headers":{"Host":["h.test"]}}}}}`), want: []string{"headerType=http", "host=h.test"}},
		"trojan":       {in: `{"tag":"T","protocol":"trojan","settings":{"servers":[{"address":"a.test","port":443,"password":"p@ss"}]},"streamSettings":{"network":"tcp","security":"tls","tlsSettings":{"serverName":"s.test"}}}`, want: []string{"trojan://p%40ss@a.test:443"}},
		"shadowsocks":  {in: `{"tag":"S","protocol":"shadowsocks","settings":{"servers":[{"address":"1.2.3.4","port":8388,"method":"aes-256-gcm","password":"pw","uot":false}]}}`, want: []string{"ss://", "@1.2.3.4:8388"}},
		"vmess":        {in: `{"tag":"V","protocol":"vmess","settings":{"vnext":[{"address":"a.test","port":443,"users":[{"id":"` + linkUser + `","alterId":0,"security":"auto"}]}]},"streamSettings":{"network":"ws","wsSettings":{"path":"/p"}}}`, want: []string{"vmess://"}},
		"ipv6":         {in: `{"tag":"6","protocol":"vless","settings":{"address":"2001:db8::1","port":443,"id":"` + linkUser + `","encryption":"none"},"streamSettings":{"security":"tls","tlsSettings":{"serverName":"s.test"}}}`, want: []string{"@[2001:db8::1]:443"}},
		"lossy header": {in: vnext("", `{"network":"ws","wsSettings":{"path":"/p","headers":{"X-Key":"secret"}}}`), err: errLinkLoses},
		"fragment":     {in: full(vnext("", `{"network":"tcp","sockopt":{"dialerProxy":"fragment"}}`), `,{"tag":"fragment","protocol":"freedom","settings":{"fragment":{"packets":"tlshello","length":"10-20","interval":"10-20"}}}`), err: errLinkChain},
		"two servers":  {in: full(vnext("", ws), `,{"tag":"second","protocol":"trojan","settings":{"servers":[{"address":"b.test","port":443,"password":"p"}]}}`), err: errLinkSeveral},
		"no such link": {in: `{"tag":"H","protocol":"http","settings":{"servers":[{"address":"a.test","port":80}]}}`, err: ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			configs, _, err := ParseLocal(t.Context(), []byte(tc.in))
			if err != nil || len(configs) != 1 {
				t.Fatalf("%d servers, %v", len(configs), err)
			}
			link, err := ShareLink(t.Context(), configs[0])
			if tc.err != nil {
				if !errors.Is(err, tc.err) {
					t.Fatalf("link = %q, %v", link, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, part := range tc.want {
				if !strings.Contains(link, part) {
					t.Errorf("%s has no %s", link, part)
				}
			}
		})
	}
}

func TestAddedServersComeFirst(t *testing.T) {
	m := newTestManager(t, nil)
	for _, name := range []string{"Old", "New"} {
		configs, _, err := ParseLocal(t.Context(), []byte("["+outboundJSON(name+" 1", "a.test", "")+","+outboundJSON(name+" 2", "b.test", "")+"]"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.AddLocal(configs); err != nil {
			t.Fatal(err)
		}
	}
	s, err := m.Get(LocalID)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range s.Configs {
		names = append(names, c.Name)
	}
	if got := strings.Join(names, ","); got != "New 1,New 2,Old 1,Old 2" {
		t.Fatalf("order = %s", got)
	}
}
