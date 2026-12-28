package main

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/townsendmerino/tack/internal/commands"
	"github.com/townsendmerino/tack/internal/config"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/fluidui"
	"github.com/wailsapp/wails/v3/pkg/fluidui/window"
)

type DesktopApp struct {
	env        ResolvedEnv
	dialOpts   DialOptions
	workspace  string
	skin       string
	stressN    int
	mountCap   int
	wailsApp   *application.App
	mainWindow application.Window

	mu            sync.Mutex
	conn          *Conn
	replaced      chan struct{}
	sessions      []proto.SessionInfo
	activeID      proto.SessionID
	fold          *SessionFold
	usageRows     []proto.UsageRow
	stressItems   []TranscriptItem
	mountedLimit  int
	mountStart    int
	renderedCount int
	promptHist    []string
	histCursor    int

	// UI thread controllers
	ui            *fluidui.UI
	sidebar       *fluidui.Sidebar
	scroller      *fluidui.MessageScroller
	composer      *fluidui.Composer
	ctxInspector  *fluidui.InspectorList
	chgInspector  *fluidui.InspectorList
	todoInspector *fluidui.InspectorList
	usgInspector  *fluidui.InspectorList
	liveThinking  *fluidui.Reasoning
	liveMarkdown  *fluidui.MarkdownView
	liveStream    *liveMarkdownStream
	lastDeltaSync time.Time

	// Reactive bindings
	titleProp       *fluidui.Property[string]
	metaProp        *fluidui.Property[string]
	windowProp      *fluidui.Property[string]
	windowFillProp  *fluidui.Property[float64]
	statusProp      *fluidui.Property[string]
	serverFootProp  *fluidui.Property[string]
	kenFootProp     *fluidui.Property[string]
	pagerVisible    *fluidui.Property[bool]
	pagerLabelProp  *fluidui.Property[string]
	heldVisible     *fluidui.Property[bool]
	cancelVisible   *fluidui.Property[bool]
	atBarVisible    *fluidui.Property[bool]
	atMatches       []proto.CompletionItem
	atStartIdx      int
	paletteOpenProp *fluidui.Property[bool]
	autoConfirmOpen *fluidui.Property[bool]
	ruleDialogOpen  *fluidui.Property[bool]
	ruleInputProp   *fluidui.Property[string]
	ruleTarget      *ApprovalState
	helpDialogOpen  *fluidui.Property[bool]
	helpBodyProp    *fluidui.Property[string]
}

type AppConfig struct {
	Env          ResolvedEnv
	DialOpts     DialOptions
	Workspace    string
	InitialMode  proto.Mode
	AttachID     proto.SessionID
	Skin         string
	StressBlocks int
	MountTail    int
	NoConnect    bool
	ShowInactive bool
	WinX, WinY   int
}

func NewDesktopApp(cfg AppConfig) (*DesktopApp, error) {
	capTail := cfg.MountTail
	if capTail <= 0 {
		capTail = DefaultMountTail
	}
	mode := cfg.InitialMode
	if mode == "" {
		mode = cfg.Env.StartMode
	}
	ws := cfg.Workspace
	if ws != "" {
		if canon, err := ClientWorkspace(ws); err == nil {
			ws = canon
		}
	}
	a := &DesktopApp{
		env:             cfg.Env,
		dialOpts:        cfg.DialOpts,
		workspace:       ws,
		skin:            cfg.Skin,
		stressN:         cfg.StressBlocks,
		mountCap:        capTail,
		mountedLimit:    capTail,
		fold:            NewSessionFold("", cfg.Env.ServerWindow),
		titleProp:       fluidui.NewProperty("tack"),
		metaProp:        fluidui.NewProperty("local only"),
		windowProp:      fluidui.NewProperty("0.0k / 16.4k tok"),
		windowFillProp:  fluidui.NewProperty(0.0),
		statusProp:      fluidui.NewProperty("ready"),
		serverFootProp:  fluidui.NewProperty("connecting…"),
		kenFootProp:     fluidui.NewProperty("ken · off"),
		pagerVisible:    fluidui.NewProperty(false),
		pagerLabelProp:  fluidui.NewProperty(""),
		heldVisible:     fluidui.NewProperty(false),
		cancelVisible:   fluidui.NewProperty(false),
		atBarVisible:    fluidui.NewProperty(false),
		paletteOpenProp: fluidui.NewProperty(false),
		autoConfirmOpen: fluidui.NewProperty(false),
		ruleDialogOpen:  fluidui.NewProperty(false),
		ruleInputProp:   fluidui.NewProperty(""),
		helpDialogOpen:  fluidui.NewProperty(false),
		helpBodyProp:    fluidui.NewProperty(""),
	}
	a.fold.Workspace = ws
	a.fold.Mode = mode

	if cfg.StressBlocks > 0 {
		a.stressItems = SynthesizeStressItems(cfg.StressBlocks)
		a.fold.Title = fmt.Sprintf("Stress transcript (%d blocks, windowed tail %d)", cfg.StressBlocks, capTail)
		a.fold.Model = "qwen3.6-35b-a3b"
		a.fold.Server = "goinfer@nobara"
		a.fold.PromptTokens = 11420
		reused := 9840
		a.fold.ReusedTokens = &reused
		a.fold.Requests = cfg.StressBlocks / 6
		a.fold.ToolCalls = cfg.StressBlocks / 2
		a.fold.StopReason = proto.StopEndTurn
		a.fold.Ledger = map[string]int{
			"history":      5640,
			"retrieved":    2636,
			"instructions": 1890,
			"tools":        1254,
		}
		a.serverFootProp.Set("goinfer@nobara")
		a.kenFootProp.Set("ken · engine")
	} else if !cfg.NoConnect {
		if err := a.connectInitial(cfg.AttachID, mode); err != nil {
			return nil, err
		}
	}
	return a, nil
}

func (a *DesktopApp) connectInitial(attach proto.SessionID, mode proto.Mode) error {
	c, err := Dial(a.env, a.dialOpts, a.handleSocketEvent)
	if err != nil {
		return err
	}
	a.conn = c
	a.replaced = make(chan struct{})
	a.applyCapabilities(c.Init)

	if attach != "" {
		_ = LeaveAuto(c, a.workspace, attach)
		a.activeID = attach
		a.fold = NewSessionFold(attach, a.env.ServerWindow)
		var sub proto.SessionSubscribeResult
		if err := c.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: attach, FromSeq: 0}, &sub); err != nil {
			return fmt.Errorf("subscribe %s: %w", attach, err)
		}
		a.drainInitialReplay(sub.Head, 180*time.Millisecond)
		if a.fold.Workspace != "" {
			a.workspace = a.fold.Workspace
		}
		a.sessions = listWorkspaceTopLevelSessions(c, a.workspace)
	} else {
		// ADR-011: start fresh in the current workspace by default so typing never appends onto an old (or full-window)
		// session, while listing this workspace's earlier sessions in the sidebar for one-click switching.
		var created proto.SessionNewResult
		if err := c.Call(proto.MethodSessionNew, proto.SessionNewParams{
			Workspace: a.workspace,
			Model:     "main",
			Mode:      mode,
			Confirmed: mode == proto.ModeAuto,
		}, &created); err != nil {
			return fmt.Errorf("session/new: %w", err)
		}
		a.activeID = created.Session
		a.fold = NewSessionFold(created.Session, a.env.ServerWindow)
		a.fold.Workspace = a.workspace
		a.fold.Mode = mode
		if err := c.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: created.Session, FromSeq: 0}, nil); err != nil {
			return fmt.Errorf("subscribe new session: %w", err)
		}
		a.drainInitialReplay(1, 100*time.Millisecond)
		a.sessions = listWorkspaceTopLevelSessions(c, a.workspace)
	}

	a.refreshUsageAsync()
	return nil
}

func listWorkspaceTopLevelSessions(c *Conn, workspace string) []proto.SessionInfo {
	var listed proto.SessionListResult
	if err := c.Call(proto.MethodSessionList, proto.SessionListParams{Workspace: workspace}, &listed); err != nil {
		return nil
	}
	return filterTopLevelSessions(listed.Sessions)
}

func (a *DesktopApp) applyCapabilities(init proto.InitializeResult) {
	if init.Capabilities.Ken != "" {
		a.kenFootProp.Set("ken · " + init.Capabilities.Ken)
	} else {
		a.kenFootProp.Set("ken · off")
	}
	if len(init.Capabilities.Servers) > 0 {
		a.serverFootProp.Set(strings.Join(init.Capabilities.Servers, ", "))
	} else {
		a.serverFootProp.Set("daemon v" + init.Daemon.Version)
	}
}

func (a *DesktopApp) drainInitialReplay(wantSeq int64, maxWait time.Duration) {
	if wantSeq <= 0 {
		return
	}
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		a.mu.Lock()
		n := len(a.fold.events)
		got := n > 0 && a.fold.events[n-1].Seq >= wantSeq
		a.mu.Unlock()
		if got {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func filterTopLevelSessions(all []proto.SessionInfo) []proto.SessionInfo {
	out := make([]proto.SessionInfo, 0, len(all))
	for _, s := range all {
		if s.Parent == "" {
			out = append(out, s)
		}
	}
	return out
}

func (a *DesktopApp) Run(showInactive bool, winX, winY int) error {
	started := time.Now()
	wailsApp := application.New(application.Options{
		Name: "Tack",
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
	})
	a.wailsApp = wailsApp

	opts := application.FluidUIWindowOptions{
		Name:         "main",
		Title:        "tack",
		Width:        1280,
		Height:       820,
		MinWidth:     920,
		MinHeight:    580,
		ShowInactive: showInactive,
		KeyBindings: map[string]func(application.Window){
			"cmdorctrl+k": func(application.Window) {
				a.postUI(func() { a.paletteOpenProp.Set(!a.paletteOpenProp.Get()) })
			},
			"cmdorctrl+n": func(application.Window) {
				a.startNewSession()
			},
			"escape": func(application.Window) {
				a.handleEscape()
			},
		},
		Content: window.Content(
			func() fluidui.Element {
				t0 := time.Now()
				el := a.buildRoot()
				slog.Info("tack_desktop_tree_built",
					"build_ms", time.Since(t0).Milliseconds(),
					"since_start_ms", time.Since(started).Milliseconds(),
					"stress_blocks", a.stressN,
					"mount_tail", a.mountCap,
				)
				return el
			},
			window.Skin(a.skin),
			window.WithView(func(v *window.View) {
				a.mu.Lock()
				a.ui = v.UI
				a.mu.Unlock()
			}),
		),
	}
	if winX >= 0 && winY >= 0 {
		opts.InitialPosition = application.WindowXY
		opts.X = winX
		opts.Y = winY
	}
	a.mainWindow = wailsApp.Window.NewFluidUIWindow(opts)

	stopLoops := make(chan struct{})
	defer close(stopLoops)
	go a.statusWatchLoop(stopLoops)

	err := wailsApp.Run()
	a.closeConn()
	return err
}

func (a *DesktopApp) closeConn() {
	a.mu.Lock()
	c := a.conn
	a.conn = nil
	if a.replaced != nil {
		close(a.replaced)
		a.replaced = nil
	}
	a.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
}

func (a *DesktopApp) postUI(fn func()) {
	a.mu.Lock()
	ui := a.ui
	a.mu.Unlock()
	if ui != nil {
		ui.Post(fn)
	}
}

func (a *DesktopApp) statusWatchLoop(stop <-chan struct{}) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	ticks := 0
	for {
		select {
		case <-stop:
			return
		case now := <-tick.C:
			ticks++
			a.mu.Lock()
			busy := a.fold.Phase != ""
			line := a.fold.StatusLine(now)
			c := a.conn
			a.mu.Unlock()
			if busy {
				a.statusProp.Set(line)
			}
			if ticks%10 == 0 && c != nil {
				var st proto.DaemonStatusResult
				if err := c.Call(proto.MethodDaemonStatus, proto.DaemonStatusParams{}, &st); err == nil {
					a.mu.Lock()
					a.fold.OldConfig = st.ConfigStale
					a.fold.Halted = st.Halted
					line2 := a.fold.StatusLine(time.Now())
					a.mu.Unlock()
					a.statusProp.Set(line2)
				}
			}
		}
	}
}

func (a *DesktopApp) handleSocketEvent(p proto.SessionEventParams) {
	a.mu.Lock()
	if p.Session != a.activeID {
		a.mu.Unlock()
		return
	}
	uiReady := a.ui != nil
	a.fold.Apply(p.Event, uiReady)
	thinkingDelta := a.fold.StreamThinking.String()
	textDelta := a.fold.StreamText.String()
	now := time.Now()
	coalesceDelta := p.Event.Type == proto.EvAssistantDelta && now.Sub(a.lastDeltaSync) < 33*time.Millisecond
	if p.Event.Type == proto.EvAssistantDelta && !coalesceDelta {
		a.lastDeltaSync = now
	}
	a.mu.Unlock()

	if !uiReady || coalesceDelta {
		return
	}

	if p.Event.Type == proto.EvAssistantDelta {
		a.postUI(func() {
			a.syncStreamingDeltaOnUI(thinkingDelta, textDelta)
		})
		return
	}

	a.postUI(func() {
		a.syncActiveViewOnUI(p.Event.Type)
	})

	if p.Event.Type == proto.EvTurnEnd {
		a.refreshSessionListAsync()
		a.refreshUsageAsync()
	}
}

func (a *DesktopApp) currentItemsLocked() []TranscriptItem {
	if a.stressN > 0 {
		return a.stressItems
	}
	return a.fold.Items()
}

func (a *DesktopApp) buildRoot() fluidui.Element {
	a.mu.Lock()
	items := a.currentItemsLocked()
	start, end := WindowBounds(len(items), a.mountedLimit)
	a.mountStart = start
	a.renderedCount = len(items)
	slice := items[start:end]
	curMode := string(a.fold.Mode)
	wsBase := filepath.Base(a.fold.Workspace)
	if wsBase == "" || wsBase == "." {
		wsBase = "tack"
	}
	ctxRows := BuildContextInspectorRows(a.fold)
	chgRows := BuildChangesInspectorRows(a.fold.Changes)
	todoRows := BuildTodosInspectorRows(a.fold.Todos)
	usgRows := BuildUsageInspectorRows(a.usageRows)
	sideItems := a.buildSidebarItemsLocked()
	activeSide := string(a.activeID)
	if activeSide == "" && len(sideItems) > 0 {
		activeSide = sideItems[0].Value
	}
	a.syncPropsLocked(len(items), start)
	a.mu.Unlock()

	cb := RenderCallbacks{
		OnApprove:  a.sendApproval,
		OnEditRule: a.openRuleEditor,
	}
	rendered := make([]fluidui.Element, 0, len(slice))
	for i, it := range slice {
		var rPtr **fluidui.Reasoning
		var mPtr **fluidui.MarkdownView
		if i == len(slice)-1 && it.Streaming {
			if it.Kind == BlockReasoning {
				rPtr = &a.liveThinking
			} else if it.Kind == BlockAssistant {
				mPtr = &a.liveMarkdown
			}
		}
		rendered = append(rendered, RenderTranscriptItem(it, cb, rPtr, mPtr))
	}

	sidebar := fluidui.NewSidebar(fluidui.SidebarOptions{
		Width:  236,
		Active: activeSide,
		Items:  sideItems,
		Header: []fluidui.Element{
			fluidui.FlexColumn(
				fluidui.FlexRow(
					fluidui.Text("tack").FontSize(17).Weight(700),
					fluidui.NewBadge(wsBase, fluidui.Secondary),
				).Gap(8),
				fluidui.Button("+ New session").Small().Variant(fluidui.Outline).Fluid().OnClick(a.startNewSession).ID("new-session-btn"),
			).Gap(8).Padding(4),
		},
		Footer: []fluidui.Element{
			fluidui.FlexColumn(
				fluidui.FlexRow(
					fluidui.NewStatusDot(fluidui.StatusDotProps{Tone: fluidui.ToneSuccess, Label: "ken"}),
					fluidui.Text("").BindText(a.kenFootProp).FontSize(12).Muted().Truncate(),
				).Gap(6),
				fluidui.FlexRow(
					fluidui.NewStatusDot(fluidui.StatusDotProps{Tone: fluidui.ToneInfo, Label: "server"}),
					fluidui.Text("").BindText(a.serverFootProp).FontSize(12).Muted().Truncate(),
				).Gap(6),
			).Gap(6).Padding(4),
		},
		OnNavigate: func(val string) {
			a.switchSession(proto.SessionID(val))
		},
	}).NoShrink().ID("sidebar").Into(&a.sidebar)

	modePicker := fluidui.NewSelect(fluidui.SelectProps{
		Value: curMode,
		Options: []fluidui.SelectOption{
			{Value: string(proto.ModePlan), Label: "Mode: plan"},
			{Value: string(proto.ModeAsk), Label: "Mode: ask"},
			{Value: string(proto.ModeEdits), Label: "Mode: edits"},
			{Value: string(proto.ModeAuto), Label: "Mode: auto…"},
		},
		OnChange: a.requestModeChange,
	}).Width(fluidui.Px(138)).NoShrink().ID("mode-select")

	header := fluidui.Card(
		fluidui.FlexRow(
			fluidui.FlexColumn(
				fluidui.Text("").BindText(a.titleProp).FontSize(15).Weight(600).Truncate(),
				fluidui.Text("").BindText(a.metaProp).FontSize(12).Muted().Truncate(),
			).Gap(2).Grow(1).Basis(fluidui.Px(0)),
			modePicker,
			fluidui.Button("⌘K").Small().Variant(fluidui.Outline).NoShrink().OnClick(func() {
				a.paletteOpenProp.Set(true)
			}).ID("palette-btn"),
			fluidui.FlexColumn(
				fluidui.Text("").BindText(a.windowProp).FontSize(12).Weight(600),
				fluidui.NewProgress(0).BindNumber(a.windowFillProp).Width(fluidui.Px(136)),
			).Gap(4).NoShrink(),
		).Gap(10),
	).Padding(10, 12)

	heldBar := fluidui.Card(
		fluidui.FlexRow(
			fluidui.Text("Session held by safety guard for owner review.").FontSize(12).Weight(600).Grow(1),
			fluidui.Button("Release hold").Small().OnClick(a.releaseHold),
		).Gap(8),
	).Padding(8, 12).BindVisible(a.heldVisible)

	pagerBar := fluidui.FlexRow(
		fluidui.Text("").BindText(a.pagerLabelProp).FontSize(12).Muted().Grow(1),
		fluidui.Button(fmt.Sprintf("Load %d earlier", PageStep)).Small().Variant(fluidui.Outline).OnClick(a.prependOlderPage).ID("load-earlier-btn"),
		fluidui.Button("Latest tail").Small().Variant(fluidui.Ghost).OnClick(a.resetToLatestTail).ID("reset-tail-btn"),
	).Gap(8).Padding(4, 10).BindVisible(a.pagerVisible)

	scroller := fluidui.NewMessageScroller(fluidui.MessageScrollerOptions{
		Follow:   true,
		Gap:      10,
		Padding:  fluidui.AllEdges(12),
		MaxWidth: 760,
		Flex:     &fluidui.FlexStyle{Grow: 1},
		Messages: rendered,
	}).ID("transcript").Into(&a.scroller)

	transcriptSlot := fluidui.FlexColumn(scroller).ID("transcript-slot").Grow(1)

	atCompletionSlot := fluidui.FlexRow().Gap(6).Padding(2, 6).ID("at-bar").BindVisible(a.atBarVisible)

	composer := fluidui.NewComposer(fluidui.ComposerProps{
		Placeholder: "Ask about the workspace or request an edit… (@path, /command, ⌘K)",
		Hint:        "Enter sends · Shift+Enter newline · Ctrl+S steers active turn · Esc cancels · a/s/d/e answers approvals",
		SubmitLabel: "Send",
		OnChange:    a.onComposerChange,
		OnSubmit:    a.onComposerSubmit,
		OnKey:       a.onComposerKey,
	}).ID("composer").Into(&a.composer)

	statusBar := fluidui.FlexRow(
		fluidui.Text("").BindText(a.statusProp).FontSize(12).Muted().Truncate().Grow(1),
		fluidui.Button("Cancel turn").Small().Variant(fluidui.Ghost).OnClick(a.cancelTurn).BindVisible(a.cancelVisible).ID("cancel-btn"),
	).Gap(8).Padding(2, 6)

	center := fluidui.FlexColumn(
		header,
		heldBar,
		pagerBar,
		transcriptSlot,
		atCompletionSlot,
		composer,
		statusBar,
	).Gap(6).Padding(10).Grow(1).Basis(fluidui.Px(0))

	inspector := fluidui.Tabs().
		Variant(fluidui.Line).
		Tab("context", "Context",
			fluidui.NewInspectorList(fluidui.InspectorListOptions{
				Rows:      ctxRows,
				NameWidth: 86,
				Flex:      &fluidui.FlexStyle{Grow: 1},
			}).ID("inspector-context").Into(&a.ctxInspector),
		).
		Tab("changes", "Changes",
			fluidui.NewInspectorList(fluidui.InspectorListOptions{
				Rows: chgRows,
				Flex: &fluidui.FlexStyle{Grow: 1},
			}).ID("inspector-changes").Into(&a.chgInspector),
		).
		Tab("todos", "Todos",
			fluidui.NewInspectorList(fluidui.InspectorListOptions{
				Rows: todoRows,
				Flex: &fluidui.FlexStyle{Grow: 1},
			}).ID("inspector-todos").Into(&a.todoInspector),
		).
		Tab("usage", "Usage",
			fluidui.NewInspectorList(fluidui.InspectorListOptions{
				Rows:      usgRows,
				NameWidth: 82,
				Flex:      &fluidui.FlexStyle{Grow: 1},
			}).ID("inspector-usage").Into(&a.usgInspector),
		).
		Width(fluidui.Px(316)).
		NoShrink().
		Padding(10, 10, 10, 0)

	return fluidui.FlexRow(
		sidebar,
		center,
		inspector,
		a.buildCommandPaletteDialog(),
		a.buildAutoConfirmDialog(),
		a.buildRuleEditDialog(),
		a.buildHelpDialog(),
	).Fill()
}

func (a *DesktopApp) buildSidebarItemsLocked() []fluidui.SidebarItem {
	if a.stressN > 0 {
		return []fluidui.SidebarItem{{Value: "stress", Text: fmt.Sprintf("Stress (%d blocks)", a.stressN)}}
	}
	var items []fluidui.SidebarItem
	seenActive := false
	for _, s := range a.sessions {
		if s.ID == a.activeID {
			seenActive = true
		}
		label := s.Title
		if label == "" {
			label = string(s.ID)
		}
		if s.Pending > 0 {
			label = "? " + label
		} else if s.Status == proto.StatusRunning {
			label = "● " + label
		} else if s.Status == proto.StatusHeld {
			label = "! " + label
		}
		if len(label) > 29 {
			label = label[:26] + "..."
		}
		items = append(items, fluidui.SidebarItem{Value: string(s.ID), Text: label})
	}
	if a.activeID != "" && !seenActive {
		items = slices.Insert(items, 0, fluidui.SidebarItem{
			Value: string(a.activeID),
			Text:  a.fold.Title,
		})
	}
	return items
}

func (a *DesktopApp) syncPropsLocked(totalItems, mountStart int) {
	a.titleProp.Set(a.fold.Title)
	who := a.fold.Model
	if a.fold.Server != "" {
		who += " @ " + a.fold.Server
	}
	if strings.TrimSpace(who) == "" {
		who = "local model"
	}
	reuse := "reuse n/a"
	if a.fold.ReusedTokens != nil && a.fold.PromptTokens > 0 {
		reuse = fmt.Sprintf("reuse %.0f%%", 100*float64(*a.fold.ReusedTokens)/float64(a.fold.PromptTokens))
	}
	a.metaProp.Set(fmt.Sprintf("%s · mode: %s · %s", who, a.fold.Mode, reuse))
	a.windowProp.Set(fmt.Sprintf("%.1fk / %.1fk tok", float64(a.fold.PromptTokens)/1000, float64(a.fold.WindowMax)/1000))
	a.windowFillProp.Set(min(float64(a.fold.PromptTokens)/float64(max(a.fold.WindowMax, 1)), 1.0))
	a.statusProp.Set(a.fold.StatusLine(time.Now()))
	a.heldVisible.Set(a.fold.Held)
	a.cancelVisible.Set(a.fold.Phase != "")

	if mountStart > 0 {
		a.pagerVisible.Set(true)
		a.pagerLabelProp.Set(fmt.Sprintf("Showing latest %d of %d steps (%d earlier hidden)", totalItems-mountStart, totalItems, mountStart))
	} else {
		a.pagerVisible.Set(false)
	}
}

func (a *DesktopApp) clearLiveStreamOnUI() {
	a.liveThinking = nil
	a.liveMarkdown = nil
	a.liveStream = nil
}

func (a *DesktopApp) syncStreamingDeltaOnUI(thinkingText, replyText string) {
	if a.ui == nil || a.scroller == nil {
		return
	}
	changed := false
	if thinkingText != "" {
		cleanThink := trimIncompleteUTF8Tail(thinkingText)
		if a.liveThinking == nil {
			thinkID := fmt.Sprintf("stream-think-%d", liveStreamWidgetSeq.Add(1))
			el := fluidui.NewReasoning(fluidui.ReasoningProps{Text: cleanThink, Active: true, Open: true}).ID(thinkID).Into(&a.liveThinking)
			_ = a.scroller.Append(el)
		} else if a.liveThinking.Text() != cleanThink {
			a.liveThinking.SetText(cleanThink)
		}
		changed = true
	}
	if replyText != "" {
		if a.liveThinking != nil && a.liveThinking.Active() {
			a.liveThinking.SetActive(false)
		}
		if a.liveMarkdown != nil {
			// Fallback only if buildRoot captured an already-streaming snapshot before UI event loop began.
			_ = a.liveMarkdown.SetText(StabilizeStreamingMarkdown(replyText))
		} else if a.liveStream == nil {
			a.liveStream = mountLiveMarkdownStream(a.ui, a.scroller, replyText)
		} else {
			a.liveStream.Update(replyText, false)
		}
		changed = true
	}
	if changed {
		_ = a.ui.Layout(a.ui.Viewport)
	}
}

func (a *DesktopApp) trySettleLiveStreamOnUI(added []TranscriptItem, cb RenderCallbacks) bool {
	if a.scroller == nil || a.liveMarkdown != nil {
		return false
	}
	var wantThink, wantAsst *TranscriptItem
	for i := range added {
		it := &added[i]
		switch it.Kind {
		case BlockReasoning:
			if wantThink != nil || wantAsst != nil {
				return false
			}
			wantThink = it
		case BlockAssistant:
			if wantAsst != nil {
				return false
			}
			wantAsst = it
		default:
			return false
		}
	}
	if a.liveThinking != nil && wantThink == nil {
		return false
	}
	if a.liveStream != nil && wantAsst == nil {
		return false
	}
	if wantThink != nil && a.liveThinking == nil && a.liveStream != nil {
		return false
	}

	if wantThink != nil {
		if a.liveThinking != nil {
			if a.liveThinking.Text() != wantThink.Text {
				a.liveThinking.SetText(wantThink.Text)
			}
			a.liveThinking.SetActive(false)
			a.liveThinking.SetOpen(false)
		} else {
			_ = a.scroller.Append(RenderTranscriptItem(*wantThink, cb, nil, nil))
		}
	}
	if wantAsst != nil {
		if a.liveStream != nil {
			a.liveStream.Update(wantAsst.Text, true)
		} else {
			_ = a.scroller.Append(RenderTranscriptItem(*wantAsst, cb, nil, nil))
		}
	}
	a.clearLiveStreamOnUI()
	_ = a.ui.Layout(a.ui.Viewport)
	return true
}

func (a *DesktopApp) syncActiveViewOnUI(evType proto.EventType) {
	a.mu.Lock()
	items := a.currentItemsLocked()
	prevMountStart := a.mountStart
	start, end := WindowBounds(len(items), a.mountedLimit)
	prevCount := a.renderedCount
	hadLiveStream := a.liveThinking != nil || a.liveMarkdown != nil || a.liveStream != nil
	a.mountStart = start
	a.renderedCount = len(items)
	slice := items[start:end]
	ctxRows := BuildContextInspectorRows(a.fold)
	chgRows := BuildChangesInspectorRows(a.fold.Changes)
	todoRows := BuildTodosInspectorRows(a.fold.Todos)
	a.syncPropsLocked(len(items), start)
	a.mu.Unlock()

	if a.ctxInspector != nil {
		a.ctxInspector.SetRows(ctxRows)
	}
	if a.chgInspector != nil {
		a.chgInspector.SetRows(chgRows)
	}
	if a.todoInspector != nil {
		a.todoInspector.SetRows(todoRows)
	}

	if a.ui == nil {
		return
	}

	cb := RenderCallbacks{OnApprove: a.sendApproval, OnEditRule: a.openRuleEditor}

	// Fast path 1: settle in-flight sealed-block Markdown / Reasoning widgets in place without tearing down the scroller,
	// preserving any active text selection on completed blocks.
	if evType == proto.EvAssistantMessage && hadLiveStream && start == prevMountStart && len(items) >= prevCount {
		if a.trySettleLiveStreamOnUI(items[prevCount:], cb) {
			return
		}
	}

	// Fast path 2: metadata-only events (Usage, ContextAssembled, ModelStatus, RequestSent, TurnEnd) do not alter
	// TranscriptItems when no live stream needs clearing, so skip redundant scroller teardown.
	if !hadLiveStream && start == prevMountStart && len(items) == prevCount && a.scroller != nil {
		switch evType {
		case proto.EvUsage, proto.EvContextAssembled, proto.EvModelStatus, proto.EvRequestSent, proto.EvTurnEnd:
			return
		}
	}

	// Fast path 3: pure append with no open streaming widgets to swap and within mounted window.
	if !hadLiveStream && start == 0 && len(items) > prevCount && a.scroller != nil &&
		(evType == proto.EvUserMessage || evType == proto.EvAssistantMessage) {
		for _, it := range items[prevCount:] {
			el := RenderTranscriptItem(it, cb, nil, nil).ID(fmt.Sprintf("item-%s-%d", it.Key, liveStreamWidgetSeq.Add(1)))
			_ = a.scroller.Append(el)
		}
		_ = a.ui.Layout(a.ui.Viewport)
		return
	}

	// Rebuild the bounded mounted window (at most ~60 items, ~1 ms).
	a.clearLiveStreamOnUI()
	a.remountScrollerOnUI(slice)
}

func (a *DesktopApp) remountScrollerOnUI(slice []TranscriptItem) {
	if a.ui == nil {
		return
	}
	cb := RenderCallbacks{OnApprove: a.sendApproval, OnEditRule: a.openRuleEditor}
	rendered := make([]fluidui.Element, 0, len(slice))
	for _, it := range slice {
		rendered = append(rendered, RenderTranscriptItem(it, cb, nil, nil))
	}
	_ = a.ui.RemoveTree("transcript")
	newScroller := fluidui.NewMessageScroller(fluidui.MessageScrollerOptions{
		Follow:   true,
		Gap:      10,
		Padding:  fluidui.AllEdges(12),
		MaxWidth: 760,
		Flex:     &fluidui.FlexStyle{Grow: 1},
		Messages: rendered,
	}).ID("transcript").Into(&a.scroller)
	_ = a.ui.AddChildTree("transcript-slot", newScroller)
	_ = a.ui.Layout(a.ui.Viewport)
}

// prependOlderPage prepends up to PageStep older blocks above the current mounted window using MessageScroller.Prepend,
// which anchors reflow to the first visible item so the reader's scroll position does not jump.
func (a *DesktopApp) prependOlderPage() {
	a.mu.Lock()
	items := a.currentItemsLocked()
	oldStart := a.mountStart
	if oldStart <= 0 {
		a.mu.Unlock()
		return
	}
	a.mountedLimit += PageStep
	newStart, _ := WindowBounds(len(items), a.mountedLimit)
	a.mountStart = newStart
	chunk := items[newStart:oldStart]
	a.syncPropsLocked(len(items), newStart)
	a.mu.Unlock()

	if a.scroller == nil || a.ui == nil || len(chunk) == 0 {
		return
	}
	cb := RenderCallbacks{OnApprove: a.sendApproval, OnEditRule: a.openRuleEditor}
	older := make([]fluidui.Element, 0, len(chunk))
	for _, it := range chunk {
		older = append(older, RenderTranscriptItem(it, cb, nil, nil))
	}
	_ = a.scroller.Prepend(older...)
	_ = a.ui.Layout(a.ui.Viewport)
}

func (a *DesktopApp) resetToLatestTail() {
	a.mu.Lock()
	a.mountedLimit = a.mountCap
	items := a.currentItemsLocked()
	start, end := WindowBounds(len(items), a.mountedLimit)
	a.mountStart = start
	slice := items[start:end]
	a.syncPropsLocked(len(items), start)
	a.mu.Unlock()

	a.remountScrollerOnUI(slice)
}

func (a *DesktopApp) onComposerKey(key fluidui.Key, mods fluidui.Modifiers) bool {
	// Cmd/Ctrl+K opens the command palette (ADR-009).
	if (mods.Meta || mods.Control) && (key == "k" || key == "K") {
		a.paletteOpenProp.Set(true)
		return true
	}
	// Ctrl+S steers the active turn (DESIGN §10, ADR-009).
	if mods.Control && (key == "s" || key == "S") {
		if a.composer != nil {
			txt := strings.TrimSpace(a.composer.Value())
			if txt != "" {
				a.composer.SetValue("")
				a.steerTurn(txt)
			}
		}
		return true
	}
	// Esc cancels a running turn immediately, or hides @ completion popup.
	if key == fluidui.KeyEscape {
		if a.atBarVisible.Get() {
			a.atBarVisible.Set(false)
			return true
		}
		a.cancelTurn()
		return true
	}
	// Tab accepts the first @path completion match when the completion strip is open.
	if key == fluidui.KeyTab && !mods.Shift && a.atBarVisible.Get() {
		a.mu.Lock()
		var first string
		if len(a.atMatches) > 0 {
			first = a.atMatches[0].Path
		}
		a.mu.Unlock()
		if first != "" {
			a.insertAtCompletion(first)
			return true
		}
	}
	// Shift+Tab cycles permission mode (ADR-009).
	if key == fluidui.KeyTab && mods.Shift {
		a.cycleMode()
		return true
	}
	// Up/Down prompt history when composer is empty or browsing history.
	if !mods.Shift && !mods.Meta && !mods.Control && !mods.Alt {
		if key == fluidui.KeyUp && a.stepHistory(1) {
			return true
		}
		if key == fluidui.KeyDown && a.stepHistory(-1) {
			return true
		}
	}
	// Single-letter approval shortcuts (a, s, d, e): enforced by ADR-009 (1s wait) & ADR-014 (empty composer).
	if !mods.Meta && !mods.Control && !mods.Alt && len(string(key)) == 1 {
		r := rune(string(key)[0])
		draft := ""
		if a.composer != nil {
			draft = a.composer.Value()
		}
		a.mu.Lock()
		items := a.currentItemsLocked()
		ap, hasPending := a.fold.PendingApproval(items)
		a.mu.Unlock()
		if hasPending {
			if dec, scope, editRule, ok := CanAnswerWithKey(ap, draft, time.Now(), r); ok {
				if editRule {
					a.openRuleEditor(ap)
				} else {
					a.sendApproval(ap.Seq, ap.CallID, dec, scope, "")
				}
				return true
			}
		}
	}
	return false
}

func (a *DesktopApp) onComposerChange(draft string) {
	startIdx, query, active := ExtractAtQuery(draft)
	if !active {
		a.atBarVisible.Set(false)
		return
	}
	a.mu.Lock()
	a.atStartIdx = startIdx
	c := a.conn
	sess := a.activeID
	a.mu.Unlock()
	if c == nil || sess == "" {
		return
	}
	go func(q string) {
		var res proto.WorkspaceCompleteResult
		if err := c.Call(proto.MethodWorkspaceComplete, proto.WorkspaceCompleteParams{
			Session: sess,
			Query:   q,
			Limit:   6,
		}, &res); err != nil || len(res.Items) == 0 {
			a.postUI(func() { a.atBarVisible.Set(false) })
			return
		}
		a.mu.Lock()
		a.atMatches = res.Items
		a.mu.Unlock()
		a.postUI(func() { a.rebuildAtBarOnUI(res.Items) })
	}(query)
}

func (a *DesktopApp) rebuildAtBarOnUI(items []proto.CompletionItem) {
	if a.ui == nil {
		return
	}
	btns := make([]fluidui.Element, 0, len(items)+1)
	btns = append(btns, fluidui.Text("@ paths (Tab):").FontSize(11).Muted())
	for i, it := range items {
		p := it.Path
		if it.Kind == "dir" && !strings.HasSuffix(p, "/") {
			p += "/"
		}
		pathCopy := p
		btns = append(btns, fluidui.Button(p).Small().Variant(fluidui.Secondary).OnClick(func() {
			a.insertAtCompletion(pathCopy)
		}).ID(fmt.Sprintf("at-item-%d", i)))
	}
	_ = a.ui.RemoveTree("at-bar-inner")
	row := fluidui.FlexRow(btns...).Gap(6).ID("at-bar-inner")
	_ = a.ui.AddChildTree("at-bar", row)
	a.atBarVisible.Set(true)
	_ = a.ui.Layout(a.ui.Viewport)
}

func (a *DesktopApp) insertAtCompletion(chosen string) {
	if a.composer == nil {
		return
	}
	cur := a.composer.Value()
	startIdx, _, active := ExtractAtQuery(cur)
	if !active {
		return
	}
	suffix := " "
	if strings.HasSuffix(chosen, "/") {
		suffix = ""
	}
	next := cur[:startIdx] + "@" + chosen + suffix
	a.composer.SetValue(next)
	a.atBarVisible.Set(false)
	if suffix == "" {
		a.onComposerChange(next)
	}
}

func (a *DesktopApp) onComposerSubmit(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if a.composer != nil {
		a.composer.SetValue("")
	}
	a.atBarVisible.Set(false)

	// Handle slash commands typed directly into the composer (ADR-009).
	if strings.HasPrefix(text, "/") {
		if a.runSlashCommand(text) {
			return
		}
	}

	a.mu.Lock()
	if len(a.promptHist) == 0 || a.promptHist[len(a.promptHist)-1] != text {
		a.promptHist = append(a.promptHist, text)
	}
	a.histCursor = 0
	c := a.conn
	sess := a.activeID
	a.mu.Unlock()

	if c == nil {
		if a.stressN > 0 {
			a.mu.Lock()
			a.stressItems = append(a.stressItems, TranscriptItem{
				Key:  fmt.Sprintf("live-u-%d", len(a.stressItems)),
				Kind: BlockUser,
				Text: text,
			})
			a.mu.Unlock()
			a.syncActiveViewOnUI(proto.EvUserMessage)
		}
		return
	}

	a.statusProp.Set("sending prompt…")
	go func() {
		err := c.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{
			Session: sess,
			Content: []proto.ContentBlock{proto.Text(text)},
			Queue:   true,
		}, nil)
		if err != nil {
			a.statusProp.Set("prompt failed: " + err.Error())
		}
	}()
}

func (a *DesktopApp) runSlashCommand(raw string) bool {
	cmdStr := strings.TrimPrefix(strings.TrimSpace(raw), "/")
	name, rest, _ := strings.Cut(cmdStr, " ")
	rest = strings.TrimSpace(rest)

	switch name {
	case "new":
		a.startNewSession()
		return true
	case "cancel":
		a.cancelTurn()
		return true
	case "release":
		a.releaseHold()
		return true
	case "steer":
		if rest != "" {
			a.steerTurn(rest)
		} else {
			a.statusProp.Set("usage: /steer <message>")
		}
		return true
	case "mode":
		if rest != "" && config.ValidMode(rest) {
			a.requestModeChange(rest)
		} else {
			a.cycleMode()
		}
		return true
	case "send", "drop":
		if rest != "" {
			a.resolveFollowup(rest, name)
		} else {
			a.statusProp.Set(fmt.Sprintf("usage: /%s <followup-id>", name))
		}
		return true
	case "help", "keys":
		a.showCommandHelp(name == "keys")
		return true
	case "commands":
		a.paletteOpenProp.Set(true)
		return true
	case "quit", "exit":
		if a.wailsApp != nil {
			a.wailsApp.Quit()
		}
		return true
	}
	return false
}

func (a *DesktopApp) stepHistory(delta int) bool {
	if a.composer == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.promptHist) == 0 {
		return false
	}
	if a.histCursor == 0 && strings.TrimSpace(a.composer.Value()) != "" {
		return false
	}
	next := a.histCursor + delta
	if next < 0 {
		return false
	}
	if next > len(a.promptHist) {
		next = len(a.promptHist)
	}
	a.histCursor = next
	if next == 0 {
		a.composer.SetValue("")
	} else {
		a.composer.SetValue(a.promptHist[len(a.promptHist)-next])
	}
	return true
}

func (a *DesktopApp) requestModeChange(target string) {
	m := proto.Mode(target)
	if !m.Valid() {
		return
	}
	if m == proto.ModeAuto {
		a.autoConfirmOpen.Set(true)
		return
	}
	a.applyModeChange(m, false)
}

func (a *DesktopApp) cycleMode() {
	a.mu.Lock()
	cur := a.fold.Mode
	a.mu.Unlock()
	order := []proto.Mode{proto.ModePlan, proto.ModeAsk, proto.ModeEdits, proto.ModeAuto}
	idx := slices.Index(order, cur)
	next := order[(idx+1)%len(order)]
	a.requestModeChange(string(next))
}

func (a *DesktopApp) applyModeChange(m proto.Mode, confirmed bool) {
	a.mu.Lock()
	c := a.conn
	sess := a.activeID
	a.mu.Unlock()
	if c == nil || sess == "" {
		return
	}
	go func() {
		var res proto.SessionSetModeResult
		err := c.Call(proto.MethodSessionSetMode, proto.SessionSetModeParams{
			Session:   sess,
			Mode:      m,
			Confirmed: confirmed,
		}, &res)
		if err != nil {
			a.statusProp.Set("mode change refused: " + err.Error())
			return
		}
		a.mu.Lock()
		a.fold.Mode = res.Mode
		items := a.currentItemsLocked()
		a.syncPropsLocked(len(items), a.mountStart)
		a.mu.Unlock()
	}()
}

func (a *DesktopApp) sendApproval(seq int64, callID, decision, scope, rule string) {
	a.mu.Lock()
	c := a.conn
	sess := a.activeID
	a.mu.Unlock()
	if c == nil || sess == "" {
		return
	}
	go func() {
		err := c.Call(proto.MethodPermissionRespond, proto.PermissionRespondParams{
			Session:  sess,
			ID:       callID,
			Seq:      seq,
			Decision: decision,
			Scope:    scope,
			Rule:     rule,
		}, nil)
		if err != nil {
			a.statusProp.Set("approval response refused: " + err.Error())
		}
	}()
}

func (a *DesktopApp) openRuleEditor(ap *ApprovalState) {
	if ap == nil || len(ap.Rules) == 0 {
		return
	}
	a.mu.Lock()
	cp := *ap
	a.ruleTarget = &cp
	a.mu.Unlock()
	a.ruleInputProp.Set(ap.Rules[0])
	a.ruleDialogOpen.Set(true)
}

func (a *DesktopApp) submitEditedRule() error {
	a.mu.Lock()
	ap := a.ruleTarget
	a.mu.Unlock()
	if ap == nil {
		return nil
	}
	edited := strings.TrimSpace(a.ruleInputProp.Get())
	a.ruleDialogOpen.Set(false)
	a.sendApproval(ap.Seq, ap.CallID, proto.DecisionAllow, "session", edited)
	return nil
}

func (a *DesktopApp) cancelTurn() {
	a.mu.Lock()
	c := a.conn
	sess := a.activeID
	a.mu.Unlock()
	if c == nil || sess == "" {
		return
	}
	go func() {
		_ = c.Call(proto.MethodSessionCancel, proto.SessionCancelParams{Session: sess}, nil)
	}()
}

func (a *DesktopApp) steerTurn(text string) {
	a.mu.Lock()
	c := a.conn
	sess := a.activeID
	a.mu.Unlock()
	if c == nil || sess == "" {
		return
	}
	go func() {
		if err := c.Call(proto.MethodSessionSteer, proto.SessionSteerParams{
			Session: sess,
			Content: []proto.ContentBlock{proto.Text(text)},
		}, nil); err != nil {
			a.statusProp.Set("steer refused: " + err.Error())
		}
	}()
}

func (a *DesktopApp) resolveFollowup(id, action string) {
	a.mu.Lock()
	c := a.conn
	sess := a.activeID
	a.mu.Unlock()
	if c == nil || sess == "" {
		return
	}
	go func() {
		if err := c.Call(proto.MethodSessionFollowup, proto.SessionFollowupParams{
			Session: sess,
			ID:      id,
			Action:  action,
		}, nil); err != nil {
			a.statusProp.Set("followup error: " + err.Error())
		}
	}()
}

func (a *DesktopApp) releaseHold() {
	a.mu.Lock()
	c := a.conn
	sess := a.activeID
	a.mu.Unlock()
	if c == nil || sess == "" {
		return
	}
	go func() {
		if err := c.Call(proto.MethodSessionRelease, proto.SessionReleaseParams{Session: sess}, nil); err != nil {
			a.statusProp.Set("release error: " + err.Error())
		}
	}()
}

func (a *DesktopApp) handleEscape() {
	if a.paletteOpenProp.Get() {
		a.paletteOpenProp.Set(false)
		return
	}
	if a.ruleDialogOpen.Get() {
		a.ruleDialogOpen.Set(false)
		return
	}
	if a.autoConfirmOpen.Get() {
		a.autoConfirmOpen.Set(false)
		return
	}
	if a.helpDialogOpen.Get() {
		a.helpDialogOpen.Set(false)
		return
	}
	a.cancelTurn()
}

// switchSession dials a fresh connection to the daemon so the previous session subscription closes cleanly
// (matching cmd/tack/pick.go:opener.open) and replays the chosen session into a bounded MessageScroller window.
func (a *DesktopApp) switchSession(id proto.SessionID) {
	if a.stressN > 0 || id == "" {
		return
	}
	a.mu.Lock()
	if id == a.activeID {
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()

	go func() {
		nextConn, err := Dial(a.env, a.dialOpts, nil)
		if err != nil {
			a.statusProp.Set("switch failed: " + err.Error())
			return
		}
		_ = LeaveAuto(nextConn, a.workspace, id)
		newFold := NewSessionFold(id, a.env.ServerWindow)

		var bufMu sync.Mutex
		var buffered []proto.SessionEventParams
		ready := false
		nextConn.SetOnEvent(func(ev proto.SessionEventParams) {
			bufMu.Lock()
			if !ready {
				buffered = append(buffered, ev)
				bufMu.Unlock()
				return
			}
			bufMu.Unlock()
			a.handleSocketEvent(ev)
		})

		var sub proto.SessionSubscribeResult
		if err := nextConn.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: id, FromSeq: 0}, &sub); err != nil {
			_ = nextConn.Close()
			a.statusProp.Set("subscribe failed: " + err.Error())
			return
		}
		// Drain initial replay burst before swapping active state.
		deadline := time.Now().Add(180 * time.Millisecond)
		for time.Now().Before(deadline) {
			bufMu.Lock()
			n := len(buffered)
			got := sub.Head == 0 || (n > 0 && buffered[n-1].Event.Seq >= sub.Head)
			bufMu.Unlock()
			if got {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}

		bufMu.Lock()
		initialBatch := buffered
		buffered = nil
		ready = true
		bufMu.Unlock()

		for _, ev := range initialBatch {
			if ev.Session == id {
				newFold.Apply(ev.Event, false)
			}
		}

		a.mu.Lock()
		oldConn := a.conn
		a.conn = nextConn
		a.activeID = id
		a.fold = newFold
		a.mountedLimit = a.mountCap
		a.mu.Unlock()
		if oldConn != nil {
			_ = oldConn.Close()
		}

		a.postUI(func() {
			a.clearLiveStreamOnUI()
			a.syncActiveViewOnUI(proto.EvSessionCreated)
		})
	}()
}

func (a *DesktopApp) startNewSession() {
	if a.stressN > 0 {
		return
	}
	go func() {
		nextConn, err := Dial(a.env, a.dialOpts, nil)
		if err != nil {
			a.statusProp.Set("new session failed: " + err.Error())
			return
		}
		startMode := a.env.StartMode
		if startMode == proto.ModeAuto {
			startMode = proto.ModeAsk
		}
		var created proto.SessionNewResult
		if err := nextConn.Call(proto.MethodSessionNew, proto.SessionNewParams{
			Workspace: a.workspace,
			Model:     "main",
			Mode:      startMode,
		}, &created); err != nil {
			_ = nextConn.Close()
			a.statusProp.Set("session/new failed: " + err.Error())
			return
		}
		newFold := NewSessionFold(created.Session, a.env.ServerWindow)
		newFold.Workspace = a.workspace
		newFold.Mode = startMode
		nextConn.SetOnEvent(a.handleSocketEvent)

		a.mu.Lock()
		oldConn := a.conn
		a.conn = nextConn
		a.activeID = created.Session
		a.fold = newFold
		a.mountedLimit = a.mountCap
		a.mu.Unlock()
		if oldConn != nil {
			_ = oldConn.Close()
		}

		_ = nextConn.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: created.Session, FromSeq: 0}, nil)
		a.refreshSessionListAsync()
		a.postUI(func() {
			a.clearLiveStreamOnUI()
			a.syncActiveViewOnUI(proto.EvSessionCreated)
		})
	}()
}

func (a *DesktopApp) refreshSessionListAsync() {
	a.mu.Lock()
	c := a.conn
	ws := a.workspace
	a.mu.Unlock()
	if c == nil {
		return
	}
	go func() {
		sessions := listWorkspaceTopLevelSessions(c, ws)
		a.mu.Lock()
		a.sessions = sessions
		a.mu.Unlock()
	}()
}

func (a *DesktopApp) refreshUsageAsync() {
	a.mu.Lock()
	c := a.conn
	a.mu.Unlock()
	if c == nil {
		return
	}
	go func() {
		var usg proto.UsageSummaryResult
		if err := c.Call(proto.MethodUsageSummary, proto.UsageSummaryParams{}, &usg); err != nil {
			return
		}
		a.mu.Lock()
		a.usageRows = usg.Rows
		rows := BuildUsageInspectorRows(usg.Rows)
		a.mu.Unlock()
		a.postUI(func() {
			if a.usgInspector != nil {
				a.usgInspector.SetRows(rows)
			}
		})
	}()
}

// buildCommandPaletteDialog wires ADR-009's shared internal/commands table into a ⌘K searchable FluidUI Command dialog.
func (a *DesktopApp) buildCommandPaletteDialog() fluidui.Element {
	table := commands.All()
	items := make([]fluidui.CommandItem, 0, len(table)+3)
	for _, cmd := range table {
		if !cmd.Slash && cmd.Name != "cancel" {
			continue
		}
		shortcut := strings.Join(cmd.Keys, " / ")
		label := cmd.Name + " — " + cmd.Help
		if cmd.Slash {
			label = "/" + label
		}
		items = append(items, fluidui.CommandItem{
			ID:       "cmd-" + cmd.Name,
			Value:    cmd.Name,
			Text:     label,
			Shortcut: shortcut,
			Keywords: []string{cmd.Name, string(cmd.Scope)},
		})
	}
	for _, m := range []proto.Mode{proto.ModePlan, proto.ModeAsk, proto.ModeEdits, proto.ModeAuto} {
		items = append(items, fluidui.CommandItem{
			ID:       "cmd-mode-" + string(m),
			Value:    "set-mode:" + string(m),
			Text:     fmt.Sprintf("/mode %s — switch session mode to %s", m, m),
			Keywords: []string{"mode", string(m)},
		})
	}

	palette := fluidui.NewCommand(fluidui.CommandProps{
		Options: fluidui.CommandOptions{
			Placeholder: "Type a command (/new, /mode, /cancel, /release, /keys)…",
			EmptyText:   "No matching tack command",
			Items:       items,
		},
		OnSelect: func(sel fluidui.CommandSelection) {
			a.paletteOpenProp.Set(false)
			if m, ok := strings.CutPrefix(sel.Value, "set-mode:"); ok {
				a.requestModeChange(m)
				return
			}
			a.runSlashCommand("/" + sel.Value)
		},
	}).Height(fluidui.Px(300))

	return fluidui.Dialog(
		palette,
		fluidui.FlexRow(
			fluidui.Button("Close").Variant(fluidui.Outline).CloseTarget("cmd-palette"),
		),
	).ID("cmd-palette").Title("Command Palette (⌘K)").Description("Shared command scheme from internal/commands (ADR-009).").BindOpen(a.paletteOpenProp)
}

func (a *DesktopApp) buildAutoConfirmDialog() fluidui.Element {
	return fluidui.Dialog(
		fluidui.Text("Auto mode runs file edits and sandboxed shell commands without asking each time (except paths and commands protected by the always-ask guard). Confirm switching this session to auto?"),
		fluidui.FlexRow(
			fluidui.Button("Stay in current mode").Variant(fluidui.Outline).CloseTarget("auto-confirm"),
			fluidui.Button("Enter auto mode").Variant(fluidui.Destructive).CloseTarget("auto-confirm").OnClick(func() {
				a.applyModeChange(proto.ModeAuto, true)
			}),
		),
	).ID("auto-confirm").Title("Confirm auto mode").BindOpen(a.autoConfirmOpen)
}

func (a *DesktopApp) buildRuleEditDialog() fluidui.Element {
	return fluidui.Dialog(
		fluidui.Input().BindValue(a.ruleInputProp).Fluid().ID("rule-edit-input"),
		fluidui.FlexRow(
			fluidui.Button("Cancel").Variant(fluidui.Outline).CloseTarget("rule-dialog"),
			fluidui.Button("Allow for session").CloseTarget("rule-dialog").Do(a.submitEditedRule),
		),
	).ID("rule-dialog").Title("Edit session permission rule").Description("Narrow the rule before allowing for the rest of this session (DESIGN §6.6).").BindOpen(a.ruleDialogOpen)
}

func (a *DesktopApp) showCommandHelp(keysOnly bool) {
	var b strings.Builder
	for _, c := range commands.All() {
		if keysOnly && len(c.Keys) == 0 {
			continue
		}
		if !keysOnly && !c.Slash && len(c.Keys) == 0 {
			continue
		}
		name := c.Name
		if c.Slash {
			name = "/" + name
		}
		ks := ""
		if len(c.Keys) > 0 {
			ks = " [" + strings.Join(c.Keys, ", ") + "]"
		}
		fmt.Fprintf(&b, "%s%s — %s\n", name, ks, c.Help)
	}
	a.helpBodyProp.Set(strings.TrimSpace(b.String()))
	a.helpDialogOpen.Set(true)
}

func (a *DesktopApp) buildHelpDialog() fluidui.Element {
	return fluidui.Dialog(
		fluidui.Text("").BindText(a.helpBodyProp).FontSize(12),
		fluidui.FlexRow(
			fluidui.Button("Close").Variant(fluidui.Outline).CloseTarget("help-dialog"),
		),
	).ID("help-dialog").Title("Commands & Keys (ADR-009)").BindOpen(a.helpDialogOpen)
}
