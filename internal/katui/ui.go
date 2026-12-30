package katui

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/rivo/uniseg"
	"github.com/twmb/franz-go/pkg/kadm"
)

type location struct {
	kind, topic, group, filter, selected string
	partition                            int32
	sort, row, top, horizontal           int
}
type tableRow struct {
	id              string
	cells           []string
	cell            *tview.TableCell
	alertColor      tcell.Color
	topic, group    string
	partition       int32
	record          *storedRecord
	checked, pinned bool
	rankInteger     int64
	rank            float64
	order           int
}

const (
	clustersWorkspace = 3
	aclsWorkspace     = 4
	scramWorkspace    = 5
)

type ui struct {
	ctx                            context.Context
	b                              *broker
	nextBroker                     *broker
	rememberProfile                sync.Once
	app                            *tview.Application
	screen                         tcell.Screen
	pages                          *tview.Pages
	shell, body                    *tview.Flex
	header, tabs, controls, status *tview.TextView
	search                         *tview.InputField
	table                          *tview.Table
	tableContent                   *browserTableContent
	detail                         *tview.TextView
	groupOffsets                   *tview.TextView
	rows                           []tableRow
	layout                         string
	workspace                      int
	workspaceBeforeMessages        int
	workspaceBeforeClusters        int
	clusters                       *clusterPicker
	adminBrowser                   *dialog
	showInternal, updatingTable    bool
	stacks                         [scramWorkspace + 1][]*location
	pickerHistory                  map[string]*location
	modalID, modalDepth            int
	quitPending                    chan struct{}
	tableZoom                      bool
	terminalSelection              bool
	width, height                  int
	resizePending                  atomic.Bool
	accent                         tcell.Color
	message                        string
	interrupted                    bool
	shuttingDown                   chan struct{}
	screenReady                    chan struct{}
	updateEvent                    *tcell.EventKey
	updates                        chan func()
	monitoring                     atomic.Bool
	monitorPaused                  bool
	watchedGroups                  map[string]*groupWatch
	groupPoll                      *groupPoll
	nextWatchTick                  atomic.Int64
	metadata                       kadm.TopicDetails
	metadataAt                     time.Time
	topics                         map[string]topicSample
	sizes                          map[partKey]int64
	groupNames                     []string
	groups                         map[string]groupSample
	groupErrors                    map[string]string
	cached                         map[string]bool
	pendingGroups, cacheBusy       bool
	relationships                  *consumerRelationships
	relationshipAt                 time.Time
	relationshipError              string
	metrics                        map[observationKey]*measurement
	pendingTopicDeletes            map[string]kadm.TopicID
	deletedTopicIDs                map[kadm.TopicID]struct{}
	epoch                          uint64
	monitorCtx                     context.Context
	monitorCancel                  context.CancelFunc
	busy                           map[string]bool
	next                           map[string]time.Time
	retry                          map[string]time.Duration
	errors                         map[string]string
	prefs                          preferences
	jsonColorsOff                  bool
	treeWrap                       bool
	sessionProfiles                map[string]profile
	readers                        map[string]consumeOptions
	reader                         *readerSession
	readerViewDirty                atomic.Bool
	nextReaderRefresh              time.Time
	readerState                    readerUpdate
	readOptions                    consumeOptions
	readTopic                      string
	records                        []*storedRecord
	bufferedByID                   map[recordID]*storedRecord
	recordBytes                    int
	evictions                      int
	checked                        []*storedRecord
	modalPayloads                  []*payloadPane
	payloadJobs                    map[*storedRecord]int
	clipboardRequest               atomic.Uint64
	clipboardMu                    sync.Mutex
	checkedBytes                   int
	pinned                         *storedRecord
	followLatest                   bool
	inspector                      *payloadPane
	store                          *payloadStore
}

func newUI(ctx context.Context, b *broker) *ui {
	u := &ui{ctx: ctx, b: b, app: tview.NewApplication(), pages: tview.NewPages(), accent: tcell.ColorLightSkyBlue,
		shuttingDown: make(chan struct{}), screenReady: make(chan struct{}), updates: make(chan func(), 16),
		updateEvent:   tcell.NewEventKey(tcell.KeyF64, 0, tcell.ModNone),
		pickerHistory: map[string]*location{}, topics: map[string]topicSample{}, groups: map[string]groupSample{},
		sizes: map[partKey]int64{}, metrics: map[observationKey]*measurement{}, groupErrors: map[string]string{}, cached: map[string]bool{},
		pendingTopicDeletes: map[string]kadm.TopicID{}, deletedTopicIDs: map[kadm.TopicID]struct{}{},
		errors: map[string]string{}, sessionProfiles: map[string]profile{},
		readers:       map[string]consumeOptions{},
		bufferedByID:  map[recordID]*storedRecord{},
		watchedGroups: map[string]*groupWatch{},
	}
	u.stacks = [scramWorkspace + 1][]*location{
		{{kind: "topics", partition: -1}},
		{{kind: "groups", partition: -1}},
		{{kind: "messages", partition: -1}},
		{{kind: "clusters", partition: -1}},
		{{kind: "acls", partition: -1}},
		{{kind: "scram", partition: -1}},
	}
	if b.view == "groups" {
		u.workspace = 1
	}
	if b.group != "" {
		u.workspace = 1
		group := &location{kind: "group", group: b.group, topic: b.topic, partition: -1}
		u.stacks[1] = append(u.stacks[1], group)
		if b.topic == "" {
			group.partition = int32(b.partition)
		} else if b.partition >= 0 {
			u.stacks[1] = append(u.stacks[1], &location{kind: "group-detail", group: b.group, topic: b.topic, partition: int32(b.partition)})
		}
	} else if b.topic != "" {
		u.workspace = 0
		u.stacks[0] = append(u.stacks[0], &location{kind: "topic", topic: b.topic, partition: -1})
		if b.partition >= 0 {
			u.stacks[0] = append(u.stacks[0], &location{kind: "topic-detail", topic: b.topic, partition: int32(b.partition)})
		}
	}
	u.invalidateMonitor()
	if len(b.brokers) != 0 {
		u.loadCache()
		u.prefs = loadPreferences(expandHome(b.inspector), b.cluster)
		u.jsonColorsOff = u.prefs.file.JSONColorsOff
		u.treeWrap = u.prefs.file.wrapEnabled()
		u.message = errorText(u.prefs.err)
	}
	return u
}

func (u *ui) run() error {
	ctx, cancel := context.WithCancel(u.ctx)
	u.ctx = ctx
	defer func() {
		close(u.shuttingDown)
		cancel()
		if u.inspector != nil {
			u.inspector.cancelRender()
		}
		u.stopReader()
		if u.store != nil {
			u.store.close()
		}
	}()
	u.header = tview.NewTextView().SetTextColor(u.accent)
	u.tabs = tview.NewTextView().SetDynamicColors(true)
	u.tabs.SetMouseCapture(func(action tview.MouseAction, event *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
		x, y := event.Position()
		if (action != tview.MouseLeftClick && action != tview.MouseLeftDoubleClick) || !u.tabs.InRect(x, y) {
			return action, event
		}
		left, _, _, _ := u.tabs.GetInnerRect()
		for index, label := range u.workspaceNames() {
			width := len(label) + 2 // Digit and space.
			if x >= left && x < left+width {
				if index == clustersWorkspace {
					u.showClusters()
				} else {
					u.changeWorkspace(index)
				}
				break
			}
			left += width + 2
		}
		return tview.MouseConsumed, nil
	})
	u.controls = tview.NewTextView().SetDynamicColors(true).SetWordWrap(true)
	u.status = tview.NewTextView().SetDynamicColors(true).SetTextColor(tcell.ColorSilver).SetWrap(false)
	u.search = tview.NewInputField().SetLabel(buttonLabel("Search", "/") + "  ")
	u.search.SetChangedFunc(func(value string) {
		if loc := u.current(); loc.filter != value {
			loc.filter = value
			u.refreshView()
		}
	})
	u.search.SetDoneFunc(func(key tcell.Key) {
		if key == tcell.KeyEnter || key == tcell.KeyEscape {
			u.focus(u.mainPane())
		}
	})
	u.table = newRowTable(1)
	u.table.SetSelectedStyle(tcell.StyleDefault.Foreground(tcell.ColorBlack).Background(u.accent).Bold(true))
	u.table.SetSelectionChangedFunc(func(row, _ int) { u.selectRow(row) })
	u.table.SetSelectedFunc(func(row, _ int) {
		if row > 0 {
			u.openRow()
		}
	})
	u.table.SetInputCapture(func(event *tcell.EventKey) *tcell.EventKey { return u.viewerKeys(event, u.table, nil) })
	u.detail = tview.NewTextView().SetScrollable(true).SetWrap(false).SetDynamicColors(true)
	u.detail.SetInputCapture(func(event *tcell.EventKey) *tcell.EventKey { return u.viewerKeys(event, nil, u.detail) })
	u.groupOffsets = tview.NewTextView().SetScrollable(true).SetWrap(false)
	u.groupOffsets.SetBorder(true).SetBorderColor(tcell.ColorDarkSlateGray)
	u.groupOffsets.SetInputCapture(func(event *tcell.EventKey) *tcell.EventKey { return u.viewerKeys(event, nil, u.groupOffsets) })
	u.body = tview.NewFlex()
	u.shell = tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(u.header, 1, 0, false).AddItem(u.tabs, 1, 0, false).
		AddItem(u.controls, 1, 0, false).AddItem(u.search, 1, 0, false).
		AddItem(u.body, 0, 1, true).AddItem(u.status, 2, 0, false)
	u.pages.AddPage("main", u.shell, true, true)
	u.app.SetRoot(u.pages, true).EnableMouse(true).EnablePaste(true).SetInputCapture(u.keys)
	// The admin workspaces and full-screen viewers hide the normal status bar.
	u.app.SetAfterDrawFunc(func(screen tcell.Screen) {
		if u.terminalSelection && (u.workspace >= clustersWorkspace || len(u.modalPayloads) > 0) {
			const hint = " F2 restore mouse "
			w, _ := screen.Size()
			tview.Print(screen, "[black:lightskyblue:b]"+hint, max(0, w-len(hint)), 0, min(w, len(hint)), tview.AlignLeft, tcell.ColorBlack)
		}
	})
	u.app.SetBeforeDrawFunc(func(screen tcell.Screen) bool {
		u.monitoring.Store(len(u.b.brokers) != 0 && !u.monitorPaused && u.workspace < 2 && u.modalDepth == 0)
		if u.screen == nil {
			u.screen = screen
			close(u.screenReady)
			go u.heartbeat(screen)
		}
		w, h := screen.Size()
		if w != u.width || h != u.height {
			u.width = w
			u.height = h
			u.layout = ""
			// tview holds its application lock during drawing. Refreshing a
			// selected record can move keyboard focus and needs that lock.
			if !u.resizePending.Swap(true) {
				_ = screen.PostEvent(u.updateEvent)
			}
		}
		return false
	})
	u.showLocation()
	if len(u.b.brokers) == 0 {
		u.openClusters(true)
	}
	err := u.app.Run()
	if u.interrupted {
		return errInterrupted
	}
	return err
}

func (u *ui) heartbeat(screen tcell.Screen) {
	ticker := time.NewTicker(max(25*time.Millisecond, min(250*time.Millisecond, u.b.interval/4)))
	defer ticker.Stop()
	canceled := u.ctx.Done()
	for {
		select {
		case <-u.shuttingDown:
			return
		case <-canceled:
			canceled = nil
		case <-ticker.C:
		}
		watchDue := u.nextWatchTick.Load()
		if u.ctx.Err() != nil || u.monitoring.Load() || u.readerViewDirty.Load() || u.resizePending.Load() || len(u.updates) > 0 ||
			watchDue != 0 && time.Now().UnixNano() >= watchDue {
			_ = screen.PostEvent(u.updateEvent)
		}
	}
}

// post runs fn on the event loop and waits for completion or UI shutdown.
// The heartbeat retries the wakeup if the terminal event queue is full or
// tview is processing a bracketed paste.
func (u *ui) post(fn func()) bool {
	select {
	case <-u.shuttingDown:
		return false
	case <-u.screenReady:
	}
	applied := make(chan struct{})
	select {
	case <-u.shuttingDown:
		return false
	case u.updates <- func() {
		fn()
		close(applied)
	}:
	}
	_ = u.screen.PostEvent(u.updateEvent)
	select {
	case <-applied:
		return true
	case <-u.shuttingDown:
		// An update may have completed just before the event loop stopped.
		select {
		case <-applied:
			return true
		default:
			return false
		}
	}
}

// Dialog updates that move focus, open another page, or switch clusters must
// wait for the quit prompt to be dismissed.
func (u *ui) postDialogUpdate(fn func()) bool {
	for {
		var pending <-chan struct{}
		if !u.post(func() {
			pending = u.quitPending
			if pending == nil {
				fn()
			}
		}) {
			return false
		}
		if pending == nil {
			return true
		}
		select {
		case <-pending:
		case <-u.shuttingDown:
			return false
		}
	}
}

func (u *ui) applyUpdates() {
	if u.ctx.Err() != nil {
		u.app.Stop()
		return
	}
	// Limit each batch so user input gets a turn even if workers are busy.
	for range len(u.updates) {
		update := <-u.updates
		update()
	}
	u.poll()
	resized := u.resizePending.Swap(false)
	// The last dialog to close refreshes Messages from the current buffer.
	if u.modalDepth > 0 {
		u.readerViewDirty.Store(false)
		return
	}
	if resized || u.workspace == 2 && u.readerViewDirty.Load() &&
		(u.readerState.state == "COMPLETE" || u.readerState.state == "ERROR" || !time.Now().Before(u.nextReaderRefresh)) {
		u.refreshView()
	}
	u.updateStatus()
}
func (u *ui) say(message string) {
	u.message = safe(message, false)
	if u.status != nil {
		u.updateStatus()
	}
}

func (u *ui) current() *location {
	stack := u.stacks[u.workspace]
	return stack[len(stack)-1]
}
func (u *ui) mainPane() tview.Primitive {
	switch u.current().kind {
	case "clusters":
		return u.clusters.root
	case "acls", "scram":
		return u.adminBrowser.root
	case "topic-detail", "group-detail":
		return u.detail
	}
	return u.table
}
func (u *ui) focus(p tview.Primitive) {
	if p == nil {
		return
	}
	if u.table != nil {
		u.table.SetBorderColor(tcell.ColorDarkSlateGray)
	}
	if u.detail != nil {
		u.detail.SetBorderColor(tcell.ColorDarkSlateGray)
	}
	if u.groupOffsets != nil {
		u.groupOffsets.SetBorderColor(tcell.ColorDarkSlateGray)
	}
	if u.inspector != nil {
		u.inspector.root.Box.SetBorderColor(tcell.ColorDarkSlateGray)
	}
	switch p {
	case u.table:
		u.table.SetBorderColor(u.accent)
	case u.detail:
		u.detail.SetBorderColor(u.accent)
	case u.groupOffsets:
		u.groupOffsets.SetBorderColor(u.accent)
	}
	u.app.SetFocus(p)
}
func (u *ui) savePosition() {
	if u.table == nil || u.workspace >= clustersWorkspace {
		return
	}
	if u.current().kind != "topic-detail" && u.current().kind != "group-detail" {
		u.current().top, _ = u.table.GetOffset()
	}
}
func (u *ui) workspaceNames() []string {
	names := []string{"Topics", "Consumer Groups", "Messages", "Clusters"}
	if u.b.client != nil {
		names = append(names, "ACLs", "SCRAM Users")
	}
	return names
}

func (u *ui) changeWorkspace(w int) {
	if w == u.workspace {
		return
	}
	if w >= aclsWorkspace && (u.b.client == nil || u.clusters != nil && u.clusters.cancelAttempt != nil) {
		return
	}
	u.savePosition()
	previous := u.workspace
	switch previous {
	case clustersWorkspace:
		if cancel := u.clusters.cancelAttempt; cancel != nil {
			cancel()
		}
		u.clusters.closed = true
		u.clusters = nil
		previous = u.workspaceBeforeClusters
	case aclsWorkspace, scramWorkspace:
		u.adminBrowser.closed = true
		u.adminBrowser = nil
	}
	switch w {
	case 2:
		if previous != 2 {
			u.workspaceBeforeMessages = previous
		}
	case clustersWorkspace:
		u.workspaceBeforeClusters = previous
	case aclsWorkspace:
		u.adminBrowser = u.newACLBrowser()
	case scramWorkspace:
		u.adminBrowser = u.newSCRAMBrowser()
	}
	u.workspace = w
	u.showLocation()
}
func (u *ui) showLocation() {
	u.tableZoom = false
	u.invalidateMonitor()
	if u.workspace != 2 {
		u.readerViewDirty.Store(false)
	}
	if u.workspace >= clustersWorkspace {
		u.refreshView()
		u.focus(u.mainPane())
		return
	}
	loc := u.current()
	if loc.group != "" {
		u.watchGroup(loc.group)
	}
	filter := loc.filter
	u.search.SetText(filter)
	u.refreshView()
	u.table.SetOffset(loc.top, 0)
	u.detail.ScrollToBeginning()
	u.focus(u.mainPane())
	u.poll()
}
func (u *ui) push(loc *location) {
	u.savePosition()
	u.stacks[u.workspace] = append(u.stacks[u.workspace], loc)
	u.showLocation()
}
func (u *ui) back() {
	if u.tableZoom {
		u.tableZoom = false
		u.refreshView()
		u.focus(u.mainPane())
		return
	}
	if u.workspace == 2 {
		if u.workspaceBeforeMessages == 2 {
			u.changeWorkspace(0)
		} else {
			u.changeWorkspace(u.workspaceBeforeMessages)
		}
		return
	}
	stack := u.stacks[u.workspace]
	if len(stack) > 1 {
		u.stacks[u.workspace] = stack[:len(stack)-1]
		u.showLocation()
	}
}

func newRowTable(headers int) *tview.Table {
	table := tview.NewTable().SetFixed(headers, 0)
	table.SetMouseCapture(func(action tview.MouseAction, event *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
		if action == tview.MouseLeftClick && table.InRect(event.Position()) {
			row, col := table.CellAt(event.Position())
			// tview can record negative indices for blank space and then
			// loop searching for a selectable cell on the next keypress.
			if row < headers || col < 0 {
				return tview.MouseConsumed, nil
			}
		}
		return action, event
	})
	return table
}

func (u *ui) viewerKeys(event *tcell.EventKey, table *tview.Table, view *tview.TextView) *tcell.EventKey {
	switch shortcutRune(event) {
	case 'j':
		return tcell.NewEventKey(tcell.KeyDown, 0, 0)
	case 'k':
		return tcell.NewEventKey(tcell.KeyUp, 0, 0)
	}
	if event.Key() == tcell.KeyLeft || event.Key() == tcell.KeyRight {
		delta := 8
		if event.Modifiers()&tcell.ModCtrl != 0 {
			delta = max(8, u.width/2)
		}
		if event.Key() == tcell.KeyLeft {
			delta = -delta
		}
		if view != nil {
			row, col := view.GetScrollOffset()
			view.ScrollTo(row, max(0, col+delta))
			return nil
		}
		if table == u.table {
			loc := u.current()
			_, widths, _ := u.browserRows(loc)
			total := max(0, len(widths)-1)
			for _, width := range widths {
				total += width
			}
			_, _, visible, _ := table.GetInnerRect()
			loc.horizontal = max(0, min(max(0, total-visible), loc.horizontal+delta))
			u.refreshView()
			return nil
		}
		if table != nil {
			row, col := table.GetOffset()
			col = max(0, min(table.GetColumnCount()-1, col+delta/2))
			table.SetOffset(row, col)
			return nil
		}
	}
	return event
}

func (u *ui) toggleTerminalSelection() {
	u.terminalSelection = !u.terminalSelection
	u.app.EnableMouse(!u.terminalSelection)
	u.updateStatus()
}

func (u *ui) keys(ev *tcell.EventKey) *tcell.EventKey {
	// Identify our wakeup by pointer so a user's F64 remains an ordinary key.
	if ev == u.updateEvent {
		u.applyUpdates()
		return nil
	}
	if ev.Key() == tcell.KeyCtrlC {
		u.interrupted = true
		u.app.Stop()
		return nil
	}
	if ev.Key() == tcell.KeyF2 {
		u.toggleTerminalSelection()
		return nil
	}
	if alt(ev) == 'q' {
		u.quit()
		return nil
	}
	if p := u.activePayloadPane(); p != nil && p.protoType.HasFocus() {
		switch ev.Key() {
		case tcell.KeyEscape:
			p.closeProtoTypes()
			return nil
		case tcell.KeyTab, tcell.KeyBacktab:
			if p.protoType.IsOpen() {
				p.closeProtoTypes()
				return nil
			}
		default:
			// The open list has focus. Route typing through the field so
			// tview's type-ahead also moves the highlighted option.
			p.sendProtoTypeKey(ev)
			return nil
		}
	}
	if u.modalDepth == 0 && shortcutRune(ev) == 'q' && !isEditing(u.app.GetFocus()) {
		u.quit()
		return nil
	}
	if p := u.activePayloadPane(); p != nil && (p.tree.HasFocus() || p.treeBar.HasFocus()) && p.treeAction(shortcutRune(ev)) {
		return nil
	}
	if key := shortcutRune(ev); key == 'h' || key == 'l' {
		switch u.app.GetFocus().(type) {
		case *payloadText, *payloadTree:
			if key == 'h' {
				return tcell.NewEventKey(tcell.KeyLeft, 0, ev.Modifiers())
			}
			return tcell.NewEventKey(tcell.KeyRight, 0, ev.Modifiers())
		}
	}
	if ev.Key() == tcell.KeyEscape && u.modalDepth == 0 {
		if u.workspace == 2 && u.tableZoom {
			if u.search.HasFocus() {
				u.focus(u.table)
			} else {
				u.back()
			}
			return nil
		}
		if v, ok := u.app.GetFocus().(*payloadText); ok && v.exitMode() {
			return nil
		}
	}
	if u.modalDepth == 0 && ev.Key() == tcell.KeyEscape && u.connectionPending() {
		u.cancelConnection()
		return nil
	}
	if u.modalDepth > 0 {
		return ev
	}
	if ev.Key() == tcell.KeyCtrlP {
		u.palette()
		return nil
	}
	if !isEditing(u.app.GetFocus()) {
		switch key := shortcutRune(ev); key {
		case '1', '2', '3', aclBrowserKey, scramBrowserKey:
			u.changeWorkspace(int(key - '1'))
			return nil
		case '4':
			u.showClusters()
			return nil
		}
	}
	if u.workspace >= clustersWorkspace {
		if shortcutRune(ev) == '?' && !isEditing(u.app.GetFocus()) {
			u.palette()
			return nil
		}
		return ev
	}
	if u.search.HasFocus() {
		if ev.Key() == tcell.KeyTab || ev.Key() == tcell.KeyBacktab {
			if ev.Key() == tcell.KeyBacktab && u.showGroupOffsets() {
				u.focus(u.groupOffsets)
			} else {
				u.focus(u.mainPane())
			}
			return nil
		}
		return ev
	}
	if ev.Key() == tcell.KeyEscape {
		u.back()
		return nil
	}
	if ev.Key() == tcell.KeyTab || ev.Key() == tcell.KeyBacktab {
		u.cycleFocus(ev.Key() == tcell.KeyBacktab)
		return nil
	}
	key := shortcutRune(ev)
	if key == 0 {
		if u.workspace == 2 && u.inspector != nil {
			switch alt(ev) {
			case 'b':
				if u.inspector.browseProtoSchema() {
					return nil
				}
			case 'h':
				if u.inspector.shortcut('h') {
					return nil
				}
			}
		}
		return ev
	}
	row := u.selected()
	loc := u.current()
	topic := loc.topic
	if row.topic != "" {
		topic = row.topic
	}
	group := loc.group
	if row.group != "" {
		group = row.group
	}
	switch key {
	case '/':
		if u.workspace == 2 && u.inspector != nil && u.inspector.root.HasFocus() {
			if p := u.fullscreenRecord(); p != nil {
				u.app.SetFocus(p.search)
			}
			return nil
		}
		if u.workspace != 2 && u.tableZoom {
			u.tableZoom = false
			u.refreshView()
		}
		u.focus(u.search)
	case '?':
		u.palette()
	case 'z':
		if u.workspace == 2 && !u.tableZoom && u.inspector != nil && u.inspector.root.HasFocus() {
			u.fullscreenRecord()
			return nil
		}
		u.tableZoom = !u.tableZoom
		u.refreshView()
		if !u.tableZoom || u.groupOffsets.HasFocus() {
			u.focus(u.mainPane())
		}
	case 'b':
		u.focus(u.mainPane())
	case 's':
		if u.workspace == 2 {
			return u.messageKeys(ev)
		}
		loc.sort++
		u.refreshView()
	case 'r':
		u.requestRefresh()
	case 'c':
		if u.workspace == 2 && u.readTopic != "" {
			topic = u.readTopic
		}
		if topic != "" {
			id := loc.partition
			if row.partition >= 0 && (loc.kind == "topic" || loc.kind == "group") {
				id = row.partition
			}
			u.consume(topic, id)
		}
	default:
		if u.workspace == 2 {
			return u.messageKeys(ev)
		}
		switch key {
		case 'y':
			u.copyName(u.selectedName())
		case 'h':
			if loc.kind == "topics" {
				u.showInternal = !u.showInternal
				u.refreshView()
			}
		case 'g':
			if topic != "" && group == "" {
				u.openPicker(topic)
			}
		case 'p':
			if topic != "" && u.workspace == 0 && group == "" {
				target := loc.partition
				if loc.kind == "topic" && row.partition >= 0 {
					target = row.partition
				}
				u.produceMessage(topic, target)
			}
		case 'n':
			if loc.kind == "topics" {
				u.createTopic()
			}
		case 'd':
			if topic != "" && group == "" {
				u.topicForm(topic, "Delete topic")
			}
		case 'a':
			if group != "" {
				part := row.partition
				if loc.partition >= 0 {
					part = loc.partition
				}
				u.groupForm(group, loc.topic, topic, part)
			} else if topic != "" {
				u.topicForm(topic, "Configure topic")
			}
		default:
			return ev
		}
	}
	return nil
}

func (u *ui) cycleFocus(reverse bool) {
	if u.tableZoom {
		if u.workspace == 2 {
			u.focus(u.search)
		}
		return
	}
	if u.showGroupOffsets() {
		switch {
		case u.groupOffsets.HasFocus() && reverse:
			u.focus(u.table)
		case u.groupOffsets.HasFocus() || reverse:
			u.focus(u.search)
		default:
			u.focus(u.groupOffsets)
		}
		return
	}
	if u.workspace == 2 && u.inspector != nil {
		if u.inspector.root.HasFocus() {
			if u.inspector.cycle(reverse) {
				return
			}
			if reverse {
				u.focus(u.table)
			} else {
				u.focus(u.search)
			}
		} else {
			u.inspector.focusViewer()
		}
	} else {
		u.focus(u.search)
	}
}

func (u *ui) requestRefresh() {
	u.monitorPaused = false
	u.invalidateMonitor()
	if w := u.watchedGroups[u.current().group]; w != nil {
		*w = groupWatch{}
		u.nextWatchTick.Store(0)
	}
	u.poll()
	if u.workspace != 2 {
		u.say("Refresh requested")
	}
}
func (u *ui) openPicker(topic string) {
	loc := u.pickerHistory[topic]
	if loc == nil {
		loc = &location{kind: "picker", topic: topic, partition: -1}
		u.pickerHistory[topic] = loc
	}
	u.push(loc)
}

func (u *ui) selectedName() string {
	loc := u.current()
	switch loc.kind {
	case "topics":
		return u.selected().topic
	case "topic", "topic-detail":
		return loc.topic
	case "groups", "picker":
		return u.selected().group
	case "group", "group-detail":
		return loc.group
	}
	return ""
}

func (u *ui) selected() tableRow {
	if u.current().kind == "topic-detail" || u.current().kind == "group-detail" {
		return tableRow{partition: -1}
	}
	i := u.current().row
	if i >= 0 && i < len(u.rows) {
		return u.rows[i]
	}
	return tableRow{partition: -1}
}
func (u *ui) selectRow(row int) {
	if u.updatingTable || row <= 0 || row > len(u.rows) {
		return
	}
	loc := u.current()
	if u.workspace == 2 && loc.selected != u.rows[row-1].id {
		u.stopFollowing()
	}
	loc.selected = u.rows[row-1].id
	loc.row = row - 1
	if u.showGroupOffsets() {
		u.updateGroupOffsets()
	}
	if u.workspace == 2 {
		if rec := u.rows[row-1].record; rec != nil {
			u.pin(rec)
		}
	}
}

func (u *ui) openRow() {
	row := u.selected()
	if row.id == "" {
		return
	}
	switch u.current().kind {
	case "topics":
		u.push(&location{kind: "topic", topic: row.topic, partition: -1})
	case "topic":
		u.push(&location{kind: "topic-detail", topic: row.topic, partition: row.partition})
	case "groups", "picker":
		u.push(&location{kind: "group", group: row.group, topic: u.current().topic, partition: -1})
	case "group":
		u.push(&location{kind: "group-detail", group: row.group, topic: row.topic, partition: row.partition})
	case "messages":
		u.inspectSelectedRecord()
	}
}

func (u *ui) inspectSelectedRecord() {
	if u.tableZoom {
		u.tableZoom = false
		u.refreshView()
	}
	if u.inspector != nil {
		u.inspector.focusViewer()
	}
}

func (u *ui) updateControls(kind string) string {
	k := keyHint
	var actions []string
	switch kind {
	case "topics":
		internalAction := "Show internal"
		if u.showInternal {
			internalAction = "Hide internal"
		}
		actions = []string{k("Enter") + " Open", k("g") + " Consumers", k("c") + " Consume", k("p") + " Produce", k("a") + " Manage", k("n") + " Create", k("d") + " Delete", k("h") + " " + internalAction}
	case "topic", "topic-detail":
		actions = []string{k("Esc") + " Back"}
		if kind == "topic" {
			actions = append(actions, k("Enter")+" Partition")
		}
		actions = append(actions, k("g")+" Consumers", k("c")+" Consume", k("p")+" Produce", k("a")+" Manage", k("d")+" Delete")
	case "groups":
		actions = []string{k("Enter") + " Open group", k("Tab") + " Offsets", k("a") + " Manage", k("s") + " Sort", k("r") + " Refresh"}
	case "picker":
		actions = []string{k("Esc") + " Back", k("Enter") + " Open group", k("Tab") + " Offsets", k("a") + " Manage", k("/") + " Search", k("s") + " Sort", k("r") + " Refresh"}
	case "group", "group-detail":
		actions = []string{k("Esc") + " Back"}
		if kind == "group" {
			actions = append(actions, k("Enter")+" Partition")
		}
		actions = append(actions, k("a")+" Manage", k("c")+" Consume")
		if kind == "group" {
			actions = append(actions, k("s")+" Sort")
		} else {
			actions = append(actions, k("r")+" Refresh")
		}
	case "messages":
		follow := tview.Escape("[ ] Follow")
		if u.followLatest {
			follow = "[black:" + u.accent.String() + ":b]" + tview.Escape("[x] Follow") + "[-:-:-]"
		}
		actions = []string{k("Esc") + " Back", k("c") + " Consume", k("i") + " Records/Payload", k("p") + " Pause", k("x") + " Stop",
			k("f") + " " + follow, k("z") + " Zoom focused pane", k("w") + " Compare", k("a") + " Select all", k("n") + " Unselect all"}
	}
	if kind != "messages" {
		actions = append(actions, k("y")+" Copy name")
	}
	controls := strings.Join(actions, "  ")
	u.controls.SetText(controls)
	return controls
}

func (u *ui) refreshView() {
	if u.shell == nil {
		return
	}
	loc := u.current()
	showInspector := loc.kind == "messages" && !u.tableZoom
	showOffsets := u.showGroupOffsets()
	offsetsBeside := showOffsets && u.width >= 175
	if !showInspector && u.inspector != nil {
		u.inspector.setPreviewVisible(false)
	}
	header := "Katui"
	if u.b.skipsTLSVerification() {
		header += "  ·  TLS verification off"
	}
	if u.b.cluster != "" {
		if u.b.profileName != "" {
			header += "  ·  " + safe(u.b.profileName, false)
		}
		header += fmt.Sprintf("  ·  %s  ·  poll %s", safe(u.b.cluster, false), u.b.interval)
	}
	u.header.SetText(header)
	var labels []string
	for i, label := range u.workspaceNames() {
		if i == u.workspace {
			label = "[black:" + u.accent.String() + ":b]" + label + "[-:-:-]"
		}
		labels = append(labels, keyHint(strconv.Itoa(i+1))+" "+label)
	}
	u.tabs.SetText(strings.Join(labels, "  "))
	if u.workspace >= clustersWorkspace {
		if u.layout != loc.kind {
			u.layout = loc.kind
			u.shell.Clear().AddItem(u.header, 1, 0, false).AddItem(u.tabs, 1, 0, false).AddItem(u.mainPane(), 0, 1, true)
		}
		return
	}
	controls := u.updateControls(loc.kind)
	controlRows := 1
	if u.width > 0 && tview.TaggedStringWidth(controls) > u.width {
		controlRows = len(tview.WordWrap(controls, u.width))
	}
	layout := fmt.Sprintf("%s/%t/%t/%d/%t", loc.kind, u.tableZoom, u.width < 100, controlRows, offsetsBeside)
	if layout != u.layout {
		u.layout = layout
		u.body.Clear()
		statusRows := 2
		if loc.kind == "messages" {
			statusRows = 4
		}
		u.shell.Clear().AddItem(u.header, 1, 0, false)
		if !u.tableZoom {
			u.shell.AddItem(u.tabs, 1, 0, false).AddItem(u.controls, controlRows, 0, false)
		}
		if !u.tableZoom || loc.kind == "messages" {
			u.shell.AddItem(u.search, 1, 0, false)
		}
		u.shell.AddItem(u.body, 0, 1, true).AddItem(u.status, statusRows, 0, false)
		if showInspector {
			if u.inspector == nil {
				u.inspector = u.newPayloadPane(false, false, nil)
			}
			if u.width < 100 {
				u.body.SetDirection(tview.FlexRow)
			} else {
				u.body.SetDirection(tview.FlexColumn)
			}
			u.body.AddItem(&messageList{u.table, u}, 0, 1, true).AddItem(u.inspector.root, 0, 1, false)
		} else if showOffsets {
			if offsetsBeside {
				u.body.SetDirection(tview.FlexColumn).AddItem(u.table, 0, 1, true).AddItem(u.groupOffsets, 54, 0, false)
			} else {
				u.body.SetDirection(tview.FlexRow).AddItem(u.table, 0, 1, true).AddItem(u.groupOffsets, 6, 0, false)
			}
		} else {
			pane := u.mainPane()
			if loc.kind == "messages" {
				pane = &messageList{u.table, u}
			}
			u.body.SetDirection(tview.FlexColumn).AddItem(pane, 0, 1, true)
		}
	}
	title := loc.kind
	if loc.topic != "" {
		title += " · " + safe(loc.topic, false)
	}
	if loc.group != "" {
		title += " · " + safe(loc.group, false)
	}
	if loc.kind == "messages" {
		title = "Records · " + safe(u.readTopic, false)
	}
	u.table.SetBorder(true).SetTitle(" " + tview.Escape(title) + " ")
	u.detail.SetBorder(true).SetTitle(" " + tview.Escape(title) + " ")
	if loc.kind == "topic-detail" || loc.kind == "group-detail" {
		// Subtract the header, footer, and pane borders, plus the navigation
		// rows that are visible when the pane is not zoomed.
		detailHeight := u.height - 5
		if !u.tableZoom {
			detailHeight -= 2 + controlRows
		}
		text := u.partitionDetail(loc, detailHeight)
		if text != u.detail.GetText(false) {
			u.detail.SetText(text)
		}
	} else {
		header, width, rows := u.browserRows(loc)
		u.renderTable(header, width, rows)
		if showOffsets {
			u.updateGroupOffsets()
		}
	}
	if loc.kind == "messages" {
		if showInspector {
			u.inspector.setPreviewVisible(true)
		}
		u.readerViewDirty.Store(false)
		u.nextReaderRefresh = time.Now().Add(50 * time.Millisecond)
	}
	u.updateStatus()
}

func (u *ui) renderTable(header []string, width []int, rows []tableRow) {
	loc := u.current()
	row := loc.row
	for i, r := range rows {
		if r.id == loc.selected {
			row = i
			break
		}
	}
	if loc.kind == "messages" && u.followLatest {
		row = len(rows) - 1
	}
	row = max(0, min(len(rows)-1, row))
	u.updatingTable = true
	top, _ := u.table.GetOffset()
	u.tableContent = &browserTableContent{
		header: browserCell(header, width, loc.horizontal).SetTextColor(u.accent).SetSelectable(false),
		rows:   rows, widths: width, skip: loc.horizontal, accent: u.accent,
	}
	u.table.SetContent(u.tableContent)
	u.rows = rows
	u.table.SetSelectable(len(rows) > 0, false)
	if len(rows) > 0 {
		loc.selected = rows[row].id
		loc.row = row
		u.table.Select(row+1, 0).SetOffset(top, 0)
		if loc.kind == "messages" && rows[row].record != nil {
			u.pin(rows[row].record)
		}
	} else {
		loc.selected = ""
		loc.row = 0
		u.table.Select(0, 0).SetOffset(0, 0)
		if loc.kind == "messages" {
			u.pin(nil)
		}
	}
	u.updatingTable = false
}

// tview requests visible rows (and the selection) as it draws or scrolls.
// Keep cells within this snapshot so a live refresh cannot reuse stale styles.
type browserTableContent struct {
	tview.TableContentReadOnly
	header *tview.TableCell
	rows   []tableRow
	widths []int
	skip   int
	accent tcell.Color
}

func (c *browserTableContent) GetRowCount() int    { return 1 + len(c.rows) }
func (c *browserTableContent) GetColumnCount() int { return 1 }
func (c *browserTableContent) GetCell(row, column int) *tview.TableCell {
	if column != 0 || row < 0 || row > len(c.rows) {
		return nil
	}
	if row == 0 {
		return c.header
	}
	r := &c.rows[row-1]
	if r.cell != nil {
		return r.cell
	}
	if r.record != nil {
		r.cell = r.record.displayLine(c, r).cell
		return r.cell
	}
	cell := browserCell(r.cells, c.widths, c.skip)
	if r.alertColor != tcell.ColorDefault {
		cell.SetTextColor(r.alertColor)
		cell.SetSelectedStyle(tcell.StyleDefault.Foreground(tcell.ColorBlack).Background(r.alertColor).Bold(true))
	}
	r.cell = cell
	return cell
}

// Browser rows use a fixed display width for each column. A single table
// cell per row lets the viewport scroll in terminal cells within a column.
func browserCell(values []string, widths []int, skip int) *tview.TableCell {
	return tview.NewTableCell(tview.Escape(browserLine(values, widths, skip))).SetExpansion(1)
}

func browserLine(values []string, widths []int, skip int) string {
	var out strings.Builder
	for i, value := range values {
		if i > 0 {
			out.WriteByte(' ')
		}
		value = safe(value, false)
		w := widths[i]
		if size := uniseg.StringWidth(value); size <= w {
			out.WriteString(value)
			out.WriteString(strings.Repeat(" ", w-size))
		} else {
			part, _ := splitDisplay(value, w-1)
			out.WriteString(part)
			out.WriteString(strings.Repeat(" ", max(0, w-1-uniseg.StringWidth(part))))
			out.WriteRune('…')
		}
	}
	_, visible := splitDisplay(out.String(), skip)
	return visible
}
func splitDisplay(s string, cells int) (string, string) {
	g := uniseg.NewGraphemes(s)
	width := 0
	for g.Next() {
		start, end := g.Positions()
		w := g.Width()
		if width+w > cells {
			if width < cells {
				return s[:start], strings.Repeat(" ", width+w-cells) + s[end:]
			}
			return s[:start], s[start:]
		}
		width += w
	}
	return s, ""
}

func tableCell(value string, width int) *tview.TableCell {
	value = safe(value, false)
	escaped := tview.Escape(value)
	n := tview.TaggedStringWidth(escaped)
	if n < width {
		escaped += strings.Repeat(" ", width-n)
	}
	return tview.NewTableCell(escaped).SetMaxWidth(width)
}
func safe(s string, multiline bool) string {
	var out strings.Builder
	for _, r := range strings.ToValidUTF8(s, "�") {
		if multiline && (r == '\n' || r == '\t') {
			out.WriteRune(r)
			continue
		}
		if unicode.IsControl(r) || (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) || r == 0x200e || r == 0x200f || r == 0x061c {
			quoted := strconv.QuoteToASCII(string(r))
			out.WriteString(quoted[1 : len(quoted)-1])
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}
func integer(n int64) string {
	text := strconv.FormatInt(n, 10)
	start := 0
	if n < 0 {
		start = 1
	}
	for i := len(text) - 3; i > start; i -= 3 {
		text = text[:i] + "," + text[i:]
	}
	return text
}
func number(n *int64) string {
	if n == nil {
		return "?"
	}
	return integer(*n)
}
func binarySize(n *int64) string {
	if n == nil {
		return "?"
	}
	if *n < 1024 {
		return integer(*n) + " B"
	}
	value := float64(*n)
	for _, unit := range []string{"KiB", "MiB", "GiB", "TiB", "PiB"} {
		value /= 1024
		if value < 1024 || unit == "PiB" {
			return fmt.Sprintf("%.1f %s", value, unit)
		}
	}
	return "?"
}
func speed(rate float64, known bool) string {
	if !known {
		return "?"
	}
	return fmt.Sprintf("%.1f", rate)
}
func percent(rate float64, known bool) string {
	if !known {
		return "?"
	}
	return fmt.Sprintf("%.1f%%", rate)
}
func clock(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.Local().Format("01-02 15:04:05")
}
func has(value, query string) bool {
	return strings.Contains(strings.ToLower(value), strings.ToLower(query))
}
func age(t time.Time) string {
	if t.IsZero() {
		return "?"
	}
	return max(0, time.Since(t)).Round(time.Second).String()
}
func sortedRows(rows []tableRow, rank bool) {
	sort.SliceStable(rows, func(i, j int) bool {
		if rank && rows[i].rankInteger != rows[j].rankInteger {
			return rows[i].rankInteger > rows[j].rankInteger
		}
		if rank && rows[i].rank != rows[j].rank {
			return rows[i].rank > rows[j].rank
		}
		if rows[i].order != rows[j].order {
			return rows[i].order < rows[j].order
		}
		return rows[i].id < rows[j].id
	})
}
