package main

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// localDaemon keeps a person's own servers beside multiSubDaemon's subscriptions.
type localDaemon struct {
	*fakeDaemon
	alterErr error
	link     string
	imported *pb.ImportLocalConfigsResponse
	altered  []*pb.AlterLocalConfigRequest
	edited   []*pb.AlterConfigRequest
	older    bool // than AlterConfig

	removeErr error
}

func (d *localDaemon) ListSubscriptions(ctx context.Context, r *pb.ListSubscriptionsRequest, o ...grpc.CallOption) (*pb.ListSubscriptionsResponse, error) {
	res, err := d.fakeDaemon.ListSubscriptions(ctx, r, o...)
	res.SupportsLocalConfigs, res.SupportsEditingConfigs = true, !d.older
	return res, err
}

func (d *localDaemon) add(name string) *pb.SubscriptionConfig {
	c := &pb.SubscriptionConfig{Id: "own" + name, Name: name, Protocol: "vless", ContentId: "v1"}
	if len(d.configs["local"]) == 0 {
		d.subs = append(d.subs, &pb.Subscription{Id: "local", Name: "My Servers", Local: true})
	}
	d.configs["local"] = append(d.configs["local"], c)
	return c
}

func (d *localDaemon) DuplicateConfig(_ context.Context, r *pb.DuplicateConfigRequest, _ ...grpc.CallOption) (*pb.DuplicateConfigResponse, error) {
	d.log("duplicate " + r.SubscriptionId + "/" + r.ConfigId)
	return &pb.DuplicateConfigResponse{SubscriptionId: "local", Config: d.add("Copy")}, nil
}

func (d *localDaemon) AlterLocalConfig(_ context.Context, r *pb.AlterLocalConfigRequest, _ ...grpc.CallOption) (*pb.AlterLocalConfigResponse, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.altered = append(d.altered, r)
	if d.alterErr != nil {
		return nil, d.alterErr
	}
	for _, c := range d.configs["local"] {
		if c.Id == r.ConfigId {
			if r.Name != nil {
				c.Name = *r.Name
			}
			if r.Json != nil {
				c.ContentId += "+"
			}
			return &pb.AlterLocalConfigResponse{Config: c}, nil
		}
	}
	return nil, status.Error(codes.NotFound, "gone")
}

func (d *localDaemon) AlterConfig(_ context.Context, r *pb.AlterConfigRequest, _ ...grpc.CallOption) (*pb.AlterConfigResponse, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.edited = append(d.edited, r)
	if d.alterErr != nil {
		return nil, d.alterErr
	}
	c := d.edit(r.SubscriptionId, r.ConfigId, "Edited")
	if c == nil {
		return nil, status.Error(codes.NotFound, "gone")
	}
	return &pb.AlterConfigResponse{Config: c}, nil
}

// edit gives a provider's server an edited version, as the daemon does at the first save.
func (d *localDaemon) edit(sub, id, name string) *pb.SubscriptionConfig {
	configs := slices.Clone(d.configs[sub])
	i := slices.IndexFunc(configs, func(c *pb.SubscriptionConfig) bool { return c.Id == id })
	if i < 0 {
		return nil
	}
	theirs := configs[i]
	c := proto.Clone(theirs).(*pb.SubscriptionConfig)
	c.Name, c.ContentId, c.EditedFrom = name, c.ContentId+"+", cmp.Or(c.EditedFrom, id+"-theirs")
	configs[i] = c
	if theirs.EditedFrom == "" {
		theirs = proto.Clone(theirs).(*pb.SubscriptionConfig)
		theirs.Id = c.EditedFrom
		configs = slices.Insert(configs, i+1, theirs)
	}
	d.configs[sub] = configs
	return c
}

func (d *localDaemon) RemoveConfig(_ context.Context, r *pb.RemoveConfigRequest, _ ...grpc.CallOption) (*pb.RemoveConfigResponse, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "delete "+r.SubscriptionId+"/"+r.ConfigId)
	if d.removeErr != nil {
		return nil, d.removeErr
	}
	configs := slices.Clone(d.configs[r.SubscriptionId])
	i := slices.IndexFunc(configs, func(c *pb.SubscriptionConfig) bool { return c.Id == r.ConfigId && c.EditedFrom != "" })
	theirs := proto.Clone(configs[i+1]).(*pb.SubscriptionConfig)
	theirs.Id = r.ConfigId
	d.configs[r.SubscriptionId] = slices.Replace(configs, i, i+2, theirs)
	return &pb.RemoveConfigResponse{}, nil
}

func (d *localDaemon) RemoveLocalConfig(_ context.Context, r *pb.RemoveLocalConfigRequest, _ ...grpc.CallOption) (*pb.RemoveLocalConfigResponse, error) {
	d.log("delete " + r.ConfigId)
	d.configs["local"] = nil
	d.subs = d.subs[:len(d.subs)-1]
	return &pb.RemoveLocalConfigResponse{}, nil
}

func (d *localDaemon) ImportLocalConfigs(_ context.Context, r *pb.ImportLocalConfigsRequest, _ ...grpc.CallOption) (*pb.ImportLocalConfigsResponse, error) {
	d.log("import " + r.Text)
	if d.imported == nil {
		return nil, status.Error(codes.InvalidArgument, "the JSON is incomplete: a closing quote or bracket is missing at the end: invalid argument")
	}
	return d.imported, nil
}

func (d *localDaemon) GetConfigShareLink(_ context.Context, r *pb.GetConfigShareLinkRequest, _ ...grpc.CallOption) (*pb.GetConfigShareLinkResponse, error) {
	if d.link == "" {
		return nil, status.Error(codes.InvalidArgument, "it combines several servers, and a share link holds only one: invalid argument")
	}
	return &pb.GetConfigShareLinkResponse{Link: d.link + r.ConfigId}, nil
}

func newLocalApp(t *testing.T, own ...string) (*app, *localDaemon, *string) {
	t.Helper()
	d := &localDaemon{fakeDaemon: multiSubDaemon()}
	d.sourceConfigJSON = `{"tag":"Copy","protocol":"vless"}`
	for _, name := range own {
		d.add(name)
	}
	a := newTestApp(d.fakeDaemon)
	a.d = d
	a.holdServerEdits = true
	a.refreshLists()
	a.open = sectionServers
	a.refreshUI()
	opened := new(string)
	openFileIn = func(path string) error { *opened = path; return nil }
	t.Cleanup(func() { a.closeServerFiles(); openFileIn = openFile })
	return a, d, opened
}

func openServerMenu(t *testing.T, a *app, row string) interface {
	Click(string) error
	HasText(string) bool
	Advance(time.Duration)
} {
	t.Helper()
	tt := tester(a)
	tt.Advance(time.Second)
	if err := tt.RightClick("Use " + row); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	return tt
}

func TestDuplicateThenEditSavesEveryChange(t *testing.T) {
	a, d, opened := newLocalApp(t)
	tt := openServerMenu(t, a, "United Kingdom")
	if err := tt.Click("Copy to My Servers"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	key := serverKey{"local", "ownCopy"}
	if *opened != "" || len(a.serverEdits) != 0 {
		t.Fatal("duplicating opened the editor")
	}
	tt = openServerMenu(t, a, "Copy")
	if err := tt.Click("Edit"); err != nil {
		t.Fatal(err)
	}
	e := a.serverEdits[key]
	if !d.called("duplicate s1/c1") || e == nil || *opened != e.path {
		t.Fatalf("edit = %+v, opened %q", e, *opened)
	}
	if a.subscriptions.subscriptions[0].Id != "local" {
		t.Fatal("My Servers isn't the first group")
	}
	if _, ok := e.next(); ok {
		t.Fatal("the untouched document counted as a save")
	}

	save := func(text string) {
		t.Helper()
		if err := os.WriteFile(e.path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok := e.next(); ok {
			t.Fatal("a file seen once was taken as complete")
		}
		raw, ok := e.next()
		if !ok {
			t.Fatal("the save was missed")
		}
		a.saveServerEdit(context.Background(), e, raw)
	}
	save(`{"a":1}`)
	save(`{"a":22}`)
	if len(d.altered) != 2 || d.altered[0].ExpectedContentId != "v1" || d.altered[1].ExpectedContentId != "v1+" || d.altered[1].GetJson() != `{"a":22}` {
		t.Fatalf("saves = %v", d.altered)
	}

	// A refused save says why, in the system's notification while the panel is hidden.
	var told string
	showTrayNotification = func(s string) { told = s }
	a.panelHidden = func() bool { return true }
	d.alterErr = status.Error(codes.InvalidArgument, "unknown transport protocol: nope: invalid argument")
	save(`{"a":333}`)
	if !strings.Contains(told, "Unknown transport protocol: nope.") || !strings.Contains(told, "still in use") {
		t.Fatalf("notification = %q", told)
	}
	// Opening it again returns to that same file, so the fix isn't started over.
	*opened = ""
	a.editServer(key)
	if *opened != e.path || a.serverEdits[key] != e {
		t.Fatalf("reopened %q, want %q", *opened, e.path)
	}

	// When the daemon couldn't be reached, saving the same text again sends it again.
	d.alterErr = status.Error(codes.Unavailable, "gone")
	save(`{"a":4}`)
	if _, ok := e.next(); ok {
		t.Fatal("a failed save was sent again without being saved")
	}
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(e.path, later, later); err != nil {
		t.Fatal(err)
	}
	_, first := e.next()
	raw, second := e.next()
	if first || !second || string(raw) != `{"a":4}` {
		t.Fatalf("saving again was ignored: %q", raw)
	}

	d.alterErr = status.Error(codes.Aborted, "changed")
	save(`{"a":4444}`)
	if a.serverEdits[key] != nil {
		t.Fatal("still following a document that conflicts")
	}
	if _, err := os.Stat(e.path); err != nil {
		t.Fatal("the person's unsaved work was deleted")
	}
	a.closeServerFiles()
	if _, err := os.Stat(e.path); !os.IsNotExist(err) {
		t.Fatal("a document with credentials outlived the app")
	}
}

func TestServerMenus(t *testing.T) {
	all := []string{"Test Latency", "Add to Favourites", "Edit", "Copy to My Servers", "Duplicate", "Copy Share Link", "Delete", "Edit JSON", "Open JSON", "Rename"}
	for _, tc := range []struct {
		name, row string
		old       bool // a daemon without My Servers
		want      string
	}{
		{"own", "Mine", false, "Test Latency, Add to Favourites, Edit, Duplicate, Copy Share Link, Delete"},
		{"a provider's", "United Kingdom", false, "Test Latency, Add to Favourites, Edit, Copy to My Servers, Copy Share Link"},
		{"a provider's, edited", "My London", false, "Test Latency, Add to Favourites, Edit, Copy to My Servers, Copy Share Link, Delete"},
		{"a provider's, with an old daemon", "United Kingdom", true, "Test Latency, Add to Favourites, Edit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, d, _ := newLocalApp(t, "Mine")
			if tc.row == "My London" {
				d.edit("s1", "c1", tc.row)
				a.refreshLists()
			}
			if tc.old {
				a = newTestApp(multiSubDaemon())
				a.open = sectionServers
				a.refreshUI()
			}
			tt := openServerMenu(t, a, tc.row)
			var has []string
			for _, item := range all {
				if tt.HasText(item) {
					has = append(has, item)
				}
			}
			if got := strings.Join(has, ", "); got != tc.want {
				t.Fatalf("menu: %s\nwant: %s", got, tc.want)
			}
		})
	}
}

func TestEditingAProvidersServer(t *testing.T) {
	a, d, opened := newLocalApp(t, "Mine")
	key := serverKey{"s1", "c1"}
	a.toggleFavourite(key)
	if err := openServerMenu(t, a, "United Kingdom").Click("Edit"); err != nil {
		t.Fatal(err)
	}
	e := a.serverEdits[key]
	if e == nil || *opened != e.path || !d.called("config json s1/c1") {
		t.Fatalf("edit = %+v, opened %q", e, *opened)
	}
	if fi, err := os.Stat(e.path); err != nil || fi.Mode().Perm()&0o200 == 0 {
		t.Fatalf("the document can't be saved: %v, %v", fi, err)
	}
	from := e.content()
	a.saveServerEdit(context.Background(), e, []byte(`{"a":1}`))
	if len(d.altered) != 0 || len(d.edited) != 1 {
		t.Fatalf("altered %v, edited %v", d.altered, d.edited)
	}
	if r := d.edited[0]; r.SubscriptionId != "s1" || r.ConfigId != "c1" || r.Json != `{"a":1}` || r.ExpectedContentId != from {
		t.Fatalf("request = %v", r)
	}
	if got := a.subscriptions.byKey[key].cfg.GetName(); got != "Edited" || !a.isFavourite(key) || e.content() != from+"+" {
		t.Fatalf("listed as %q, favourite %v, content %q", got, a.isFavourite(key), e.content())
	}

	// The provider's own version is right under it, and only the person's is marked.
	if got := rowNames(a, "s1"); got != "Edited*, United Kingdom, England" {
		t.Fatalf("listed: %s", got)
	}

	for _, tc := range []struct {
		err     error
		want    string
		follows bool
	}{
		{status.Error(codes.InvalidArgument, "the JSON is incomplete: invalid argument"), "The JSON is incomplete. The last working version is still in use.", true},
		{status.Error(codes.Aborted, "changed"), "or its provider changed it. Choose Edit again", false},
		{status.Error(codes.NotFound, "gone"), "Its subscription doesn't have it any more.", false},
	} {
		a.editServer(key)
		e := a.serverEdits[key]
		a.notices, d.alterErr = nil, tc.err
		a.saveServerEdit(context.Background(), e, []byte(`{"a":2}`))
		if len(a.notices) != 1 || !strings.Contains(a.notices[0], tc.want) || !strings.Contains(a.notices[0], `Couldn't save "Edited"`) {
			t.Errorf("notices = %q, want %q", a.notices, tc.want)
		}
		if follows := a.serverEdits[key] != nil; follows != tc.follows {
			t.Errorf("%v: still followed = %v", tc.err, follows)
		}
	}
}

// rowNames are a subscription's servers as they are listed, an edited one with a star.
func rowNames(a *app, sub string) string {
	var names []string
	for _, s := range a.subscriptions.servers {
		if s.key.sub != sub {
			continue
		}
		name := s.cfg.GetName()
		if s.cfg.GetEditedFrom() != "" {
			name += "*"
		}
		names = append(names, name)
	}
	return strings.Join(names, ", ")
}

// An edit that changes nothing a row's text says still marks the row.
func TestEditedServersAreMarked(t *testing.T) {
	a, d, _ := newLocalApp(t)
	tt := tester(a)
	tt.Advance(time.Second)
	if tt.HasText("Edited") {
		t.Fatal("marked before any edit")
	}
	d.edit("s1", "c2", "England")
	rev := a.serverRowsRev
	a.refreshLists()
	tt.Advance(time.Second)
	if !tt.HasText("Edited") || a.serverRowsRev == rev {
		t.Fatal("the edited server isn't marked")
	}
}

func TestDeletingAnEditLeavesTheProvidersServer(t *testing.T) {
	a, d, _ := newLocalApp(t, "Mine")
	d.edit("s1", "c1", "My London")
	a.refreshLists()
	a.toggleFavourite(serverKey{"s1", "c1"})
	a.editServer(serverKey{"s1", "c1"})
	deleteIt := func() {
		t.Helper()
		tt := openServerMenu(t, a, "My London")
		if err := tt.Click("Delete"); err != nil {
			t.Fatal(err)
		}
		tt.Advance(time.Second)
		if d.called("delete s1/c1") {
			t.Fatal("deleted without confirming")
		}
		if err := tt.Click("Confirm Delete"); err != nil {
			t.Fatal(err)
		}
	}
	d.removeErr = status.Error(codes.Unavailable, "gone")
	deleteIt()
	if got := rowNames(a, "s1"); got != "My London*, United Kingdom, England" || len(a.notices) != 1 || a.serverEdits[serverKey{"s1", "c1"}] == nil {
		t.Fatalf("after a refusal: %s, notices %q", got, a.notices)
	}
	d.calls, d.removeErr = nil, nil
	deleteIt()
	if got := rowNames(a, "s1"); got != "United Kingdom, England" || !a.isLocal("local") {
		t.Fatalf("listed: %s", got)
	}
	// What the person chose for the server now holds for the provider's version.
	if !a.isFavourite(serverKey{"s1", "c1"}) || len(a.serverEdits) != 0 {
		t.Fatalf("favourite %v, still editing %v", a.isFavourite(serverKey{"s1", "c1"}), a.serverEdits)
	}
}

// The app can be newer than the service. It says so before the person has typed anything.
func TestAnOlderServiceCantEditAProvidersServer(t *testing.T) {
	d := &localDaemon{fakeDaemon: multiSubDaemon(), older: true}
	d.sourceConfigJSON = `{"tag":"Mine","protocol":"vless"}`
	d.add("Mine")
	a := newTestApp(d.fakeDaemon)
	a.d, a.holdServerEdits = d, true
	a.refreshLists()
	var opened string
	openFileIn = func(path string) error { opened = path; return nil }
	t.Cleanup(func() { a.closeServerFiles(); openFileIn = openFile })
	a.editServer(serverKey{"s1", "c1"})
	if opened != "" || len(a.notices) != 1 || !strings.Contains(a.notices[0], "older than this app") || !strings.Contains(a.notices[0], "copy the server to My Servers") {
		t.Fatalf("opened %q, notices %q", opened, a.notices)
	}
	a.editServer(serverKey{"local", "ownMine"})
	if opened == "" || len(a.notices) != 1 {
		t.Fatalf("an own server isn't edited as before: notices %q", a.notices)
	}
	// One without My Servers has nothing to copy to.
	a.localServers, a.notices = false, nil
	a.editServer(serverKey{"s1", "c1"})
	if len(a.notices) != 1 || strings.Contains(a.notices[0], "My Servers") {
		t.Fatalf("notices %q", a.notices)
	}
}

func TestServerEditFollowsARealFile(t *testing.T) {
	old := serverEditPoll
	serverEditPoll = 5 * time.Millisecond
	t.Cleanup(func() { serverEditPoll = old })
	a, d, _ := newLocalApp(t, "Mine")
	a.editServer(serverKey{"local", "ownMine"})
	e := a.serverEdits[serverKey{"local", "ownMine"}]
	a.holdServerEdits = false
	posted := make(chan func(), 8)
	a.post = func(fn func()) { posted <- fn }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.watchServerEdit(ctx, e)
	// Many editors save by writing a new file over the old one.
	next := filepath.Join(t.TempDir(), "next")
	if err := os.WriteFile(next, []byte(`{"b":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, e.path); err != nil {
		t.Skip("temp directories are on different volumes")
	}
	select {
	case <-posted:
	case <-time.After(10 * time.Second):
		t.Fatal("the save never arrived")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.altered) != 1 || d.altered[0].GetJson() != `{"b":1}` {
		t.Fatalf("saves = %v", d.altered)
	}
}

func TestLocalServerMenuDeletes(t *testing.T) {
	a, d, _ := newLocalApp(t, "Mine")
	tt := openServerMenu(t, a, "Mine")
	if err := tt.Click("Delete"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if d.called("delete ownMine") {
		t.Fatal("deleted without confirming")
	}
	if err := tt.Click("Confirm Delete"); err != nil {
		t.Fatal(err)
	}
	if !d.called("delete ownMine") || a.isLocal("local") {
		t.Fatal("not deleted")
	}
}

func TestImportServersFromJSON(t *testing.T) {
	a, d, _ := newLocalApp(t)
	a.openPage(addSubscriptionPath)
	tt := tester(a)
	tt.Advance(time.Second)
	readClipboard = func() string { return "{" }
	if err := tt.Click("Paste JSON"); err != nil {
		t.Fatal(err)
	}
	if a.configError != "The JSON is incomplete: a closing quote or bracket is missing at the end." || a.path != addSubscriptionPath {
		t.Fatalf("error = %q", a.configError)
	}

	d.imported = &pb.ImportLocalConfigsResponse{SubscriptionId: "local", Configs: []*pb.SubscriptionConfig{d.add("One"), d.add("Two")}, Skipped: 1}
	file := filepath.Join(t.TempDir(), "mine.json")
	if err := os.WriteFile(file, []byte(`[1]`), 0o600); err != nil {
		t.Fatal(err)
	}
	a.openServerDialog = func(mygo.OpenDialogOptions) ([]string, error) { return []string{file}, nil }
	if err := tt.Click("Choose File"); err != nil {
		t.Fatal(err)
	}
	if !d.called("import [1]") || a.path != mainPath || a.open != sectionServers {
		t.Fatalf("path %s, calls %v", a.path, d.calls)
	}
	if len(a.notices) == 0 || !strings.HasPrefix(a.notices[len(a.notices)-1], "2 servers added to My Servers. 1 skipped") {
		t.Fatalf("notices = %q", a.notices)
	}
}

// My Servers has no provider, so it isn't listed or refreshed with those that have, and
// an older daemon offers none of this.
func TestLocalServersStayOutOfSubscriptions(t *testing.T) {
	a, _, _ := newLocalApp(t, "Mine")
	a.openPage(subscriptionsPath)
	tt := tester(a)
	tt.Advance(time.Second)
	if tt.HasText("My Servers") || !tt.HasText("marzban") {
		t.Fatalf("subscriptions page: %q", tt.Texts())
	}

	old := newTestApp(multiSubDaemon())
	old.open = sectionServers
	old.refreshUI()
	if menu := openServerMenu(t, old, "United Kingdom"); menu.HasText("Copy to My Servers") || menu.HasText("Copy Share Link") {
		t.Fatal("an older daemon was asked for copies")
	}
	old.openPage(addSubscriptionPath)
	form := tester(old)
	form.Advance(time.Second)
	if form.HasText("Paste JSON") {
		t.Fatal("an older daemon was offered an import")
	}
}

func TestStaleServerFilesAreRemoved(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	for name, age := range map[string]time.Duration{exportPrefix + "old.json": 48 * time.Hour, exportPrefix + "new.json": time.Hour, "other.json": 48 * time.Hour} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, now, now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	removeStaleServerFiles(dir, now)
	left, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(left) != 2 {
		t.Fatalf("left %v", left)
	}
}

func TestAddConfigFromShareLink(t *testing.T) {
	const link = "vless://id@a.test:443#One"
	open := func(t *testing.T) (*app, *localDaemon, interface {
		Click(string) error
		HasText(string) bool
		Advance(time.Duration)
	}) {
		a, d, _ := newLocalApp(t)
		d.imported = &pb.ImportLocalConfigsResponse{SubscriptionId: "local", Configs: []*pb.SubscriptionConfig{{Id: "one", Name: "One"}}}
		a.openPage(addSubscriptionPath)
		tt := tester(a)
		tt.Advance(time.Second)
		return a, d, tt
	}
	t.Run("pasted link", func(t *testing.T) {
		a, d, tt := open(t)
		readClipboard = func() string { return link + "\n" }
		if err := tt.Click("Paste share link"); err != nil {
			t.Fatal(err)
		}
		if a.configText != link || d.called("import "+link) {
			t.Fatalf("field = %q, calls %v", a.configText, d.calls)
		}
		tt.Advance(time.Second)
		if err := tt.Click("Import"); err != nil {
			t.Fatal(err)
		}
		if !d.called("import "+link) || a.path != mainPath || a.configText != "" {
			t.Fatalf("path %s, calls %v", a.path, d.calls)
		}
	})
	t.Run("several links", func(t *testing.T) {
		a, d, _ := open(t)
		readClipboard = func() string { return link + "\n" + link }
		a.pasteConfig()
		if !d.called("import " + link + "\n" + link) {
			t.Fatalf("calls %v", d.calls)
		}
	})
	t.Run("server link as a subscription", func(t *testing.T) {
		a, d, tt := open(t)
		a.subURL = link
		a.refreshUI()
		tt.Advance(time.Second)
		if err := tt.Click("Import Subscription"); err != nil {
			t.Fatal(err)
		}
		if !d.called("import "+link) || d.called("add "+link) {
			t.Fatalf("calls %v", d.calls)
		}
	})
	t.Run("opened from a masir link", func(t *testing.T) {
		a, _, tt := open(t)
		a.startImportSubscription("https://provider.test/sub", "Sub", 0)
		tt.Advance(time.Second)
		if !tt.HasText("Opened from a link to provider.test. Import it only if you trust where it came from.") {
			t.Fatal("the page doesn't say the form was filled in by a link")
		}
	})
	t.Run("subscription link as a config", func(t *testing.T) {
		a, d, _ := open(t)
		a.configText = "https://provider.test/sub"
		a.importConfig()
		if !d.called("add https://provider.test/sub") || d.called("import https://provider.test/sub") {
			t.Fatalf("calls %v", d.calls)
		}
	})
}

func TestCopyShareLink(t *testing.T) {
	old := writeClipboard
	t.Cleanup(func() { writeClipboard = old })
	copied := ""
	a, d, _ := newLocalApp(t, "Mine")
	writeClipboard = func(s string) { copied = s }
	d.link = "vless://"
	for row, want := range map[string]string{"Mine": "vless://ownMine", "England": "vless://"} {
		copied = ""
		tt := openServerMenu(t, a, row)
		if err := tt.Click("Copy Share Link"); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(copied, want) || len(copied) <= len("vless://") {
			t.Fatalf("%s copied %q", row, copied)
		}
	}
	copied, d.link = "", ""
	tt := openServerMenu(t, a, "Mine")
	if err := tt.Click("Copy Share Link"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if copied != "" || !tt.HasText("It combines several servers, and a share link holds only one.") {
		t.Fatalf("copied %q without an explanation", copied)
	}
}

// removeSelected leaves the app as after deleting the server it has selected.
func removeSelected(a *app, connected bool) {
	a.status.ActiveStale, a.status.ActiveConfigId = true, "gone"
	a.status.Settings.Power, a.status.XrayRunning, a.status.ProxyRunning = connected, connected, connected
	a.refreshUI()
}

func TestRemovedSelection(t *testing.T) {
	t.Run("disconnected", func(t *testing.T) {
		a, d, _ := newLocalApp(t)
		a.open = sectionNone
		removeSelected(a, false)
		tt := tester(a)
		tt.Advance(time.Second)
		if !tt.HasText(ltr("Select a server")) || len(a.connectionHealth(time.Now())) != 0 {
			t.Fatalf("texts = %q", tt.Texts())
		}
		if err := tt.Click("Connect"); err != nil {
			t.Fatal(err)
		}
		if d.called("power on") || a.open != sectionServers {
			t.Fatalf("connected to a removed server: %v", d.calls)
		}
		// Picking one is all it takes.
		a.status.ActiveStale, a.status.ActiveConfigId = false, "c1"
		a.setPower(true)
		if !d.called("power on") {
			t.Fatalf("calls %v", d.calls)
		}
	})
	t.Run("connected", func(t *testing.T) {
		a, d, _ := newLocalApp(t)
		removeSelected(a, true)
		tt := tester(a)
		tt.Advance(time.Second)
		if !tt.HasText(ltr("Removed • Still in use")) {
			t.Fatalf("texts = %q", tt.Texts())
		}
		a.subscriptions.servers, a.subscriptions.byKey = nil, nil // it was the last one
		a.refreshUI()
		tt.Advance(time.Second)
		if err := tt.Click("Connect"); err != nil {
			t.Fatal(err)
		}
		if !d.called("power off") {
			t.Fatalf("couldn't disconnect: %v", d.calls)
		}
	})
}
