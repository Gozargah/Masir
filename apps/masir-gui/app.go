package main

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	"github.com/Gozargah/Masir/libs/masir-core/invitation"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// section is which part of the main page is open; the server list and the rules never
// are both.
type section int

const (
	sectionNone section = iota
	sectionServers
	sectionRules
)

// serverKey names a config across subscriptions.
type serverKey struct{ sub, cfg string }

// server is one config of a subscription, as the pickers list it.
type server struct {
	key     serverKey
	subName string
	cfg     *pb.SubscriptionConfig
	flag    string // precomputed display flag/globe
	title   string // precomputed display title
	detail  string // precomputed display subtitle
	search  string // lowercased text the search matches, including the flag's country
}

// textSetting is a settings field being typed in: the text it shows, and whether it
// differs from the daemon's value because the person is editing it.
type textSetting struct {
	text   string
	edited bool
	err    string // why the last text wasn't saved, until the next edit
}

// app is everything the panel shows and does. It is read and changed on the main thread
// only: the daemon's streams and calls hand their results over with post.
type app struct {
	uiRevision *ui.Signal[uint64]
	uiFrame    *ui.Signal[uint64]
	uiTexts    map[*string]*ui.Signal[string]

	// Background updates have revisions of their own. A status, traffic sample
	// or latency result must wake what shows it, not every view on the panel.
	uiStatus  *ui.Signal[uint64]
	uiClock   *ui.Signal[uint64]
	uiTraffic *ui.Signal[uint64]
	uiSubs    *ui.Signal[uint64]
	uiFavs    *ui.Signal[uint64]
	uiRules   *ui.Signal[uint64]
	uiLatency *ui.Signal[uint64]
	uiHover   *ui.Signal[uint64]
	uiIcons   *ui.Signal[uint64]
	uiMenu    *ui.Signal[uint64]
	uiNotices *ui.Signal[uint64]
	uiUpdates *ui.Signal[uint64]
	uiChecks  *ui.Signal[uint64]
	hoverKey  string
	frameLive bool
	frameLoop *ui.FrameLoop

	// post runs fn on the main thread and redraws; async runs slow work off it. Tests
	// run both inline.
	post  func(fn func())
	async func(fn func())

	router *ui.Router

	d      pb.DaemonServiceClient
	binary string // the masir executable to start a daemon from
	// lastServiceInstalled is what the last status said, so a service installed or
	// removed while the app runs can make binary point at the copy that exists.
	lastServiceInstalled bool
	// serviceChecked is when the app last asked the OS service manager itself. The
	// daemon reports it too, but a stopped service has no daemon to ask.
	serviceChecked time.Time

	// stores
	subscriptions        subscriptionStore
	favourites           map[string]bool
	favouriteMeta        map[string]favouriteMeta
	favouriteOrder       []string // by favouriteID, once the person has moved one; favourites.go
	favouritesRev        uint64
	ruleDestinationQuery string
	ruleServerFolds      serverSearchFolds
	ruleReview           rulePageState
	rulePage             rulePageState
	ruleDraft            *rulePageState // a rule left half written when the panel closed
	ruleCovered          bool           // another page was opened over the rule editor
	ruleSession          uint64         // counts the rule pages opened and the panel's sessions
	ruleApps             ruleAppState
	ruleGeo              ruleGeoState
	ruleGeoIP            ruleGeoState
	rules                ruleStore
	updates              updateStore
	checks               checkState

	// What the daemon last said.
	reachable  bool
	startError string // why the app couldn't start a daemon, until one answers
	// startFailedTold says a notice already carried it to someone on another page.
	startFailedTold bool
	status          *pb.Status
	localProxy      localProxy // where the app updater's requests go while it runs
	refreshRev      uint64
	listRefresh     uint64
	down, up        uint64 // bytes per second

	// Connect on Launch is a one-shot decision for this process. The lists must have
	// loaded before it can check for an active server, and a busy action defers it.
	listsLoaded          bool
	listsFailed          bool // the last fetch of the servers failed
	listsLoading         bool // a fetch is out
	launchConnectDone    bool
	launchConnectWaiting bool

	// latency is the last result per server, in milliseconds; negative means a failed probe.
	latency   map[serverKey]int64
	latencyAt map[serverKey]int64
	testing   map[serverKey]bool
	// latencyGen advances when config content rotates or leaves the list, so delayed probe results
	// from the previous content cannot be recorded under the same key.
	latencyGen map[serverKey]uint64
	// fastest is the search for the fastest server that is running, or nil.
	fastest *fastestPick
	// fastestNote is how the last search ended without switching, shown where it ran.
	fastestNote fastestNote
	// latencyFloor is the last expiry in Unix milliseconds; awaySince is when the panel
	// closed or lost focus, zero while it has the person's attention.
	latencyFloor int64
	awaySince    time.Time
	awayTimer    *time.Timer
	latencyTests int // subscriptions still being measured because the person asked

	// What the person is doing.
	path                   pagePath
	navRev                 uint64 // increments when navigation or the panel session changes
	open                   section
	subscriptionNodes      listState
	subscriptionRefreshing map[string]bool
	subscriptionList       listState
	subscriptionPage       subscriptionPageState
	connection             connectionState
	busy                   string                        // what a running action is called, e.g. "Connecting…"
	powerSending           bool                          // a power call is out; a newer choice follows it
	powerRPC               sync.Mutex                    // held while a power change is on its way to the daemon
	powerClosed            atomic.Bool                   // the app is quitting: only its own Off may still be sent
	powerDone              func()                        // what the latest power choice runs once accepted
	powerFailed            func(title string, err error) // and what it runs once refused
	powerSlow              bool                          // the latest power choice is taking long enough to say so
	query                  string                        // search in the server list
	collapsedSubs          map[string]bool               // subscription group IDs collapsed in server lists
	ruleQuery              string
	notices                []string // toasts waiting for the next frame
	noticeByID             map[string]*notice
	noticeSeq              uint64
	dismissed              string // the last_error the person closed

	// The Add Config page: a subscription, or a single config for My Servers.
	subURL, subName             string
	subCustomInterval           uint32
	subFromLink                 bool // the form was filled in by a masir:// link
	subBusy                     bool
	subError                    string
	importHeight                float32
	importHeader, importContent ui.Element
	configText, configError     string
	configBusy                  bool

	// Settings form.
	portText     string // digits only; synced from the daemon when not editing
	portEdited   bool   // the port field has been typed in
	portErr      string // why the last port wasn't saved, until the next edit
	dns          textSetting
	noticeMarked bool // the analytics notice has been shown and marked
	restoreAsked bool // Restore Defaults waits for a confirmation, since restoreAt
	restoreAt    time.Time

	// First-run onboarding and progressive GitHub star prompt.
	onboardingDone        bool
	onboardingStep        int
	onboardingDemo        bool
	onboardingSavedDone   bool
	onboardingSavedStep   int
	onboardingNoticeWasOn bool
	pendingAnalytics      *bool
	analyticsSaveFailed   bool
	analyticsRetries      int
	analyticsRetryAt      time.Time
	starHistory           invitation.History
	starPromptDir         string
	starPromptUpgrade     bool // installed before the first-run walkthrough existed
	starPromptEligible    bool
	starPromptShown       bool
	starPromptDemo        bool // show on each open without consuming an offer
	starSyncPending       bool
	starSyncInFlight      bool
	starConnected         time.Duration
	starConnectedSince    time.Time
	starSubscription      string
	starExpiry            time.Time
	onTrayMenuChanged     func()

	// What the system says about starting at login, read once rather than on every frame
	// (the OS call is not free).
	loginOn            bool
	loginChecked       bool
	loginChecking      bool
	loginGen           uint64
	loginNeedsApproval bool // the system has the item but needs the person to allow it

	// GUI settings.
	guiSettingsFile   string
	guiSettingsMu     sync.Mutex
	guiSettingsWrites atomic.Uint64
	guiSettingsDirty  bool
	guiSettingsTimer  *time.Timer
	guiSettingsSnap   guiSettings
	disconnectQuit    bool
	connectOnLaunch   bool
	rememberedChannel pb.UpdateChannel

	// Scroll positions for server picker and rules list.
	serverScrollKey      string
	serverScrollRow      int
	serverScrollRestored bool
	lastServerTop        int
	lastServerQuery      string
	mainServerFolds      serverSearchFolds
	scrollToSubID        string

	ruleScrollKey      string
	ruleScrollRow      int
	ruleScrollRestored bool
	lastRuleQuery      string

	// Install actions in Settings, and what the last check of the command-line tool said.
	serviceBusy bool
	cliBusy     bool
	cli         cliStatus
	cliChecked  bool
	cliFile     string // where the automatic install records done or off

	trafficCancel context.CancelFunc
	since         time.Time // when masir last turned on, as far as this app saw

	trayOn          bool // the tray shows the connected icon
	lastTooltip     string
	trayMenuSig     string // last state the tray menu showed
	trayNotice      string // transient confirmation label for Copy Proxy Command
	trayNoticeTimer *time.Timer
	trayNoticeGen   uint64 // generation of the latest copy confirmation

	// Transitions and the window's height. The springs say how far each part is open; the
	// view steps them from the frame's clock, and the window is resized every frame while
	// it moves, following them as a window of its own does.
	motion       motion
	lastMotion   time.Time          // the frame the springs last stepped on
	lastSize     time.Time          // when a window that follows the springs last asked for its height
	frameSize    bool               // the window can follow the springs every frame
	subpageMove  bool               // slide between two subpages, independently of the main page
	holdPage     bool               // the frame a page change starts, held for its pages
	pinMotion    bool               // the frame after it, so that frame's work is not stepped
	warmed       map[pagePath]bool  // pages that held their first frame in aimMotion
	lastSub      pagePath           // the page that slides over the main one, kept while it slides out
	fromHeight   float32            // the height of the page a change leaves
	toHeight     float32            // and of the page it goes to
	measuredStar bool               // mainHeight includes the optional star row
	mainHeight   float32            // the main page's height as last measured
	measuredOpen section            // the section that was open when mainHeight was measured
	choosingElse bool               // the choices under "Everything else" are open
	elseHeight   float32            // how tall they are when fully open
	elseBase     float32            // the main page's height without them, as last measured at rest; 0 while a list moves
	rulesBase    float32            // the open rules without them, as last measured with them at rest
	baseHeight   float32            // the main page's height with both lists closed
	savedHeight  float32            // the plain page's closed height last written to heightFile
	heightFile   string             // where the drawn height is remembered across launches
	heightWrites atomic.Uint64      // the scheduled height write that still stands
	heightMu     sync.Mutex         // orders a scheduled write with one at quit
	askedHeight  float32            // the height last given to the window, so data arriving at rest resizes it once
	natural      map[string]float32 // the height each list has when fully open
	serverListH  float32            // the server list's height with no search, so filtering keeps it
	ruleListH    float32            // the rules list's height with no search, so filtering keeps it
	pend         pending            // changes shown ahead of the daemon

	// closed is baseHeight by what the main page showed (mainLook), so an open starts at the
	// height of what it shows now. restLaid says the frame being drawn is laid out at rest,
	// in restIn; restSure that the one before it was too, so its heights were taken
	// (confirmRest).
	closed             map[mainLook]float32
	restLaid, restSure bool
	restIn             restState

	// openInCard is the list that was open in its card the last time anything changed, and
	// openAsked the one asked for while the page had no card, which opens with it
	// (keepOpenListInItsCard).
	openInCard, openAsked section

	// sizeEveryFrame says a frame drawn by a resize is told by resizing, so the window
	// takes a height in each of the display's frames rather than every heightStep.
	sizeEveryFrame, resizing bool

	// Rules: the swipe of each row, which row is open, the right-click menu, the app names
	// and icons, and where the list was last scrolled to.
	swipes          map[string]*swipe
	openSwipe       string
	menu            ruleMenu
	apps            *appInfos
	siteIcons       siteIcons
	rulesMetas      map[string]ruleMeta
	rulesList       listState
	ruleItems       []ruleListItem
	rulesRev        uint64
	ruleOrder       orderedList // rules_order.go
	movableRules    bool        // the daemon has MoveRules
	rulePendingRev  uint64
	cachedRuleRev   uint64
	cachedRuleQuery string
	cachedRulePend  uint64
	cachedRuleSrc   []*pb.RoutingRule
	lastRuleTop     int
	lastRuleEnd     int
	serversList     listState
	serverItems     []serverListItem
	subsRev         uint64 // subscriptions as the cards show them
	serverRowsRev   uint64 // server rows as the picker shows and searches them
	serverFoldRev   uint64
	mainServerModel serverListModel
	ruleDestModel   serverListModel
	pickerParent    func() *mygo.Window
	openRuleDialog  func(mygo.OpenDialogOptions) ([]string, error)

	// My Servers (local_servers.go).
	movableSubs       bool                    // the daemon keeps an order of subscriptions
	subscriptionOrder orderedList             // subscriptions_order.go
	movableServers    bool                    // the daemon keeps an order of the servers in a subscription
	serverOrders      map[string]*orderedList // by subscription, those with a move or a removal on its way; servers_order.go
	localServers      bool                    // the daemon can import, duplicate and edit servers
	serverEdits       map[serverKey]*serverEdit
	serverRename      serverRenameState
	holdServerEdits   bool // tests drive saves themselves
	panelHidden       func() bool
	openServerDialog  func(mygo.OpenDialogOptions) ([]string, error)

	onHeight func(float32) // tells the window how tall the content is at rest

	version string
	palette palette // the colors of the frame being built, for helpers that format text
}

func newApp(d pb.DaemonServiceClient, binary string) *app {
	a := &app{
		uiRevision:     ui.NewSignal(uint64(0)),
		uiFrame:        ui.NewSignal(uint64(0)),
		uiStatus:       ui.NewSignal(uint64(0)),
		uiClock:        ui.NewSignal(uint64(0)),
		uiTraffic:      ui.NewSignal(uint64(0)),
		uiSubs:         ui.NewSignal(uint64(0)),
		uiFavs:         ui.NewSignal(uint64(0)),
		uiRules:        ui.NewSignal(uint64(0)),
		uiLatency:      ui.NewSignal(uint64(0)),
		uiHover:        ui.NewSignal(uint64(0)),
		uiIcons:        ui.NewSignal(uint64(0)),
		uiMenu:         ui.NewSignal(uint64(0)),
		uiNotices:      ui.NewSignal(uint64(0)),
		uiUpdates:      ui.NewSignal(uint64(0)),
		uiChecks:       ui.NewSignal(uint64(0)),
		uiTexts:        map[*string]*ui.Signal[string]{},
		d:              d,
		binary:         binary,
		disconnectQuit: true,
		post:           func(fn func()) { fn() },
		async:          func(fn func()) { go fn() },
		natural:        map[string]float32{},
		closed:         map[mainLook]float32{},
		pend:           newPending(),
		swipes:         map[string]*swipe{},
		apps:           newAppInfos(),
		siteIcons:      siteIcons{known: map[string]*ui.Bitmap{}, settled: map[string]bool{}},
		latency:        map[serverKey]int64{},
		latencyAt:      map[serverKey]int64{},
		testing:        map[serverKey]bool{},
		latencyGen:     map[serverKey]uint64{},
		favourites:     map[string]bool{},
		favouriteMeta:  map[string]favouriteMeta{},
		collapsedSubs:  map[string]bool{},
		rulesMetas:     map[string]ruleMeta{},
		warmed:         map[pagePath]bool{},
		lastRuleTop:    -1,
		lastRuleEnd:    -1,
		lastServerTop:  -1,
		version:        version,
	}
	a.installRouter()
	a.initSubscriptionOrder()
	a.initRuleOrder()
	// rulesPanelRows binds the rules list's key and labels to the items of the
	// list it is about to build.
	a.serversList.Key = func(i int) any {
		if a.isFastestArea(i) {
			return fastestAreaKey
		}
		if i < 0 || i >= len(a.serverItems) {
			return nil
		}
		return serverItemKey(a.serverItems[i])
	}
	a.serversList.Header = func(i int) bool {
		return i >= 0 && i < len(a.serverItems) && a.serverItems[i].group != nil
	}
	a.serversList.Label = func(i int) string {
		if a.isFastestArea(i) {
			return "Fastest server"
		}
		if i < 0 || i >= len(a.serverItems) {
			return ""
		}
		it := a.serverItems[i]
		if it.group != nil {
			return it.group.name
		}
		_, title, _ := serverDisplay(it.srv)
		return title
	}
	return a
}

// rpcTimeout bounds one daemon call; fetching a subscription can take a while.
const rpcTimeout = 90 * time.Second

func rpc() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), rpcTimeout)
}

// quitTimeout bounds the disconnect a quit sends: the daemon answers on a local socket in
// milliseconds, and a quit must never hang on one that doesn't answer at all.
const quitTimeout = 2 * time.Second

// fail tells the person what went wrong with an action.
func (a *app) fail(prefix string, err error) {
	action := strings.TrimSuffix(prefix, ": ")
	recordFailure(action, err.Error())
	hint := inlineHint(err, "try again in a moment")
	if isConnectionDrop(err) {
		a.notifyError(hint)
		return
	}
	a.actionError(action, hint)
}

// ---- state from the daemon ----

// applyStatus takes a status from the stream and refetches the lists when something they
// show changed.
// sameStatus compares what the views show; uptime and traffic counters change
// without telling them anything, and the traffic stream has its own signal.
func sameStatus(old, next *pb.Status) bool {
	if old == nil || next == nil {
		return old == next
	}
	a, b := proto.Clone(old).(*pb.Status), proto.Clone(next).(*pb.Status)
	a.UptimeSeconds, b.UptimeSeconds = 0, 0
	a.OutboundTraffic, b.OutboundTraffic = nil, nil
	return proto.Equal(a, b)
}

func (a *app) applyStatus(st *pb.Status) {
	previousStatus := a.status
	if msg := st.GetLastError(); msg != "" && msg != previousStatus.GetLastError() {
		recordFailure("Connection", msg)
	}
	if st.GetLastError() == "" && (st.GetXrayRunning() || !st.GetSettings().GetPower()) {
		// Really gone, not just between two tries: the same error later is news again.
		a.dismissed = ""
	}
	wasReachable := a.reachable
	defer func() {
		// A daemon that answers again changes what shows, even with the status it had:
		// until then the page had the servers' card whether there were servers or not.
		if previousStatus == nil || previousStatus == st || !sameStatus(previousStatus, st) || !wasReachable {
			a.refreshStatus()
		}
	}()
	wasOn := a.connected()
	previousConnection := a.connectionIdentity()
	a.reachable = true
	a.clearStartError()
	a.status = st
	a.localProxy.follow(st) // before observeUpdates, which may ask the app feed
	if previousConnection != a.connectionIdentity() {
		a.connection.checked = false
		a.connection.generation++
	}
	if !st.GetServiceInstalled() {
		a.disableConnectOnLaunch()
	}
	if st.GetServiceInstalled() != a.lastServiceInstalled {
		a.lastServiceInstalled = st.GetServiceInstalled()
		a.binary = daemonBinary()
	}
	a.pend.caughtUp()
	a.pend.caughtUpUpdateChannel(st)
	a.checkFastest()
	if !wasReachable {
		a.analyticsRetries = 0
		a.analyticsRetryAt = time.Time{}
		a.sendPendingAnalytics()
	} else if a.pendingAnalytics != nil && a.analyticsSaveFailed &&
		a.analyticsRetries < maxAnalyticsRetries &&
		!a.analyticsRetryAt.IsZero() && !nowTime().Before(a.analyticsRetryAt) {
		a.sendPendingAnalytics()
	}
	a.trackStarConnection()
	if a.connected() && !wasOn {
		a.since = time.Now()
	} else if !a.connected() {
		a.since = time.Time{}
	}
	// The fields on the settings page are only filled while the page isn't being
	// edited: a status arriving mid-typing must not overwrite what was typed.
	if a.path != settingsPath {
		a.syncTextSettings(st.GetSettings())
	}
	if a.refreshRev == 0 || st.Revision != a.refreshRev {
		a.refreshRev = st.Revision
		a.refreshLists()
	}
	a.observeUpdates(st)
	a.maybeConnectOnLaunch()
	a.syncTrayMenu()
}

func (a *app) setUnreachable() {
	hadTraffic := a.down != 0 || a.up != 0
	changed := a.reachable || hadTraffic
	a.connection.checked = false
	a.connection.generation++
	a.reachable = false
	a.localProxy.follow(nil)
	a.refreshRev = 0 // what changes until the next status isn't announced; fetch the lists then
	a.trackStarConnection()
	a.down, a.up = 0, 0
	if changed {
		a.refreshStatus()
	}
	if hadTraffic {
		bump(a.uiTraffic)
	}
	a.refreshServiceState()
	a.syncTrayMenu()
}

// refreshLists fetches subscriptions with their configs, and the rules.
func (a *app) refreshLists() {
	a.listRefresh++
	refresh := a.listRefresh
	a.listsLoading = true
	prevMetas := maps.Clone(a.rulesMetas)
	a.async(func() {
		ctx, cancel := rpc()
		defer cancel()
		subsRes, err := callRPCContext(ctx, func(ctx context.Context) (*pb.ListSubscriptionsResponse, error) {
			return a.d.ListSubscriptions(ctx, &pb.ListSubscriptionsRequest{IncludeConfigs: true})
		})
		if err != nil {
			recordFailure("Load the server list", err.Error())
			a.post(func() {
				if refresh == a.listRefresh {
					a.refreshRev = 0 // let the next status retry even at the same revision
					a.listsLoading, a.listsFailed = false, true
					bump(a.uiSubs)
				}
			})
			return
		}
		movable := subsRes.GetSupportsMovingSubscriptions()
		subs := subsRes.GetSubscriptions()
		if !movable {
			subs = localFirst(subs) // this daemon lists them by age, whatever the person wants
		}
		incompleteSubs := make(map[string]bool, len(subsRes.GetFailedSubscriptionIds()))
		for _, id := range subsRes.GetFailedSubscriptionIds() {
			incompleteSubs[id] = true
		}
		reportsFailedSubs := subsRes.GetReportsFailedSubscriptions()
		totalServers := 0
		subErrors := make(map[string]string)
		for _, s := range subs {
			totalServers += len(s.GetConfigs())
			if s.LastError != "" {
				subErrors[s.Id] = s.LastError
			}
		}
		servers := make([]server, 0, totalServers)
		byKey := make(map[serverKey]server, totalServers)
		for _, s := range subs {
			for _, cfg := range s.GetConfigs() {
				k := serverKey{s.Id, cfg.Id}
				flag, title, detail := serverTitle(cfg.GetName())
				srv := server{
					key:     k,
					subName: s.Name,
					cfg:     cfg,
					flag:    flag,
					title:   title,
					detail:  detail,
					search:  serverSearchTextParts(cfg.GetName(), s.Name, cfg, flag, title, detail),
				}
				servers = append(servers, srv)
				byKey[k] = srv
			}
		}

		rulesRes, rerr := callRPCContext(ctx, func(ctx context.Context) (*pb.ListRoutingRulesResponse, error) {
			return a.d.ListRoutingRules(ctx, &pb.ListRoutingRulesRequest{})
		})
		var rules []*pb.RoutingRule
		var metas map[string]ruleMeta
		if rerr != nil {
			recordFailure("Load the rules", rerr.Error())
		} else {
			rules = rulesRes.GetRules()
			metas = make(map[string]ruleMeta, len(rules))
			for _, r := range rules {
				if m, ok := prevMetas[r.RuleTag]; ok && m.matches(r) {
					metas[r.RuleTag] = m
				} else {
					metas[r.RuleTag] = buildRuleMeta(r)
				}
			}
		}

		a.post(func() {
			if refresh != a.listRefresh {
				return
			}
			first := !a.listsLoaded || a.listsFailed
			a.listsLoaded, a.listsLoading, a.listsFailed = true, false, false
			if first {
				bump(a.uiSubs) // an empty list now means there are no servers
			}
			if rerr != nil {
				a.refreshRev = 0 // the rules are still to come: the next status retries
			}
			a.localServers = subsRes.GetSupportsLocalConfigs()
			if a.movableSubs != movable {
				a.movableSubs = movable
				bump(a.uiSubs)
			}
			if listed := subscriptionIDs(subs); movable {
				if order := a.subscriptionOrder.fetched(listed); !slices.Equal(order, listed) {
					subs = arrange(subs, order, (*pb.Subscription).GetId)
					servers = arrange(servers, order, serverSubscription)
				}
			}
			if on := subsRes.GetSupportsMovingConfigs(); a.movableServers != on {
				a.movableServers = on
				bump(a.uiSubs)
			}
			subs, servers = a.fetchedServerOrders(subs, servers)
			a.reconcileFavourites(subs, incompleteSubs, reportsFailedSubs)
			// A status revision refetches the lists even when nothing in them
			// changed. Only wake their views when the data actually differs.
			if !sameSubscriptions(a.subscriptions.subscriptions, subs, a.subscriptions.errors, subErrors) {
				rowsChanged := !sameServerRows(a.subscriptions.servers, servers, a.subscriptions.errors, subErrors)
				previousConnection := a.connectionIdentity()
				rotatedContent := false
				forgetLatency := func(k serverKey) {
					delete(a.latency, k)
					delete(a.latencyAt, k)
					if a.latencyGen == nil {
						a.latencyGen = map[serverKey]uint64{}
					}
					a.latencyGen[k]++
					rotatedContent = true
				}
				for k := range a.subscriptions.byKey {
					if _, ok := byKey[k]; !ok {
						forgetLatency(k) // it can come back with other content
					}
				}
				for _, s := range servers {
					old, ok := a.subscriptions.byKey[s.key]
					if !ok {
						continue
					}
					oldContent, newContent := old.cfg.GetContentId(), s.cfg.GetContentId()
					if oldContent == "" || newContent == "" || oldContent == newContent {
						continue
					}
					forgetLatency(s.key)
				}
				a.subscriptions.subscriptions = subs
				a.subscriptions.servers = servers
				a.subscriptions.byKey = byKey
				if len(servers) == 0 {
					a.stopFastest() // the page that says so has no place for a search, or its Stop
				}
				if st := &a.subscriptionPage; st.refreshFailed {
					for _, sub := range subs {
						if sub.Id == st.id && sub.CheckedAtMs > st.refreshCheckedAt {
							st.err = ""
							st.refreshFailed = false
						}
					}
				}
				a.subscriptions.errors = subErrors
				a.subsRev++
				if rowsChanged {
					a.serverRowsRev++
				}
				for _, s := range servers {
					if r := s.cfg.GetLatency(); a.newerLatency(s.key, r.GetTestedAtMs()) && !a.testing[s.key] {
						a.recordLatency(s.key, r)
					}
				}
				if rotatedContent {
					bump(a.uiLatency)
				}
				if previousConnection != a.connectionIdentity() {
					a.connection.checked = false
					a.connection.generation++
					a.refreshStatus()
				}
				a.trackStarConnection()
				bump(a.uiSubs)
			}
			if rerr == nil {
				if movable := rulesRes.GetSupportsMovingRules(); a.movableRules != movable {
					a.movableRules = movable
					bump(a.uiRules)
				}
				if listed := ruleTags(rules); !slices.Equal(a.ruleOrder.fetched(listed), listed) {
					rules = arrange(rules, a.ruleOrder.order(), (*pb.RoutingRule).GetRuleTag)
				}
			}
			if rerr == nil && !sameRules(a.rules.rules, rules) {
				a.rules.rules = rules
				a.rulesMetas = metas
				a.rulesRev++
				if r := a.ruleByTag(a.ruleReview.original); r != nil {
					a.ruleReview = decodeRule(r)
					a.ruleReview.more = true
				}
				for tag := range a.swipes {
					if _, ok := metas[tag]; !ok {
						delete(a.swipes, tag)
					}
				}
				a.prefetchAppIcons()
				a.loadSiteIcons()
				bump(a.uiRules)
			}
			a.validateMenu()
			a.syncTrayMenu()
			a.maybeConnectOnLaunch()
		})
	})
}

// sameSubscriptions reports whether a refetch brought the same subscriptions,
// configs and errors, so the lists that show them need no rebuild.
func sameSubscriptions(old, next []*pb.Subscription, oldErrors, nextErrors map[string]string) bool {
	if len(old) != len(next) || !maps.Equal(oldErrors, nextErrors) {
		return false
	}
	for i := range old {
		if !proto.Equal(old[i], next[i]) {
			return false
		}
	}
	return true
}

// sameServerRows reports whether the server rows a picker shows and searches
// are unchanged, so a latency- or usage-only refetch need not rebuild them.
func sameServerRows(old, next []server, oldErrors, nextErrors map[string]string) bool {
	if len(old) != len(next) || !maps.Equal(oldErrors, nextErrors) {
		return false
	}
	for i := range old {
		a, b := old[i], next[i]
		if a.key != b.key || a.subName != b.subName || a.flag != b.flag ||
			a.title != b.title || a.detail != b.detail || a.search != b.search {
			return false
		}
	}
	return true
}

// sameRules reports whether a refetch brought the same routing rules.
func sameRules(old, next []*pb.RoutingRule) bool {
	if len(old) != len(next) {
		return false
	}
	for i := range old {
		if !proto.Equal(old[i], next[i]) {
			return false
		}
	}
	return true
}

// watchTraffic streams speeds while the panel is open.
func (a *app) watchTraffic() {
	a.stopTraffic()
	ctx, cancel := context.WithCancel(context.Background())
	a.trafficCancel = cancel
	a.async(func() {
		// Every post invalidates the window. Keep equal samples (including
		// repeated zeroes and stream-error resets) off the UI queue.
		var lastDown, lastUp uint64
		sent := false
		publish := func(down, up uint64) {
			if sent && down == lastDown && up == lastUp {
				return
			}
			sent, lastDown, lastUp = true, down, up
			a.post(func() { a.down, a.up = down, up; bump(a.uiTraffic) })
		}
		for ctx.Err() == nil {
			stream, err := a.d.WatchTraffic(ctx, &pb.WatchTrafficRequest{IntervalMs: 1000}, grpc.WaitForReady(false))
			if err == nil {
				for {
					res, err := stream.Recv()
					if err != nil {
						break
					}
					publish(res.DownlinkBps, res.UplinkBps)
				}
			}
			publish(0, 0)
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	})
}

func (a *app) stopTraffic() {
	if a.trafficCancel != nil {
		a.trafficCancel()
		a.trafficCancel = nil
	}
}

// ---- actions ----

// connected reports whether masir is on and the daemon agrees.
func (a *app) connected() bool {
	return a.status != nil && a.status.Settings.GetPower() && a.status.XrayRunning
}

// switchOn is where the power switch stands: the person's own choice from the moment they
// make it, whatever the daemon is still doing about it, else what runs.
func (a *app) switchOn() bool {
	if on, ok := a.pend.power.get(); ok {
		return on
	}
	return a.connected() || a.connectFailed()
}

// connectFailed reports that masir is on but couldn't start, and the daemon is trying again
// on its own. The switch stands at on then: the next click has to end the tries.
func (a *app) connectFailed() bool {
	return a.reachable && a.wantsOn() && !a.connected() && a.status.LastError != ""
}

// powerSettling reports that the person just moved the switch and the daemon is still
// within the time a toggle normally takes. The state they chose shows meanwhile: a
// "Connecting…" that is gone in a blink reads as a delay.
func (a *app) powerSettling() bool {
	_, pending := a.pend.power.get()
	return pending && !a.powerSlow
}

// running reports whether the person asked for masir on, whatever Xray says yet.
func (a *app) wantsOn() bool { return a.status != nil && a.status.Settings.GetPower() }
