package xray

import (
	"strings"
	"testing"
)

func TestCheckNoLocalFiles(t *testing.T) {
	for name, c := range map[string]struct {
		config  string
		bad     string // "" means accepted
		managed []string
	}{
		"plain config":     {`{"inbounds":[{"listen":"127.0.0.1","port":1080}],"outbounds":[{"protocol":"vless","streamSettings":{"security":"tls","tlsSettings":{"serverName":"a.com"}}}]}`, "", nil},
		"abstract socket":  {`{"inbounds":[{"listen":"@masir"}]}`, "", nil},
		"tls key log":      {`{"outbounds":[{"streamSettings":{"tlsSettings":{"masterKeyLog":"/tmp/keys"}}}]}`, "masterKeyLog", nil},
		"reality key log":  {`{"outbounds":[{"streamSettings":{"realitySettings":{"masterKeyLog":"/etc/x"}}}]}`, "masterKeyLog", nil},
		"cert file":        {`{"inbounds":[{"streamSettings":{"tlsSettings":{"certificates":[{"certificateFile":"/etc/ssl/a.pem"}]}}}]}`, "certificateFile", nil},
		"key file":         {`{"inbounds":[{"streamSettings":{"tlsSettings":{"certificates":[{"keyFile":"/etc/ssl/a.key"}]}}}]}`, "keyFile", nil},
		"masquerade dir":   {`{"inbounds":[{"streamSettings":{"masquerade":{"type":"file","dir":"/"}}}]}`, "dir", nil},
		"other casing":     {`{"outbounds":[{"tls":{"MasterKeyLog":"/tmp/k"}}]}`, "MasterKeyLog", nil},
		"socket file":      {`{"inbounds":[{"listen":"/var/run/x.sock"}]}`, "socket file", nil},
		"nested in a list": {`{"a":[{"b":[{"keyfile":"x"}]}]}`, "keyfile", nil},
		"provider env":     {`{"env":{"MASIR_TEST":"1"}}`, "env", nil},
		"provider geodata": {`{"gEoDaTa":{"cron":"@daily","assets":[]}}`, "gEoDaTa", nil},
		"access log":       {`{"log":{"access":"/tmp/access.log"}}`, "access", nil},
		"escaped access":   {`{"\u006cog":{"\u0061ccess":"/tmp/access.log"}}`, "access", nil},
		"unmanaged error":  {`{"log":{"error":"/tmp/other.log"}}`, "error", nil},
		"attacker error":   {`{"log":{"error":"/etc/attacker/xray-error.log"}}`, "error", nil},
		"managed error":    {`{"log":{"error":"/var/run/masir/501/xray-error.log"}}`, "", nil},
		"managed expected": {`{"log":{"error":"/tmp/masir-test/xray-error.log"}}`, "", []string{"/tmp/masir-test/xray-error.log"}},
		"disabled logs":    {`{"log":{"access":"none","error":""}}`, "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			err := CheckNoLocalFiles([]byte(c.config), c.managed...)
			switch {
			case c.bad == "" && err != nil:
				t.Fatalf("refused a harmless config: %v", err)
			case c.bad != "" && (err == nil || !strings.Contains(err.Error(), c.bad)):
				t.Fatalf("err = %v, want one mentioning %q", err, c.bad)
			}
		})
	}
}
