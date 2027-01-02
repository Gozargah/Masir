package subs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func outboundJSON(tag, host, extra string) string {
	return fmt.Sprintf(`{"tag":%q,"protocol":"trojan","settings":{"servers":[{"address":%q,"port":443,"password":"x"}]},"streamSettings":{"security":"tls"%s}}`, tag, host, extra)
}

func dialVia(tag string) string { return fmt.Sprintf(`,"sockopt":{"dialerProxy":%q}`, tag) }

func addProvider(t *testing.T, m *Manager, body string) *Subscription {
	t.Helper()
	s, err := m.Add(context.Background(), newProvider(t, body).srv.URL, "Provider", 0)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func duplicate(t *testing.T, m *Manager, subID, id string) Config {
	t.Helper()
	c, err := m.Duplicate(subID, id, "")
	if err != nil {
		t.Fatal(err)
	}
	added, err := m.AddLocal([]Config{c})
	if err != nil {
		t.Fatal(err)
	}
	return added[0]
}

// A copy must run what the original runs and describe only itself, whatever shape of
// document the provider delivered it in.
func TestDuplicateStandsAlone(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		pick int
	}{
		"single":       {outboundJSON("A", "a.test", ""), 0},
		"list":         {"[" + outboundJSON("A", "a.test", "") + "," + outboundJSON("B", "b.test", "") + "]", 1},
		"shared":       {`{"note":"hi","outbounds":[` + outboundJSON("A", "a.test", "") + "," + outboundJSON("B", "b.test", "") + "]}", 1},
		"chain":        {`{"outbounds":[` + outboundJSON("A", "a.test", dialVia("B")) + "," + outboundJSON("B", "b.test", "") + "]}", 0},
		"chain, proxy": {`{"outbounds":[` + outboundJSON("A", "a.test", dialVia("proxy")) + "," + outboundJSON("proxy", "b.test", "") + "]}", 0},
		"full config":  {balancedProfile("Pool", "a.test", "b.test"), 0},
	} {
		t.Run(name, func(t *testing.T) {
			m := newTestManager(t, nil)
			s := addProvider(t, m, tc.body)
			orig := s.Configs[tc.pick]
			c := duplicate(t, m, s.ID, orig.ID)

			if c.ID == orig.ID || c.Name != orig.Name+" copy" {
				t.Fatalf("copy = %q %q of %q %q", c.ID, c.Name, orig.ID, orig.Name)
			}
			if c.Address != orig.Address || !sameJSON(c.Outbound, orig.Outbound) {
				t.Fatalf("copy runs %s\noriginal %s", c.Outbound, orig.Outbound)
			}
			if name != "chain, proxy" && c.ContentID() != orig.ContentID() {
				t.Fatal("copy's settings differ from the original's")
			}
			if (c.Profile == nil) != (orig.Profile == nil) || (c.Profile != nil && len(c.Profile.Outbounds) != len(orig.Profile.Outbounds)) {
				t.Fatalf("copy lost the servers it connects through: %+v", c.Profile)
			}
			// The document a person edits yields the same single server.
			if got := sourceName(c.SourceJSON); got != c.Name {
				t.Fatalf("the document says %q, the list %q\n%s", got, c.Name, c.SourceJSON)
			}
			again, err := parseEdited(c.SourceJSON)
			if err != nil || again.ContentID() != c.ContentID() {
				t.Fatalf("source doesn't describe the copy: %v\n%s", err, c.SourceJSON)
			}
		})
	}
}

func TestDuplicateConfigSavedWithoutItsSource(t *testing.T) {
	m := newTestManager(t, nil)
	s := addProvider(t, m, balancedProfile("Pool", "a.test", "b.test"))
	m.mu.Lock()
	old, _ := m.load(s.ID)
	old.Configs[0].SourceJSON, old.Configs[0].SourceRef = nil, ""
	err := m.save(old)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	c := duplicate(t, m, s.ID, s.Configs[0].ID)
	if c.ContentID() != s.Configs[0].ContentID() || len(c.SourceJSON) == 0 {
		t.Fatalf("rebuilt copy differs: %s", c.SourceJSON)
	}
}

func TestCopyNames(t *testing.T) {
	m := newTestManager(t, nil)
	s := addProvider(t, m, outboundJSON("A", "a.test", ""))
	first := duplicate(t, m, s.ID, s.Configs[0].ID)
	second := duplicate(t, m, s.ID, s.Configs[0].ID)
	third := duplicate(t, m, LocalID, second.ID)
	if first.Name != "A copy" || second.Name != "A copy 2" || third.Name != "A copy 3" {
		t.Fatalf("names = %q, %q, %q", first.Name, second.Name, third.Name)
	}
}

func TestParseLocal(t *testing.T) {
	a, b := outboundJSON("A", "a.test", ""), outboundJSON("B", "b.test", "")
	bad := `{"tag":"bad","protocol":"nope"}`
	for name, tc := range map[string]struct {
		in      string
		n, skip int
		err     string
	}{
		"object":      {"\ufeff " + a, 1, 0, ""},
		"list":        {"[" + a + "," + b + "," + bad + "]", 2, 1, ""},
		"outbounds":   {`{"outbounds":[` + a + "," + b + "]}", 2, 0, ""},
		"duplicates":  {"[" + a + "," + a + "]", 1, 0, ""},
		"syntax":      {`{"protocol":`, 0, 0, "the JSON is incomplete"},
		"list syntax": {`[{"protocol":`, 0, 0, "the JSON is incomplete"},
		"bad link":    {"vless://a.test", 0, 1, "missing"},
		"empty":       {" ", 0, 0, "neither a share link nor Xray JSON"},
		"no servers":  {"[]", 0, 0, "no servers"},
		"null":        {"[null]", 0, 1, "no outbounds"},
		"bad":         {bad, 0, 1, "nope"},
	} {
		t.Run(name, func(t *testing.T) {
			got, skipped, err := ParseLocal(t.Context(), []byte(tc.in))
			if tc.err != "" {
				if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil || len(got) != tc.n || skipped != tc.skip {
				t.Fatalf("got %d configs, %d skipped, %v", len(got), skipped, err)
			}
			for _, c := range got {
				if _, err := parseEdited(c.SourceJSON); err != nil {
					t.Fatalf("%s isn't editable: %v", c.Name, err)
				}
			}
		})
	}
}

func TestEditLocal(t *testing.T) {
	m := newTestManager(t, nil)
	s := addProvider(t, m, outboundJSON("A", "a.test", ""))
	c := duplicate(t, m, s.ID, s.Configs[0].ID)
	if _, err := m.saveLatencies(LocalID, []latencyResult{{c.ID, Latency{Ms: 5, TestedAt: time.Now()}}}, map[string]string{c.ID: c.ContentID()}); err != nil {
		t.Fatal(err)
	}
	edit := func(name *string, raw, expected string) (Config, error) {
		t.Helper()
		var body []byte
		if raw != "" {
			body = []byte(raw)
		}
		prev, next, err := m.Edit(LocalID, c.ID, name, body, expected)
		if err != nil {
			return Config{}, err
		}
		if err := m.Replace(LocalID, prev, next); err != nil {
			t.Fatal(err)
		}
		return next, nil
	}

	// Reformatting changes nothing that was measured, nor the copy's own name.
	got, err := edit(nil, outboundJSON("A copy", "a.test", "")+"\n", c.ContentID())
	if err != nil || got.ID != c.ID || got.Name != "A copy" || got.Latency == nil {
		t.Fatalf("same settings: %+v, %v", got, err)
	}
	got, err = edit(nil, outboundJSON("A copy", "b.test", ""), c.ContentID())
	if err != nil || got.ID != c.ID || got.Name != "A copy" || got.Address != "b.test" || got.Latency != nil {
		t.Fatalf("new address: %+v, %v", got, err)
	}
	if _, err := edit(nil, outboundJSON("A", "c.test", ""), c.ContentID()); !errors.Is(err, ErrChanged) {
		t.Fatalf("stale edit: %v", err)
	}
	if got, err = edit(nil, outboundJSON("Mine", "b.test", ""), ""); err != nil || got.Name != "Mine" {
		t.Fatalf("name edited in the document: %q, %v", got.Name, err)
	}
	rename := " Home "
	if got, err = edit(&rename, "", ""); err != nil || got.Name != "Home" || got.Address != "b.test" {
		t.Fatalf("rename: %+v, %v", got, err)
	}
	if sourceName(got.SourceJSON) != "Home" {
		t.Fatalf("the document kept its old name: %s", got.SourceJSON)
	}
	blank := " "
	for what, try := range map[string]func() error{
		"blank name": func() error { _, err := edit(&blank, "", ""); return err },
		"syntax":     func() error { _, err := edit(nil, "{", ""); return err },
		"list":       func() error { _, err := edit(nil, "["+outboundJSON("A", "a.test", "")+"]", ""); return err },
		"two servers": func() error {
			_, err := edit(nil, `{"outbounds":[`+outboundJSON("A", "a.test", "")+","+outboundJSON("B", "b.test", "")+"]}", "")
			return err
		},
	} {
		if err := try(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if now, _ := m.Config(LocalID, c.ID); now.Name != "Home" || now.Address != "b.test" {
		t.Fatalf("a refused edit changed the server: %+v", now)
	}
}

func TestLocalListIsNeverRefreshed(t *testing.T) {
	ctx := context.Background()
	m := newTestManager(t, nil)
	s := addProvider(t, m, outboundJSON("A", "a.test", ""))
	c := duplicate(t, m, s.ID, s.Configs[0].ID)
	m.now = func() time.Time { return time.Now().Add(1000 * time.Hour) }
	m.refreshDue(ctx)
	local, err := m.Get(LocalID)
	if err != nil || local.LastError != "" || !local.CheckedAt.IsZero() || len(local.Configs) != 1 {
		t.Fatalf("local list after a refresh: %+v, %v", local, err)
	}
	if _, err := m.Update(ctx, LocalID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("update: %v", err)
	}
	u := "https://example.com/sub"
	if _, err := m.Alter(ctx, LocalID, nil, &u, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("alter: %v", err)
	}

	// Deleting one never hands its rules to a namesake, and the last one takes the file.
	other := duplicate(t, m, s.ID, s.Configs[0].ID)
	if _, err := m.RemoveConfig(ctx, LocalID, c.ID); err != nil {
		t.Fatal(err)
	}
	if got, ok := m.Find(LocalID, c.ID, other.Name); ok {
		t.Fatalf("a deleted server resolved to %+v", got)
	}
	if _, err := m.RemoveConfig(ctx, LocalID, other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.path(LocalID)); !os.IsNotExist(err) {
		t.Fatalf("empty list left a file: %v", err)
	}
	if _, err := m.RemoveConfig(ctx, LocalID, other.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestUnreadableLocalListIsNotReplaced(t *testing.T) {
	m := newTestManager(t, nil)
	if err := os.WriteFile(m.path(LocalID), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	configs, _, err := ParseLocal(t.Context(), []byte(outboundJSON("A", "a.test", "")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.AddLocal(configs); err == nil {
		t.Fatal("adding to an unreadable list succeeded")
	}
	if raw, _ := os.ReadFile(m.path(LocalID)); string(raw) != "{broken" {
		t.Fatalf("the list was overwritten: %s", raw)
	}
}

func TestLocalServersSurviveARestart(t *testing.T) {
	m := newTestManager(t, nil)
	s := addProvider(t, m, `{"note":"hi","outbounds":[`+outboundJSON("A", "a.test", "")+","+outboundJSON("B", "b.test", "")+"]}")
	c := duplicate(t, m, s.ID, s.Configs[1].ID)
	fresh, err := NewManager(m.dir, m.activePath, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := fresh.Config(LocalID, c.ID)
	if err != nil || got.ContentID() != c.ContentID() || !json.Valid(got.SourceJSON) || !sameJSON(got.SourceJSON, c.SourceJSON) {
		t.Fatalf("reloaded %+v, %v", got, err)
	}
}

func TestInvalidJSONSaysWhatToFix(t *testing.T) {
	for in, want := range map[string]string{
		"{tag: 1}":                      "the JSON has a mistake: a name in double quotes was expected, not t",
		"{\n  \"a\": 1,\n}":             "on line 3: there is an extra comma, or a missing value, before }",
		"{\n\"a\": 1\n\"b\": 2}":        `on line 3: a comma or a closing bracket is missing before "`,
		"{\"a\" 1}":                     "a colon is missing after a name",
		"{\"a\": tls}":                  "",
		"{\"a\": x}":                    "a value was expected, not x",
		"{\n// note\n\"a\": 1}":         "on line 2: comments aren't allowed",
		"{\"a\": 1} }":                  "extra text after the end",
		"{\"a\": \"x\ny\"}":             "on line 1: a text has a line break",
		"{\"a\": [1, 2":                 "a closing quote or bracket is missing at the end",
		"{\"a\": \"\xd8\xb3\", \u0633}": "a name in double quotes was expected, not \u0633",
	} {
		_, err := parseEdited([]byte(in))
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "looking for") {
			t.Errorf("%q: %v, want %q", in, err, want)
		}
	}
}

func TestStandaloneKeepsTheImportWarning(t *testing.T) {
	cs, _, err := ParseLocal(t.Context(), []byte(`{"protocol":"trojan","settings":{"address":"1.2.3.4","port":443,"password":"p"},"streamSettings":{"security":"tls"}}`))
	if err != nil {
		t.Fatal(err)
	}
	c := cs[0]
	c.SourceJSON, c.Warning = nil, checksCertificate
	if got, err := standalone(c); err != nil || got.Warning != checksCertificate {
		t.Fatalf("warning %q, err %v", got.Warning, err)
	}
}

func TestParseLocalCountsServersInsideADocument(t *testing.T) {
	good := `{"tag":"good","protocol":"trojan","settings":{"address":"one.test","port":443,"password":"p"}}`
	chained := `{"tag":"bad","protocol":"trojan","settings":{"address":"two.test","port":443,"password":"p"},"streamSettings":{"sockopt":{"dialerProxy":"gone"}}}`
	cs, skipped, err := ParseLocal(t.Context(), []byte(`{"outbounds":[`+good+`,`+chained+`]}`))
	if err != nil || len(cs) != 1 || skipped != 1 {
		t.Fatalf("%d servers, %d skipped, err %v", len(cs), skipped, err)
	}
	if _, skipped, err = ParseLocal(t.Context(), []byte(`{"outbounds":[`+chained+`]}`)); err == nil || skipped != 1 {
		t.Fatalf("%d skipped, err %v", skipped, err)
	}
}

// Naming a server changes its name in the document and nothing else the person wrote.
func TestNameIsWrittenIntoTheDocument(t *testing.T) {
	out := func(tag string) string { return outboundJSON(tag, "a.test", "") }
	for name, tc := range map[string]struct{ doc, want string }{
		"outbound":      {out("A"), out("New \"x\"")},
		"full config":   {`{"log": {"loglevel":"error"},` + "\n" + ` "remarks" : "A", "outbounds": [` + out("a") + `]}`, `{"log": {"loglevel":"error"},` + "\n" + ` "remarks" : "New \"x\"", "outbounds": [` + out("a") + `]}`},
		"other case":    {`{"Remarks":"A","outbounds":[` + out("a") + `]}`, `{"Remarks":"New \"x\"","outbounds":[` + out("a") + `]}`},
		"no remarks":    {`{"log":{},"outbounds":[` + out("a") + `]}`, `{"remarks":"New \"x\"","log":{},"outbounds":[` + out("a") + `]}`},
		"with metadata": {`{"note":"mine","outbounds":[` + out("a") + `]}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			c, err := parseEdited([]byte(tc.doc))
			if err != nil {
				t.Fatal(err)
			}
			id := c.ContentID()
			c.Name = `New "x"`
			c = withSourceName(c)
			if sourceName(c.SourceJSON) != c.Name || c.ContentID() != id {
				t.Fatalf("named %q: %s", sourceName(c.SourceJSON), c.SourceJSON)
			}
			if again, err := parseEdited(c.SourceJSON); err != nil || again.ContentID() != id {
				t.Fatalf("the document describes another server: %v\n%s", err, c.SourceJSON)
			}
			if tc.want != "" && string(c.SourceJSON) != tc.want {
				t.Fatalf("document\n%s\nwant\n%s", c.SourceJSON, tc.want)
			}
			if strings.Contains(tc.doc, "note") && !strings.Contains(string(c.SourceJSON), `"note":"mine"`) {
				t.Fatalf("lost what the person wrote: %s", c.SourceJSON)
			}
		})
	}
}

// Editing the name in either place changes both.
func TestLocalNameAlwaysMatchesTheDocument(t *testing.T) {
	m := newTestManager(t, nil)
	c, err := parseEdited([]byte(balancedProfile("Pool", "a.test", "b.test")))
	if err != nil {
		t.Fatal(err)
	}
	c.Name = "Pool copy"
	added, err := m.AddLocal([]Config{c})
	if err != nil {
		t.Fatal(err)
	}
	c = added[0]
	check := func(want string) {
		t.Helper()
		got, err := m.Config(LocalID, c.ID)
		if err != nil || got.Name != want || sourceName(got.SourceJSON) != want || got.ContentID() != c.ContentID() {
			t.Fatalf("name %q, document %q, want %q (%v)", got.Name, sourceName(got.SourceJSON), want, err)
		}
	}
	check("Pool copy")
	edit := func(name *string, doc string) {
		t.Helper()
		var raw []byte
		if doc != "" {
			raw = []byte(doc)
		}
		prev, next, err := m.Edit(LocalID, c.ID, name, raw, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Replace(LocalID, prev, next); err != nil {
			t.Fatal(err)
		}
	}
	doc := balancedProfile("Pool", "a.test", "b.test")
	edit(nil, doc)
	check("Pool")
	name := "Home"
	edit(&name, "")
	check("Home")
	edit(nil, strings.Replace(doc, `"remarks":"Pool",`, "", 1)) // without remarks, the main outbound's tag names it
	check("proxy-a")
}
