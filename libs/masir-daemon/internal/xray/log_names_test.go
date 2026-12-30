package xray

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xtls/xray-core/core"

	"github.com/Gozargah/Masir/libs/masir-core/diagnostics"
)

// taggedName is a tag as a person or a provider may write it, with what Xray itself puts
// around tags inside.
const taggedName = "Home: my VPS [2] > zz"

var (
	// tagLike are the values that name an outbound, an inbound or a balancer, by what Xray's
	// code calls them. The tag of a rule is not hidden.
	tagLike  = regexp.MustCompile(`(?i)(tags?|selectors?|candidates?|detours?|balancers?|outbounds?|inbounds?|handlers?)$`)
	tagLists = regexp.MustCompile(`(?i)(tags|selectors?|candidates)$`)
	ruleTag  = regexp.MustCompile(`(?i)ruletag$`)
	fmtVerbs = regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z]`)
)

// Xray's messages are redacted by their wording, so a wording that a newer Xray adds would
// show a server's name. This reads the source of the Xray in this build, makes a line of
// every message that prints a tag, and checks that the name doesn't get through. When it
// fails after an update, cover the message in diagnostics/share.go.
func TestNoXrayMessageShowsATag(t *testing.T) {
	pc := reflect.ValueOf(core.New).Pointer()
	file, _ := runtime.FuncForPC(pc).FileLine(pc)
	root := filepath.Dir(filepath.Dir(file))
	found := map[string]bool{}
	for _, dir := range []string{"app", "common", "core", "infra/conf", "proxy", "transport"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, ".pb.go") {
				return err
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			pkg, _ := filepath.Rel(root, filepath.Dir(path))
			pkg = filepath.ToSlash(pkg)
			ast.Inspect(f, func(n ast.Node) bool {
				if set, ok := n.(*ast.AssignStmt); ok && len(set.Lhs) == 1 {
					// Part of the access log, which teeHandler keeps out of the daemon's log.
					if to, ok := set.Lhs[0].(*ast.SelectorExpr); ok && to.Sel.Name == "Detour" {
						return false
					}
				}
				text, tagged := xrayMessage(n, pkg)
				if tagged {
					found[pkg+": "+text] = true
				}
				return !tagged // a part of a message is none
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for shape := range found {
		for _, tag := range []string{taggedName, "masir-profile/active-0a1b/" + taggedName} {
			for _, cause := range []string{"", " > common/retry: cause"} {
				line := strings.NewReplacer(oneTag, tag, tagList, "[proxy "+tag+"]", counter, "outbound>>>"+tag+">>>traffic>>>uplink").Replace(shape) + cause
				got := diagnostics.RedactToShare(line)
				if strings.Contains(got, "Home") || strings.Contains(got, "VPS") || strings.Contains(got, "zz") {
					t.Errorf("%q\n shows as %q", line, got)
				}
			}
		}
	}
	t.Logf("%d messages with a tag", len(found))
	if len(found) < 20 {
		t.Errorf("found only %d messages with a tag; does the test still read Xray's calls?", len(found))
	}
}

// What stands for a value in a message until a name is put in.
const (
	oneTag  = "\x01"
	tagList = "\x02"
	counter = "\x03" // the name of a counter, which holds a tag
)

// xrayMessage is the text a call or a concatenation makes, and whether it has a tag.
func xrayMessage(n ast.Node, pkg string) (text string, tagged bool) {
	var b strings.Builder
	literal := false
	put := func(e ast.Expr) {
		value := tagValue(e, pkg)
		tagged = tagged || value != ""
		b.WriteString(cmp.Or(value, "7"))
	}
	var add func(e ast.Expr)
	add = func(e ast.Expr) {
		switch e := e.(type) {
		case *ast.BasicLit:
			if s, err := strconv.Unquote(e.Value); err == nil && e.Kind == token.STRING {
				literal = true
				b.WriteString(s)
				return
			}
		case *ast.BinaryExpr:
			if e.Op == token.ADD {
				add(e.X)
				add(e.Y)
				return
			}
		}
		put(e)
	}
	switch n := n.(type) {
	case *ast.BinaryExpr:
		if n.Op == token.ADD {
			add(n)
		}
	case *ast.CallExpr:
		fn, ok := n.Fun.(*ast.SelectorExpr)
		if !ok {
			return "", false
		}
		from, _ := fn.X.(*ast.Ident)
		if from == nil {
			return "", false
		}
		args := n.Args
		switch {
		case from.Name == "fmt" && (fn.Sel.Name == "Errorf" || fn.Sel.Name == "Sprintf") && len(args) > 0:
			format, ok := args[0].(*ast.BasicLit)
			if !ok {
				return "", false
			}
			s, _ := strconv.Unquote(format.Value)
			literal = true
			rest, last := args[1:], 0
			for _, at := range fmtVerbs.FindAllStringIndex(s, -1) {
				b.WriteString(s[last:at[0]])
				if last = at[1]; len(rest) > 0 {
					quote := s[at[1]-1] == 'q'
					if quote {
						b.WriteByte('"')
					}
					put(rest[0])
					if quote {
						b.WriteByte('"')
					}
					rest = rest[1:]
				}
			}
			b.WriteString(s[last:])
		case from.Name == "errors" && strings.HasPrefix(fn.Sel.Name, "Log"):
			skip := 1 // the context
			if strings.HasSuffix(fn.Sel.Name, "Inner") {
				skip = 2 // and the cause
			}
			for _, a := range args[min(skip, len(args)):] {
				add(a)
			}
		case from.Name == "errors" && fn.Sel.Name == "New", from.Name == "serial" && fn.Sel.Name == "Concat":
			for _, a := range args {
				add(a)
			}
		}
	}
	return b.String(), literal && tagged
}

// tagValue is what stands for e in a message if its value is a tag, going by the name of
// what it reads or calls.
func tagValue(e ast.Expr, pkg string) string {
	switch e := e.(type) {
	case *ast.Ident:
		switch {
		case e.Name == "name" && pkg == "app/stats":
			return counter
		case !tagLike.MatchString(e.Name) || ruleTag.MatchString(e.Name):
			return ""
		case tagLists.MatchString(e.Name):
			return tagList
		}
		return oneTag
	case *ast.SelectorExpr:
		return tagValue(e.Sel, "")
	case *ast.IndexExpr:
		return tagValue(e.X, pkg)
	case *ast.CallExpr:
		if fn, ok := e.Fun.(*ast.Ident); ok && fn.Name == "len" {
			return ""
		}
		for _, a := range e.Args {
			if v := tagValue(a, pkg); v != "" {
				return v
			}
		}
		return tagValue(e.Fun, "")
	}
	return ""
}

// The same from an Xray that runs, for the messages that ordinary use brings about.
func TestRunningXrayShowsNoTag(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	t.Cleanup(target.Close)
	for name, tc := range map[string]struct {
		observer string
		want     []string // each is part of a line that names a server
	}{
		"observatory": {
			`"observatory":{"subjectSelector":["Home","Dead"],"probeURL":%q,"probeInterval":"100ms","enableConcurrency":true}`,
			[]string{
				"taking platform initialized detour [Home", "taking detour [Home", "Hit route rule: [work] so taking detour [Home", "non existing outTag: Gone",
				"fallback to [Home", "the outbound Home VPS is alive", "the outbound Dead VPS is dead", "create new counter outbound>>>Home",
			},
		},
		"idle observatory": {`"observatory":{"subjectSelector":["Gone VPS"],"probeURL":%q}`, []string{"no outbound matches subjectSelector"}},
		"burst": {
			`"burstObservatory":{"subjectSelector":["Home","Dead"],"pingConfig":{"destination":%q,"interval":"10s","sampling":1,"timeout":"1s"}}`,
			[]string{"burst: checking Home", "error ping "},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var lines []string
			SetLogSink(func(_, msg string) {
				mu.Lock()
				defer mu.Unlock()
				lines = append(lines, msg)
			})
			t.Cleanup(func() { SetLogSink(nil) })
			port, err := freePort()
			if err != nil {
				t.Fatal(err)
			}
			closed, err := freePort()
			if err != nil {
				t.Fatal(err)
			}
			logPath := filepath.Join(t.TempDir(), "xray-error.log")
			p, err := ParseProfile(fmt.Appendf(nil, `{
				"log":{"loglevel":"debug","error":%q},
				"inbounds":[{"tag":"masir-proxy","listen":"127.0.0.1","port":%d,"protocol":"http"}],
				"outbounds":[
					{"tag":"direct","protocol":"freedom"},
					{"tag":"Home VPS","protocol":"freedom"},
					{"tag":"Dead VPS","protocol":"socks","settings":{"address":"127.0.0.1","port":%d}}
				],
				"routing":{
					"balancers":[
						{"tag":"first","selector":["direct"]},
						{"tag":"none","selector":["Nothing"],"fallbackTag":"Home VPS"}
					],
					"rules":[
						{"ruleTag":"gone","domain":["full:gone.test"],"outboundTag":"Gone VPS"},
						{"ruleTag":"balanced","domain":["full:balanced.test"],"balancerTag":"none"},
						{"ruleTag":"work","ip":["127.0.0.1"],"outboundTag":"Home VPS"}
					]
				},
				%s
			}`, logPath, port, closed, fmt.Sprintf(tc.observer, target.URL)), logPath)
			if err != nil {
				t.Fatal(err)
			}
			startCore(t, p)
			client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{
				Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", port)}), DisableKeepAlives: true,
			}}
			for _, u := range []string{target.URL, "http://gone.test/", "http://balanced.test/"} {
				if res, err := client.Get(u); err == nil {
					res.Body.Close()
				}
			}
			logged := func() []string {
				mu.Lock()
				defer mu.Unlock()
				return slices.Clone(lines)
			}
			missing := func() []string {
				all := strings.Join(logged(), "\n")
				return slices.DeleteFunc(slices.Clone(tc.want), func(w string) bool { return strings.Contains(all, w) })
			}
			for deadline := time.Now().Add(10 * time.Second); len(missing()) > 0; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("Xray never logged %q; it logged\n%s", missing(), strings.Join(logged(), "\n"))
				}
			}
			for _, line := range logged() {
				if got := diagnostics.RedactToShare(line); strings.Contains(got, "VPS") {
					t.Errorf("%q\n shows as %q", line, got)
				}
			}
		})
	}
}
