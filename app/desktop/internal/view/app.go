// Package view builds the desktop's native interface. It reads sessions through
// the source interface; nothing here knows whether a row is managed, collected
// on this machine, or collected on another one.
package view

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
)

// sidebarWidthMin leaves room for session titles and their status marks.
const sidebarWidthMin float32 = 300

// All inspectors share one adjustable split. Nested lists divide the right pane.
const (
	fileSplitDefault       float32 = 64
	fileDrawerWidthDefault float32 = 280
	fileDrawerWidthMin     float32 = 200
	fileDrawerWidthMax     float32 = 380
)

// App is the window's state.
type App struct {
	tabs        sessionTabs
	tracePane   *sessionTrace
	btw         *btwQuestion
	reviews     reviewState
	src         source.Source
	win         *mygo.Window
	completions completionState
	results     resultState
	actionForms map[actionKey]*actionForm

	// Sidebar controls and the last list read. theme is the color palette,
	// remembered by the source across launches.
	sidebarCollapsed bool
	paperSidebarOpen bool
	paper            paperReading
	readingSession   string

	theme         string
	mode          int
	engineChoices []string
	statusChoices []string
	query         string
	// bubbleStyle is the user bubble's look ("gray" for the neutral one,
	// anything else the palette's tint), from the source's saved prefs.
	bubbleStyle             string
	display                 source.DisplayPreferences
	savingWorkspaceDefaults bool
	savingDisplay           bool
	displayError            string
	// headerDetail says the one-line header has its facts section unfolded:
	// the model's rate card, the token ledger and the working directory.
	headerDetail bool
	// headerAutoHide keeps the header's toolbar hidden until the pointer is
	// over the header; the ··· menu toggles it and the prefs remember it.
	headerAutoHide bool
	// The home list's own scoping: which machine's sessions it shows ("" is
	// every machine, homeLocal is this one, anything else a remote name), the
	// chosen workspaces, and whether the older-than-a-month
	// rows are unfolded. machines is the last fleet reading, for the picker's
	// online marks; the picker falls back to the names the rows carry.
	homeMachine         string
	workspaceChoices    []string
	homeOlder           bool
	homePinnedCollapsed bool
	machines            []model.Machine
	// windowChoice limits either sidebar view by the last update time.
	windowChoice  string
	filterSection string
	island        agentIsland
	board         *agentBoard
	family        familyCache
	suggestion    *promptSuggestion
	switchRows    []model.Session // stable keyboard targets while the session switcher is open
	// pickOpen names the select whose panel is open; pickQuery is its search
	// text, and pickIndex the row the keyboard is on. One select opens at a
	// time, so the three live here rather than in each caller.
	pickOpen       string
	pickReturn     string
	pickQuery      string
	pickIndexQuery string
	pickIndex      int
	// pickReveal asks the next frame to scroll the highlighted row into
	// view, so the keyboard can walk a list taller than its panel.
	pickReveal int
	// searching shows the search field in place of its row in the sidebar;
	// an empty sidebar is the calmer list, as in the reference client.
	searching       bool
	includeMessages bool
	switchList      ui.ListState
	messageSearch   *messageSearch
	sessions        []model.Session
	// treeCache keeps the last filtered rows and their tree. Rebuilding them
	// per frame repeats a grouping and sort that only a new list, workspace
	// registry, filter, or mode can change. The revisions move whenever the
	// list or the registry is replaced.
	homeList        ui.ListState
	treeCache       sidebarTreeCache
	sessionsRev     uint64
	workspacesRev   uint64
	workspaces      []source.Workspace
	workspaceGroups []source.WorkspaceGroup
	listErr         string
	// listErrDetail keeps the daemon's raw failure behind the tooltip, so the
	// line in the window can say what happened without the protocol noise.
	listErrDetail string
	refreshing    bool
	loadingList   bool
	started       bool
	awaitingLocal bool
	firstImport   bool
	refreshCancel context.CancelFunc
	refreshGen    int
	status        string
	// edit is the small inline form above the tree: renaming a session or a
	// workspace, or giving a directory a workspace name.
	edit               *inlineEdit
	uiErr, uiErrAction string

	// settings is the settings page, shown in place of a session. It owns its
	// data so opening and closing it does not disturb the list.
	settings        *settingsState
	settingsQuotas  map[string]*settingsQuotas
	quotaRefreshCtx context.Context
	quotaReads      map[quotaKey][]quotaCallback
	quotaOpen       bool

	// recap is the session review page, shown in place of a session. It reads
	// its own turns, so it neither disturbs the open conversation nor needs
	// the reader to pick one first.
	recap           *recapState
	recapReturn     *recapState
	assistant       *assistantState
	assistantReturn *assistantState
	assistantDrafts map[string]map[string]*string // host ID, then thread ID

	// newChat is the new-conversation window shown in place of a session.
	// engines is what this machine's CLIs offer, updated by the daemon inventory feed.
	newChat   *newChatState
	newDrafts []*newChatState
	// shells are the sessions this window is starting. Their rows and first
	// messages show before the source has the session, so a new conversation
	// opens at once; each one is replaced when its real row arrives.
	shells         []*shellSession
	shellSeq       int
	engines        []source.EngineInfo
	enginesLoaded  bool
	enginesProbed  bool
	enginesDirty   bool
	remoteCatalog  *reviewCatalog
	remoteMachine  string
	enginesLoading bool
	enginesErr     string

	// The selection and what has been opened this run. A price is known
	// only for a session opened since the app started.
	selected        string
	readAt          map[string]time.Time
	deferredReadKey string
	deferredReadAt  time.Time
	detail          *model.Detail
	details         map[string]*model.Detail
	recent          *recentSessions
	costs           map[string]model.CostSummary
	// liveTurns remembers which turn of each session is running, with a short
	// grace on the way out, so a list row that lags a status change cannot
	// flip the fold between frames.
	liveTurns map[string]*liveTurnState
	expanded  map[string]bool
	terminals map[string]*sessionTerminal
	// showAll is a branch the user explicitly opened past the first few
	// sessions. Missing means the branch still lists only those few.
	showAll   map[string]bool
	detailErr string
	// detailLoading says a transcript is being read off the UI thread, so
	// the pane shows a line instead of the "choose a session" empty state.
	detailLoading    bool
	conversationFeed *conversationFeed
	// reading names the sessions whose transcript is being read outside the
	// window feed, so one push does not start the same read twice.
	reading map[string]bool

	chat       *ui.ListState
	chatOwner  string
	chatPlaces []chatPlace
	tree       ui.ScrollState
	// treeScrolls keeps each sidebar arrangement's own place. Switching
	// between the active list and the workspace tree returns to where that
	// list was scrolled, rather than carrying one offset into the other.
	treeScrolls map[int]*ui.ScrollState
	// locateKey is the row 「在工作空间中定位」 marked in the workspace tree;
	// locateReveal asks the next frame to scroll that row into view.
	locateKey    string
	locateReveal string
	// sidebarHint explains why a locate could not show its row, without
	// changing the filters that hid it.
	sidebarHint string
	// layoutWidth is the width of the last frame, so actions triggered from a
	// menu can apply the frame's own sidebar visibility rules.
	layoutWidth float32
	// homeMenus keeps each active-list row's menu open state across frames.
	// The row keeps its anchor while its menu is open, even after the pointer
	// moves off the row and into the menu.
	homeMenus map[string]*bool
	// scrollToLast opens the conversation at the newest message unless
	// returning to a saved position or following an explicit link.
	scrollToLast bool

	// Composer. sessionModel and sessionEffort are what the session says; a
	// choice that differs from them is a change to send, not the default.
	// drafts keeps the unsent text of every session this run has visited, so
	// switching away and back does not lose it.
	draft                 string
	drafts                map[string]string
	attachments           []string
	attachmentsScroll     ui.ScrollState
	attachmentsFileScroll ui.ScrollState
	attachmentsScrollKey  string
	attachmentDrafts      map[string][]string
	failedSends           map[string][]outgoingMessage
	imageSendIDs          map[string]imageSendIdentity
	modelChoice           string
	effortChoice          string
	sessionModel          string
	sessionEffort         string
	sending               map[string]bool
	inflight              map[string]bool
	// pending are the messages queued behind running turns, in the order they
	// were sent. The conversation shows each one, and can move it into the running
	// turn, take it back for editing, or delete it.
	pending                   []pendingSend
	pendingRevision           uint64
	queueReadKey              string
	approvalKey, approvalMode string
	approvalManaged           string
	approvalOptions           []string
	approvalEdit              *approvalEditor
	queueReadID               uint64
	// echo is a message the composer just sent that the transcript has not
	// received yet. It is drawn as the user's own bubble with a sending mark,
	// so a send never looks lost while another process resumes or a remote
	// machine catches up.
	echo map[string]echoMessage
	// sentTurns names the turns this window sent. Only those can be pulled back
	// into the composer when another writer refuses to let them start; a turn
	// another client started is left alone.
	sentTurns map[string]bool
	// copied remembers what a copy control just put on the clipboard, so the
	// control can flash its check; entries age out after copiedFlash.
	copied map[string]time.Time
	// unsentTurns holds the turns whose message went back to the composer. They
	// stay in the transcript for other clients but are left out of the
	// conversation here.
	unsentTurns map[string]bool
	// steering and pendingBusy name the queued turn an action is working on,
	// so only that row shows 处理中….
	steering    string
	pendingBusy string
	// stopping names the session whose running turn this window is stopping.
	stopping map[string]bool
	// images caches decoded pictures shown in user messages, by path.
	images       map[string]cachedImage
	imageUse     uint64
	imageFrame   uint64
	imageInFrame bool
	lightbox     *imageLightbox
	// diagrams caches rendered mermaid blocks, keyed by the source.
	diagrams  map[string]*diagram
	diagramMu sync.Mutex
	// slash is the skill menu behind a command typed at the start of a
	// composer: the highlighted row, the command text it belongs to, and
	// whether Escape hid it. slashCaret is where the next frame puts the
	// caret after an inserted command; 0 means no command was just inserted.
	slash       slashState
	slashCaret  int
	quotes      []draftQuote
	quoteDrafts map[string][]draftQuote
	annotations annotationPanel
	// history is each session's sent prompts and whether its composer is still
	// fresh, for Up and Down in the composer.
	history map[string]*promptHistory
	sendErr string
	receipt string
	// quota is the tip /usage showed for a composer's agent, nil when closed.
	quota *quotaTip
	// watching counts the work started with go, so a test can wait for it
	// instead of sleeping. Waiting also applies the updates that work posted;
	// see mainWait.
	watching mainWait
	// followOnce starts the background reader that keeps the list and the open
	// session current without a manual refresh.
	followOnce sync.Once
	// selMu guards selKey, which the poll goroutine reads while the window
	// thread changes it.
	selMu  sync.RWMutex
	selKey string
	// mainGID is the goroutine that owns the state while there is no window.
	// With a window mygo's loop plays that part; without one, as in tests, it
	// is the goroutine that created the app, and work started with go hands
	// its updates over through onMain instead of writing them itself.
	mainGID uint64
	// pendingMain holds updates posted by goroutines that do not own the
	// state. The owner applies them at its next frame or wait.
	pendingMainMu sync.Mutex
	pendingMain   []func()

	sidebarWidth       float32
	md                 markdown.Options
	mdKey              string
	filePane           *filePanel
	fileSplit          float32
	fileDrawerWidth    float32
	fileDrawerMain     float32
	fileDrawerLastMain float32
	fileDrawerTotal    float32
	fileWatch          *filePanelWatch
	imageWatch         *imageSnapshot
	fileStatCache      *localFileStatCache
	fileRequest        uint64
	composerGit        *composerGit
	toolbox            sessionToolbox
	diffs              map[string]*editor.DiffState
}

// New creates the app, reads the session list, and opens the most recent
// session so the first frame shows both the tree and what a session looks like.
// Tests use it; the desktop uses NewDeferred so a slow daemon cannot delay the
// window.
func New(src source.Source) *App {
	a := newApp(src)
	a.loadSync()
	return a
}

// NewDeferred creates the app without reading anything. Start loads the list
// once the window exists.
func NewDeferred(src source.Source) *App {
	a := newApp(src)
	if initial, ok := src.(interface{ FirstSessionLoad() bool }); ok {
		a.firstImport = initial.FirstSessionLoad()
	}
	return a
}

func newApp(src source.Source) *App {
	a := &App{
		src:              src,
		chat:             &ui.ListState{},
		paper:            newPaperReading(src),
		theme:            normalizePalette(src.Theme(context.Background())),
		mode:             modeHome,
		details:          map[string]*model.Detail{},
		liveTurns:        map[string]*liveTurnState{},
		reading:          map[string]bool{},
		readAt:           map[string]time.Time{},
		costs:            map[string]model.CostSummary{},
		expanded:         map[string]bool{},
		showAll:          map[string]bool{},
		drafts:           map[string]string{},
		attachmentDrafts: map[string][]string{},
		imageSendIDs:     map[string]imageSendIdentity{},
		quoteDrafts:      map[string][]draftQuote{},
		sending:          map[string]bool{},
		inflight:         map[string]bool{},
		stopping:         map[string]bool{},
		echo:             map[string]echoMessage{},
		sentTurns:        map[string]bool{},
		unsentTurns:      map[string]bool{},
		images:           map[string]cachedImage{},
		history:          map[string]*promptHistory{},
		diffs:            map[string]*editor.DiffState{},
		sidebarWidth:     sidebarWidthMin,
		fileSplit:        fileSplitDefault,
		fileDrawerWidth:  fileDrawerWidthDefault,
		effortChoice:     "默认",
		treeScrolls:      map[int]*ui.ScrollState{},
	}
	a.mainGID = goroutineID()
	a.watching.app = a
	a.completions.seen = make(map[[2]string]bool)
	if prefs, ok := src.(displayPrefs); ok {
		a.display = prefs.DisplayPreferences()
		if a.display.Workspace.StartInWorkspaces {
			a.mode = int(tree.ByWorkspace)
		}
	}
	if prefs, ok := src.(bubblePrefs); ok {
		a.bubbleStyle = prefs.BubbleStyle()
	}
	if prefs, ok := src.(islandPrefs); ok {
		a.island.enabled = prefs.AgentIsland()
	}
	if prefs, ok := src.(headerPrefs); ok {
		a.headerAutoHide = prefs.HeaderAutoHide()
	}
	if prefs, ok := src.(completionPrefs); ok {
		a.completions.unread = prefs.UnreadCompletions()
		for _, e := range a.completions.unread {
			a.completions.seen[[2]string{e.Session, e.TurnID}] = true
		}
	}
	return a
}

// loadSync fills the app on the calling goroutine, for tests and for a caller
// that has no window to show first.
func (a *App) loadSync() {
	a.refreshSync()
	a.openFirstSession()
}

// Attach gives the app its window, for updates from a running turn, and
// starts the reader that follows what other processes write to the store.
func (a *App) Attach(win *mygo.Window) {
	a.win = win
	// The composer's model list is the session's engine's catalog, so it is
	// read once the window exists rather than only for a new conversation.
	a.loadEngines()
	win.OnFileDrop(func(e *mygo.FileDropEvent) {
		a.onMain(func() {
			switch {
			case a.newChat == nil:
				a.addAttachments(e.Paths)
			case a.newChat.canAttach():
				a.addAttachmentsTo(&a.newChat.Attachments, e.Paths)
			}
			win.Invalidate()
		})
	})
	a.attachIsland()
	a.startCompletions(win)
	a.startSettingsQuotas(win)
	a.startRecentSessions()
	win.OnClosed(a.stopRecentSessions)
	win.OnClosed(func() {
		if a.refreshCancel != nil {
			a.refreshGen++
			a.refreshCancel()
		}
	})
	win.OnClosed(a.rememberPaperPlace)
	win.OnClosed(a.stopConversationFeed)
	win.OnClosed(a.tabs.stopPreview)
	win.OnClosed(a.closeBoard)
	win.OnClosed(a.closeBTW)
	win.OnClosed(a.stopMessageSearch)
	win.OnClosed(a.clearTurnResults)
	win.OnClosed(a.closeTerminals)
	win.OnClosed(func() {
		a.syncFileWatch(nil)
		a.syncImageWatch(nil)
		a.syncComposerGit("")
	})
	a.syncConversationFeed()
	a.followOnce.Do(func() {
		go a.follow()
		go a.followQueued()
		go a.followReviews()
	})
}

// refreshSync reads the list on the calling goroutine. It is used at startup
// and right after a send, when the selection may have moved to a new key.
func (a *App) refreshSync() {
	sessions, err := a.src.List(context.Background())
	a.status = a.src.Status()
	if err != nil {
		a.setListErr("读取 session 列表失败，稍后会自动重试", err.Error())
		return
	}
	a.setListErr("", "")
	a.setSessions(sessions)
	if list, err := a.src.Workspaces(context.Background()); err == nil {
		a.setWorkspaces(list)
	}
}

// Start reads the list after the window is on screen and opens the most recent
// session, so a daemon that is slow or restarting delays the rows instead of
// keeping the window closed. It is a no-op after the first call.
func (a *App) Start() {
	if a.started {
		return
	}
	a.started = true
	a.awaitingLocal = true
	a.refreshAsync(true)
}

// Either the one-shot list or the first local feed snapshot can finish
// startup. Do not redirect a window already opened through another route.
func (a *App) openFirstSession() {
	a.awaitingLocal = false
	a.loadingList = false
	if a.selected == "" && len(a.sessions) > 0 && a.assistant == nil &&
		a.settings == nil && a.board == nil && a.newChat == nil && a.recap == nil && a.completions.target.Session == "" {
		for i := range a.sessions {
			s := &a.sessions[i]
			if !a.hiddenInSidebar(s) {
				a.openSession(s.Key)
				return
			}
		}
	}
}

func (a *App) retryStartup() {
	if a.refreshCancel != nil {
		a.refreshCancel()
	}
	a.refreshing = false
	a.refreshAsync(true)
}

// refreshAsync rereads the list without blocking the UI thread. The footer's
// refresh button and the first look at the data use this path. openFirst opens
// the newest session once the rows arrive, for a window that started empty.
func (a *App) refreshAsync(openFirst bool) {
	if a.refreshing {
		return
	}
	a.refreshing = true
	a.loadingList = true
	a.refreshGen++
	gen, initial := a.refreshGen, a.awaitingLocal
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	a.refreshCancel = cancel
	go func() {
		defer cancel()
		// A manual refresh should see a session another process just wrote,
		// not just what the last daemon upload left in the store.
		a.src.Refresh(ctx)
		sessions, err := a.src.List(ctx)
		status := a.src.Status()
		// Open the first local chat without waiting for gateway metadata.
		a.onMain(func() {
			// A retry supersedes this read. A local feed that finished first
			// may already hold newer rows than the original list.
			if gen != a.refreshGen || initial && !a.awaitingLocal {
				return
			}
			a.loadingList = false
			a.status = status
			if err != nil {
				a.setListErr("读取 session 列表失败，稍后会自动重试", err.Error())
			} else {
				a.setListErr("", "")
				a.setSessions(sessions)
				if openFirst || initial {
					a.openFirstSession()
				}
			}
		})
		if ctx.Err() != nil {
			a.onMain(func() {
				if gen == a.refreshGen {
					a.refreshing = false
				}
			})
			return
		}
		workspaces, wsErr := a.src.Workspaces(ctx)
		groups, groupsErr := a.src.WorkspaceGroups(ctx)
		machines, _ := a.src.Machines(ctx)
		a.onMain(func() {
			if gen != a.refreshGen {
				return
			}
			a.refreshing = false
			if wsErr == nil {
				a.setWorkspaces(workspaces)
			}
			if groupsErr == nil {
				a.setWorkspaceGroups(groups)
			}
			if machines != nil {
				a.machines = machines
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func (a *App) session(key string) (model.Session, bool) {
	for _, s := range a.sessions {
		if s.Key == key {
			return s, true
		}
	}
	if d, ok := a.details[key]; ok {
		return d.Session, true
	}
	if e := a.completions.target; e.Session != "" && e.Session == key {
		return model.Session{
			Key: key, Title: e.Title, Machine: e.Machine, Updated: e.FinishedAt,
			Remote: strings.HasPrefix(key, "r:"),
		}, true
	}
	return model.Session{}, false
}

// sidebarCacheFor bounds how long the filtered rows may outlive a change only
// the clock makes: the activity window moves as time passes.
const sidebarCacheFor = 30 * time.Second

// sidebarTreeCache is the last filtered list and its tree, with the inputs
// that produced them.
type sidebarTreeCache struct {
	valid                        bool
	at                           time.Time
	query, window                string
	engines, statuses, workspace []string
	machine                      string
	mode                         int
	sessions, workspaces         uint64
	timeline                     homeTimeline
	counts                       sidebarCounts
	total, archived              int
	visible                      []model.Session
	roots                        []*tree.Node
}

// modeHome is the sidebar's home list, the flat grouped view; every other
// mode is a tree.Mode.
const modeHome = -1

func (a *App) windowOptions() []string {
	return []string{"不限时间", "1 小时", "3 小时", "1 天", "1 周", "1 个月"}
}

// windowCutoff is the oldest update time the sidebar keeps. A month and
// a week go by the calendar so "1 个月" means the same date last month.
func windowCutoff(choice string, now time.Time) time.Time {
	switch choice {
	case "1 小时":
		return now.Add(-time.Hour)
	case "3 小时":
		return now.Add(-3 * time.Hour)
	case "1 天":
		return now.AddDate(0, 0, -1)
	case "1 周":
		return now.AddDate(0, 0, -7)
	case "1 个月":
		return now.AddDate(0, -1, 0)
	default:
		return time.Time{}
	}
}

func (a *App) engineOptions() []string {
	set := make(map[string]bool, len(a.engineChoices))
	for _, engine := range a.engineChoices {
		set[engine] = true
	}
	for _, s := range a.sessions {
		if s.Engine != "" {
			set[strings.ToLower(s.Engine)] = true
		}
	}
	opts := make([]string, 0, len(set))
	for e := range set {
		opts = append(opts, e)
	}
	sort.Strings(opts)
	return opts
}
