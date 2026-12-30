package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/rulecheck"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/server"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	xlog "github.com/xtls/xray-core/common/log"
	"google.golang.org/grpc/status"
)

// What `masir apply` asks before it changes anything: would the daemon save this? These run
// the daemon's own checks in the calling process and touch nothing but the geo data.

// OwnServersID is the subscription that holds the person's own servers. It is the same on
// every machine, also while there are none and it isn't listed.
const OwnServersID = subs.LocalID

// CleanName is a subscription's or server's name as the daemon saves it.
func CleanName(name string) string { return subs.CleanText(name) }

// SetupServer is one server of the person's own, as the daemon would save it.
type SetupServer struct {
	Name      string
	ContentID string // equals SubscriptionConfig.content_id of the same server
	JSON      string // Xray JSON that describes this server alone
}

// ReadSetupServer reads text, a share link or Xray JSON, which must describe one server. An
// empty name keeps the server's own. privileged says the daemon runs as root, which accepts
// no server that names files on this machine.
func ReadSetupServer(ctx context.Context, text, name string, privileged bool) (SetupServer, error) {
	quietXray()
	configs, skipped, err := subs.ParseLocal(ctx, []byte(text))
	if err != nil {
		return SetupServer{}, plainError(err)
	}
	if n := len(configs) + skipped; n != 1 {
		return SetupServer{}, fmt.Errorf("it must describe one server, not %d", n)
	}
	c := configs[0]
	if err := server.CheckLocalConfig(c, privileged); err != nil {
		return SetupServer{}, plainError(err)
	}
	if name = subs.CleanText(name); name == "" {
		name = c.Name
	}
	return SetupServer{Name: name, ContentID: c.ContentID(), JSON: string(c.SourceJSON)}, nil
}

// SetupItem is a custom inbound or outbound.
type SetupItem struct {
	Tag    string
	Config json.RawMessage
}

// SetupRule is a routing rule. Target is as in AddRoutingRequest; a pinned server isn't
// looked up here.
type SetupRule struct {
	Name   string
	Match  json.RawMessage
	Target string
}

// SetupProblem is something the daemon would refuse to save.
type SetupProblem struct {
	Kind    string // "inbound", "outbound" or "rule"
	Name    string
	Message string
}

// CheckSetup reports the inbounds, outbounds and rules the daemon would refuse, with the geo
// data in assetDir. A rule that is off is checked too: the daemon only saves rules it can
// build.
func CheckSetup(assetDir string, inbounds, outbounds []SetupItem, rules []SetupRule) []SetupProblem {
	quietXray()
	_ = os.Setenv("XRAY_LOCATION_ASSET", assetDir)
	var (
		problems []SetupProblem
		st       store.State
	)
	add := func(kind, name string, err error) {
		if err != nil {
			problems = append(problems, SetupProblem{kind, name, plainError(err).Error()})
		}
	}
	for _, it := range inbounds {
		add("inbound", it.Tag, st.AddInbound(it.Tag, it.Config))
	}
	for _, it := range outbounds {
		add("outbound", it.Tag, st.AddOutbound(it.Tag, it.Config))
	}
	// The category check first: it says which one is missing, and what may have been meant.
	saved := make([]store.Rule, len(rules))
	for i, r := range rules {
		saved[i] = store.Rule{Tag: r.Name, Match: r.Match}
	}
	missing := map[string]bool{}
	for _, p := range rulecheck.Check(saved, rulecheck.Data{
		GeoIP: filepath.Join(assetDir, "geoip.dat"), GeoSite: filepath.Join(assetDir, "geosite.dat"),
	}) {
		missing[p.Tag] = true
		problems = append(problems, SetupProblem{"rule", p.Tag, p.Message})
	}
	for _, r := range rules {
		if missing[r.Name] {
			continue
		}
		target, err := store.ParseTarget(r.Target)
		if err == nil {
			err = st.AddRule(r.Name, r.Match, target, false)
		}
		add("rule", r.Name, err)
	}
	return problems
}

// plainError drops the class these errors carry for the daemon's callers.
func plainError(err error) error {
	return errors.New(strings.TrimSuffix(status.Convert(err).Message(), ": "+store.ErrInvalid.Error()))
}

// quietXray keeps what Xray logs while it builds something out of the command's output.
func quietXray() { xlog.RegisterHandler(silentLogger{}) }

type silentLogger struct{}

func (silentLogger) Handle(xlog.Message) {}
