package main

import (
	"bytes"
	"encoding/json"
	"os"
	"runtime"
	"testing"
	"time"
)

func TestServerContextMenuEditsOnlyItsJSON(t *testing.T) {
	for _, page := range []string{"picker", "subscription", "target"} {
		t.Run(page, func(t *testing.T) {
			f := multiSubDaemon()
			raw := `{"remarks":"Pool","outbounds":[{"tag":"node","protocol":"vless","settings":{"address":"example.com"}}],"routing":{"balancers":[{"tag":"pool","selector":["node"]}],"rules":[{"balancerTag":"pool"}]},"observatory":{"subjectSelector":["node"]}}`
			f.sourceConfigJSON = raw
			f.subs[0].Configs[0].OutboundJson = `{"protocol":"freedom"}`
			a := newTestApp(f)
			a.editableServers, a.holdServerEdits = true, true
			switch page {
			case "picker":
				a.open = sectionServers
			case "subscription":
				a.openSubscription("s1")
			case "target":
				a.newRule()
				a.rulePage.expanded = "destination"
			}
			opened := ""
			openFileIn = func(path string) error { opened = path; return nil }
			t.Cleanup(func() {
				openFileIn = openFile
				a.closeServerFiles()
			})
			tt := tester(a)
			tt.Advance(time.Second)
			action := "Use United Kingdom"
			if page == "target" {
				action = "Pin marzban United Kingdom"
			}
			if err := tt.RightClick(action); err != nil {
				t.Fatal(err)
			}
			tt.Advance(time.Second)
			if !a.menu.open || a.menu.config == nil {
				t.Fatal("config menu did not open")
			}
			if err := tt.Click("Edit"); err != nil {
				t.Fatal(err)
			}
			tt.Advance(time.Second)
			if !f.called("config json s1/c1") {
				t.Fatal("did not fetch the selected config")
			}
			if opened == "" {
				t.Fatal("JSON was not opened")
			}
			data, err := os.ReadFile(opened)
			if err != nil {
				t.Fatal(err)
			}
			var compact bytes.Buffer
			if err := json.Compact(&compact, data); err != nil {
				t.Fatal(err)
			}
			if compact.String() != raw || !bytes.Contains(data, []byte("\n  ")) {
				t.Fatalf("unexpected JSON: %s", data)
			}
			info, err := os.Stat(opened)
			if err != nil {
				t.Fatal(err)
			}
			// Windows reports synthesized Unix bits; access is controlled by ACLs.
			if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 { // it holds credentials
				t.Fatalf("permissions: %v", info.Mode())
			}
			if f.called("get config") {
				t.Fatal("asked for the running config")
			}
		})
	}
}
