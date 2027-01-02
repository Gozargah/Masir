package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/failure"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// My Servers: the servers a person imported or duplicated, which they can edit. A
// provider's servers are only viewed, because its next refresh would undo an edit.

const (
	maxImportBytes = 10 << 20 // what the daemon accepts from a provider
	exportPrefix   = "masir-server-"
)

// serverEditPoll is how often an open document is looked at. A save is taken once two
// looks find the same bytes, so a half-written file is never read as the finished one.
var serverEditPoll = 500 * time.Millisecond

func (a *app) isLocal(subID string) bool {
	for _, s := range a.subscriptions.subscriptions {
		if s.Id == subID {
			return s.Local
		}
	}
	return false
}

// providerSubscriptions are the ones with a provider behind them: what the
// Subscriptions page lists and refreshes.
func providerSubscriptions(all []*pb.Subscription) []*pb.Subscription {
	out := make([]*pb.Subscription, 0, len(all))
	for _, s := range all {
		if !s.Local {
			out = append(out, s)
		}
	}
	return out
}

// localFirst puts My Servers above the providers' groups.
func localFirst(all []*pb.Subscription) []*pb.Subscription {
	out := make([]*pb.Subscription, 0, len(all))
	for _, s := range all {
		if s.Local {
			out = append(out, s)
		}
	}
	return append(out, providerSubscriptions(all)...)
}

// documentHint explains a refused document in the daemon's words: the person wrote it,
// so "check the details" would leave them nothing to look for.
func documentHint(err error, fallback string) string {
	if status.Code(err) != codes.InvalidArgument {
		return inlineHint(err, fallback)
	}
	msg := strings.TrimSuffix(status.Convert(err).Message(), ": invalid argument")
	if strings.Contains(msg, "root rights") {
		return "Masir can't use a config that reads or writes local files."
	}
	if r := []rune(msg); len(r) > 240 {
		msg = string(r[:240]) + "…"
	}
	if msg == "" {
		return fallback
	}
	return strings.ToUpper(msg[:1]) + msg[1:] + "."
}

// ---- editing ----

// serverEdit follows one server's document while it is open in the person's editor, and
// sends each save to the daemon.
type serverEdit struct {
	key  serverKey
	path string
	stop context.CancelFunc

	mu        sync.Mutex
	contentID string // what the document was opened from, or last saved as
	handled   []byte // the last bytes sent, or written by us
	pending   []byte // new bytes seen once, not yet known to be complete
	stat      os.FileInfo
}

func (e *serverEdit) content() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.contentID
}

// next returns the document when a finished save is found.
func (e *serverEdit) next() ([]byte, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	fi, err := os.Stat(e.path)
	if err != nil {
		return nil, false // an editor that saves by replacing the file is between steps
	}
	if e.pending == nil && e.stat != nil && os.SameFile(fi, e.stat) && fi.Size() == e.stat.Size() && fi.ModTime().Equal(e.stat.ModTime()) {
		return nil, false
	}
	raw, err := readLimited(e.path)
	if err != nil {
		return nil, false
	}
	e.stat = fi
	switch {
	case bytes.Equal(raw, e.handled), len(raw) == 0:
		e.pending = nil
		return nil, false
	case e.pending != nil && bytes.Equal(raw, e.pending):
		e.pending, e.handled = nil, raw
		return raw, true
	}
	e.pending = raw
	return nil, false
}

// again lets the same bytes be sent once more, at the next save and not before.
func (e *serverEdit) again() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.handled = nil
}

func readLimited(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxImportBytes+1))
	if err == nil && len(raw) > maxImportBytes {
		err = errors.New("the file is larger than 10 MB")
	}
	return raw, err
}

// editServer opens a local server's JSON in the person's editor and applies every save.
func (a *app) editServer(key serverKey) {
	if e := a.serverEdits[key]; e != nil {
		// Reopen the same file: it may hold a save that was refused and is being fixed.
		srv, known := a.subscriptions.byKey[key]
		if _, err := os.Stat(e.path); err == nil && known && srv.cfg.GetContentId() == e.content() {
			a.async(func() {
				if err := openFileIn(e.path); err != nil {
					a.postUI(func() { a.fail("Couldn't open the config: ", err) })
				}
			})
			return
		}
		a.endServerEdit(key)
	}
	a.async(func() {
		// The version before the document: a change between the two is then a conflict
		// at the first save, not an overwrite.
		contentID, err := a.localContentID(key)
		var raw string
		if err == nil {
			raw, err = a.serverJSON(key)
		}
		var doc []byte
		if err == nil {
			doc, err = prettyServerJSON(raw)
		}
		var path string
		if err == nil {
			path, err = writeServerDocument(doc)
		}
		if err != nil {
			a.postUI(func() { a.fail("Couldn't open the config: ", err) })
			return
		}
		a.postUI(func() {
			if a.serverEdits[key] != nil { // opened twice at once
				os.Remove(path)
				return
			}
			ctx, cancel := context.WithCancel(context.Background())
			e := &serverEdit{key: key, path: path, stop: cancel, contentID: contentID, handled: doc}
			if a.serverEdits == nil {
				a.serverEdits = map[serverKey]*serverEdit{}
			}
			a.serverEdits[key] = e
			a.async(func() {
				if err := openFileIn(path); err != nil {
					a.postUI(func() {
						a.endServerEdit(key)
						a.fail("Couldn't open the config: ", err)
					})
				}
			})
			a.watchServerEdit(ctx, e)
		})
	})
}

// watchServerEdit polls on its own goroutine; tests replace it and call saveServerEdit.
func (a *app) watchServerEdit(ctx context.Context, e *serverEdit) {
	if a.holdServerEdits {
		return
	}
	go func() {
		t := time.NewTicker(serverEditPoll)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if raw, ok := e.next(); ok {
					a.saveServerEdit(ctx, e, raw)
				}
			}
		}
	}()
}

func (a *app) saveServerEdit(ctx context.Context, e *serverEdit, raw []byte) {
	doc := string(raw)
	expected := e.content()
	res, err := callRPC(func(ctx context.Context) (*pb.AlterLocalConfigResponse, error) {
		return a.d.AlterLocalConfig(ctx, &pb.AlterLocalConfigRequest{ConfigId: e.key.cfg, Json: &doc, ExpectedContentId: expected})
	})
	if ctx.Err() != nil {
		return // the server was deleted, or Masir is quitting
	}
	if err == nil {
		e.mu.Lock()
		e.contentID = res.GetConfig().GetContentId()
		e.mu.Unlock()
	}
	a.postUI(func() {
		name := "this server"
		if s, ok := a.subscriptions.byKey[e.key]; ok {
			name = fmt.Sprintf("%q", s.cfg.GetName())
		}
		if err == nil {
			a.refreshLists()
			a.serverEditNotice(fmt.Sprintf("Saved changes to %q", res.GetConfig().GetName()), nil)
			return
		}
		title, hint := "Couldn't save "+name, ""
		switch status.Code(err) {
		case codes.InvalidArgument:
			hint = documentHint(err, "Check the JSON and save it again.") + " The last working version is still in use."
		case codes.Aborted:
			hint = "It was changed somewhere else. Choose Edit JSON again to start from the current version."
			a.dropServerEdit(e.key) // their file stays, so nothing they wrote is lost
		case codes.NotFound:
			hint = "It was deleted from My Servers."
			a.dropServerEdit(e.key)
		default:
			e.again()
			hint = documentHint(err, "Save it again in a moment.") + " The last working version is still in use."
		}
		recordFailure("Save edited server", status.Code(err).String())
		a.serverEditNotice(title+". "+hint, func() { a.actionError(title, hint) })
	})
}

// serverEditNotice reports a save. The panel is usually hidden behind the editor then, so
// the system shows it; a failure also waits in the panel.
func (a *app) serverEditNotice(message string, failed func()) {
	hidden := a.panelHidden != nil && a.panelHidden()
	if hidden {
		showTrayNotification(message)
	}
	if failed != nil {
		failed()
	} else if !hidden {
		a.notifySuccess(message)
	}
}

// dropServerEdit stops following a document and leaves its file until Masir quits.
func (a *app) dropServerEdit(key serverKey) {
	if e := a.serverEdits[key]; e != nil {
		e.stop()
		delete(a.serverEdits, key)
		removeAtQuit(e.path)
	}
}

func (a *app) endServerEdit(key serverKey) {
	if e := a.serverEdits[key]; e != nil {
		a.dropServerEdit(key)
		os.Remove(e.path)
	}
}

// closeServerFiles removes the documents of this run: they hold credentials, and saving
// one does nothing once Masir has quit.
func (a *app) closeServerFiles() {
	for key := range a.serverEdits {
		a.endServerEdit(key)
	}
	exportedFiles.Lock()
	defer exportedFiles.Unlock()
	for _, path := range exportedFiles.paths {
		os.Remove(path)
	}
	exportedFiles.paths = nil
}

var exportedFiles struct {
	sync.Mutex
	paths []string
}

func removeAtQuit(path string) {
	exportedFiles.Lock()
	exportedFiles.paths = append(exportedFiles.paths, path)
	exportedFiles.Unlock()
}

// removeStaleServerFiles clears documents a crash left behind. Recent ones may belong to
// another copy of Masir that is still running.
func removeStaleServerFiles(dir string, now time.Time) {
	files, _ := filepath.Glob(filepath.Join(dir, exportPrefix+"*.json"))
	for _, path := range files {
		if fi, err := os.Lstat(path); err == nil && fi.Mode().IsRegular() && now.Sub(fi.ModTime()) > 24*time.Hour {
			os.Remove(path)
		}
	}
}

func prettyServerJSON(raw string) ([]byte, error) {
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, []byte(raw), "", "  "); err != nil {
		return nil, err
	}
	pretty.WriteByte('\n')
	return pretty.Bytes(), nil
}

// localContentID asks the daemon rather than the lists, which may be older than the
// document just read.
func (a *app) localContentID(key serverKey) (string, error) {
	res, err := callRPC(func(ctx context.Context) (*pb.GetSubscriptionResponse, error) {
		return a.d.GetSubscription(ctx, &pb.GetSubscriptionRequest{Id: key.sub})
	})
	if err != nil {
		return "", err
	}
	for _, c := range res.GetConfigs() {
		if c.GetId() == key.cfg {
			return c.GetContentId(), nil
		}
	}
	return "", status.Error(codes.NotFound, "the server was deleted")
}

func writeServerDocument(doc []byte) (string, error) {
	file, err := createConfigExportTemp("")
	if err != nil {
		return "", err
	}
	path := file.Name()
	_, err = file.Write(doc)
	if cerr := file.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
		return "", err
	}
	return path, nil
}

// ---- duplicate, rename, delete ----

func (a *app) duplicateServer(key serverKey) {
	a.async(func() {
		res, err := callRPC(func(ctx context.Context) (*pb.DuplicateConfigResponse, error) {
			return a.d.DuplicateConfig(ctx, &pb.DuplicateConfigRequest{SubscriptionId: key.sub, ConfigId: key.cfg})
		})
		a.postUI(func() {
			if err != nil {
				recordFailure("Duplicate server", status.Code(err).String())
				a.actionError("Couldn't duplicate the server", documentHint(err, "Try again in a moment."))
				return
			}
			a.showLocalServers(res.GetSubscriptionId())
			a.refreshLists()
		})
	})
}

// showLocalServers unfolds My Servers and brings it into view on the main page.
func (a *app) showLocalServers(id string) {
	delete(a.collapsedSubs, id)
	a.serverFoldRev++
	a.scrollToSubID = id
}

func (a *app) deleteServer(key serverKey) {
	order := a.serverOrder(key.sub)
	order.removing(key.cfg)
	a.async(func() {
		_, err := callRPC(func(ctx context.Context) (*pb.RemoveLocalConfigResponse, error) {
			return a.d.RemoveLocalConfig(ctx, &pb.RemoveLocalConfigRequest{ConfigId: key.cfg})
		})
		a.postUI(func() {
			gone := err == nil || status.Code(err) == codes.NotFound
			a.removalAnswered(order, key.cfg, gone)
			a.refreshLists()
			if !gone {
				a.fail("Couldn't delete the server", err)
				return
			}
			a.endServerEdit(key)
		})
	})
}

type serverRenameState struct {
	key       serverKey
	name, err string
	busy      bool
	session   *int // this opening of the page, which an answer has to match
}

func (a *app) openServerRename(key serverKey) {
	s, ok := a.subscriptions.byKey[key]
	if !ok {
		return
	}
	a.serverRename = serverRenameState{key: key, name: s.cfg.GetName(), session: new(int)}
	a.openPage(renameServerPath)
}

func (a *app) renameServer() {
	st := &a.serverRename
	name := strings.TrimSpace(st.name)
	if name == "" || st.busy {
		return
	}
	key, session, nav := st.key, st.session, a.navRev
	st.busy, st.err = true, ""
	a.async(func() {
		_, err := callRPC(func(ctx context.Context) (*pb.AlterLocalConfigResponse, error) {
			return a.d.AlterLocalConfig(ctx, &pb.AlterLocalConfigRequest{ConfigId: key.cfg, Name: &name})
		})
		a.postUI(func() {
			a.refreshLists()
			if a.serverRename.session == session {
				a.serverRename.busy = false
			}
			if a.navRev != nav || a.path != renameServerPath {
				if err != nil {
					a.actionError("Couldn't rename the server", reportError("Rename server", err, "try again in a moment"))
				}
				return
			}
			if err != nil {
				a.serverRename.err = reportError("Rename server", err, "couldn't rename the server. Try again")
				return
			}
			a.goBack()
		})
	})
}

func (a *app) renameServerView(p palette) {
	st := &a.serverRename
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(pageInset), style.Gap(10)).Children(func() {
		a.pageHeader(p, "Rename Server")
		cardBox(p, func() {
			ui.Column().Style(style.Padding(10)).Children(func() {
				in := labeledInput(p, "rename-server-name", "Name", &st.name, "Name", iconTag, p.muted, inputHeight, nil, a).AutoFocus()
				in.OnSubmit(func() { a.renameServer(); a.refreshUI() })
				in.Disabled(binding(a, func() bool { return st.busy }))
			})
		})
		ui.Dynamic(func() {
			a.uiRevision.Get()
			if st.err != "" {
				label(st.err, sizeCaption, 15, 400, p.errorC)
			}
		})
		ui.Dynamic(func() {
			a.uiRevision.Get()
			button("save-server-name", "Save", true, strings.TrimSpace(st.name) == "", st.busy, p).OnClick(func() {
				defer a.refreshUI()
				a.renameServer()
			})
		})
	})
}

// ---- import ----

func isShareLink(text string) bool {
	scheme, _, ok := strings.Cut(strings.TrimSpace(text), "://")
	if !ok {
		return false
	}
	switch strings.ToLower(scheme) {
	case "vless", "vmess", "trojan", "ss", "hysteria2", "hy2", "hysteria", "socks", "socks4", "socks5", "wireguard", "masque":
		return true
	}
	return false
}

func isWebLink(text string) bool {
	low := strings.ToLower(strings.TrimSpace(text))
	return (strings.HasPrefix(low, "https://") || strings.HasPrefix(low, "http://")) && !strings.ContainsAny(low, " \n")
}

// configSection adds a single config, from its share link or its JSON.
func (a *app) configSection(p palette) {
	ui.Column().Label("Single config").Style(style.Gap(tw(1)), style.NoShrink(true)).Children(func() {
		ui.Row().Style(style.Gap(tw(1)), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() { addSectionTitle(p, "Single Config") })
			ui.Dynamic(func() {
				a.uiRevision.Get()
				busy := a.subBusy || a.configBusy
				textAction(p, "import-json-paste", "Paste JSON", busy).OnClick(func() {
					defer a.refreshUI()
					text := readClipboard()
					if strings.TrimSpace(text) == "" {
						a.configError = "The clipboard has no text. Copy an Xray JSON config first."
						return
					}
					a.importServers(text)
				})
				textAction(p, "import-json-file", "Choose File", busy).OnClick(func() {
					defer a.refreshUI()
					a.pickServerFile()
				})
			})
		})
		ui.Row().Style(style.Gap(tw(1.5)), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
				in := textEntry(p, "config-link", "Share link", &a.configText, "Paste a share link", iconLink, p.muted, inputHeight, func() {
					iconButton("paste-link", iconClipboard, "Paste share link", p, iconXS, variantSubtle, 14).OnClick(func() {
						defer a.refreshUI()
						a.pasteConfig()
					})
				}, a).Input
				in.OnSubmit(func() { a.importConfig(); a.refreshUI() })
			})
			ui.Dynamic(func() {
				a.uiRevision.Get()
				designButton("import-config", "Import", true, strings.TrimSpace(a.configText) == "" || a.subBusy, a.configBusy, p, inputHeight, sizeSubhead, 12, inputRadius).OnClick(func() {
					defer a.refreshUI()
					a.importConfig()
				})
			})
		})
		a.addError(p, "Config import error", func() string { return a.configError })
	})
}

// textAction is a button for a lesser choice: words in the accent color, without a box.
func textAction(p palette, key, text string, disabled bool) ui.Element {
	b := ui.ButtonBase().Key(key).Label(text).Disabled(disabled).Style(style.Height(22), style.Padding(0, tw(1.5)), style.Radius(tw(1.5)), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true), style.Cursor(style.CursorPointer), style.TextColor(p.accent), style.Hover(style.Background(p.cardHover)), style.Disabled(style.Opacity(0.5)))
	b.Children(func() {
		ui.Text(text).Style(style.FontSize(sizeCaption), style.FixedLineHeight(16), style.FontWeight(500), style.SingleLine(true))
	})
	return b
}

// pasteConfig puts one link in the field. JSON and several links don't fit in it, so
// those are imported at once.
func (a *app) pasteConfig() {
	text := strings.TrimSpace(readClipboard())
	switch {
	case text == "":
	case strings.HasPrefix(text, "{"), strings.HasPrefix(text, "["), strings.Contains(text, "\n"):
		a.importServers(text)
	default:
		a.configText = text
	}
}

func (a *app) importConfig() {
	text := strings.TrimSpace(a.configText)
	if text == "" || a.configBusy {
		return
	}
	if isWebLink(text) { // a subscription, pasted where one server's link goes
		a.subURL, a.configText, a.configError = text, "", ""
		a.addSubscription()
		return
	}
	a.importServers(text)
}

func (a *app) copyShareLink(key serverKey) {
	a.async(func() {
		res, err := callRPC(func(ctx context.Context) (*pb.GetConfigShareLinkResponse, error) {
			return a.d.GetConfigShareLink(ctx, &pb.GetConfigShareLinkRequest{SubscriptionId: key.sub, ConfigId: key.cfg})
		})
		a.postUI(func() {
			if err != nil {
				recordFailure("Copy share link", status.Code(err).String())
				a.actionError("Couldn't copy a share link", documentHint(err, "Try again in a moment."))
				return
			}
			writeClipboard(res.GetLink())
			a.notifySuccess("Share link copied")
		})
	})
}

func (a *app) pickServerFile() {
	if a.configBusy {
		return
	}
	options := mygo.OpenDialogOptions{Title: "Choose an Xray JSON config", Filters: []mygo.FileFilter{{Name: "JSON", Extensions: []string{"json"}}}}
	if a.pickerParent != nil {
		options.Parent = a.pickerParent()
	}
	open := a.openServerDialog
	if open == nil {
		open = mygo.Dialog.Open
	}
	a.configBusy, a.configError = true, ""
	a.async(func() {
		paths, err := open(options)
		var raw []byte
		if err == nil && len(paths) > 0 {
			raw, err = readLimited(paths[0])
		}
		a.postUI(func() {
			a.configBusy = false
			if err != nil {
				a.configError = reportError("Open config file", err, "couldn't read that file")
				return
			}
			if len(paths) > 0 {
				a.importServers(string(raw))
			}
		})
	})
}

func (a *app) importServers(doc string) {
	if a.configBusy {
		return
	}
	nav := a.navRev
	a.configBusy, a.configError = true, ""
	a.async(func() {
		// Not retried: a call that reached the daemon may already have added them.
		call := newFetchCall(limits.Links)
		defer call.cancel()
		res, err := a.d.ImportLocalConfigs(call.ctx, &pb.ImportLocalConfigsRequest{Text: doc})
		a.postUI(func() {
			a.configBusy = false
			same := a.navRev == nav && a.path == addSubscriptionPath
			if err != nil {
				recordFailure("Import servers", status.Code(err).String())
				if status.Code(err) == codes.DeadlineExceeded { // the daemon's limit, or ours after it
					err = errors.New(failure.LinksUnread)
				}
				if same {
					a.configError = documentHint(err, "Couldn't import this config. Try again.")
				} else {
					a.actionError("Couldn't import the servers", documentHint(err, "Try again in a moment."))
				}
				return
			}
			if same {
				a.configText = ""
				a.query, a.open = "", sectionServers
				a.showLocalServers(res.GetSubscriptionId())
				a.goBack()
			}
			if res.GetSkipped() > 0 { // after the page changed, which takes toasts with it
				n := len(res.GetConfigs())
				msg := fmt.Sprintf("%d servers added to My Servers", n)
				if n == 1 {
					msg = "Server added to My Servers"
				}
				a.notifyWarning(fmt.Sprintf("%s. %d skipped because Xray can't use them.", msg, res.GetSkipped()))
			}
			a.refreshLists()
		})
	})
}
