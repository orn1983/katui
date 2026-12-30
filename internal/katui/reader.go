package katui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const (
	startEnd = iota
	startRecent
	startBeginning
	startTimestamp
	startOffset
)

var starts = []string{"Live/end", "Recent offsets", "Retained beginning", "Timestamp", "Exact offset"}
var operators = []string{"Contains", "Starts with", "Equals"}
var errReaderOffset = errors.New("starting offset is outside the available range")

type consumeOptions struct {
	partitions            []int32
	start, keyOp, valueOp int
	recent, limit, offset int64
	timestamp, key, value string
	follow                bool
}
type readerSession struct {
	cancel context.CancelFunc
	paused atomic.Bool
	wake   chan struct{}
}

func (s *readerSession) setPaused(paused bool) {
	s.paused.Store(paused)
	if !paused {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

type readerUpdate struct {
	state, info      string
	scanned, matched int64
	topicID          kadm.TopicID
	records          []*storedRecord
}

type recordID struct {
	partKey
	offset int64
}

func (id recordID) String() string { return fmt.Sprintf("%s@%d", id.partKey, id.offset) }

type storedRecord struct {
	id                           recordID
	timestamp                    time.Time
	key, value                   []byte
	headers                      []kgo.RecordHeader
	protoTypeHints               []string
	headerCount, valueSize, cost int
	fullPath                     string
	valueHash                    [sha256.Size]byte
	store                        *payloadStore
	listID, listFilter           string
	listMatch                    bool
	listLine                     *recordDisplayLine
}

func (r *storedRecord) fullAvailable() bool {
	return !r.truncated() || r.fullPath != ""
}

func (r *storedRecord) openFull() (io.ReadCloser, error) {
	if !r.fullAvailable() {
		return nil, errPayloadQuota
	}
	if r.fullPath == "" {
		return io.NopCloser(bytes.NewReader(r.value)), nil
	}
	file, err := r.store.open(r.fullPath)
	if err != nil {
		return nil, fmt.Errorf("original unavailable: %w", err)
	}
	return file, nil
}

func (r *storedRecord) full() ([]byte, error) {
	if !r.truncated() && r.fullPath == "" {
		return r.value, nil
	}
	file, err := r.openFull()
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, int64(r.valueSize)+1))
	if err == nil && len(data) != r.valueSize {
		err = errors.New("retained payload is incomplete")
	}
	return data, err
}

func (r *storedRecord) truncated() bool { return r.valueSize > len(r.value) }

func (r *storedRecord) releasePayload() {
	if r.store != nil && r.fullPath != "" {
		r.store.remove(r.fullPath)
	}
}

func (r *storedRecord) discardPayload() {
	if r.store != nil && r.fullPath != "" {
		r.store.discard(r.fullPath)
	}
}

func clip(data []byte, n int) []byte {
	if data == nil {
		return nil
	}
	// Keep text previews valid across the storage and display limits. Leave
	// binary prefixes byte-exact and only check the full input for split runes.
	if n < len(data) && !utf8.RuneStart(data[n]) && utf8.Valid(data) {
		for !utf8.RuneStart(data[n]) {
			n--
		}
	}
	return append([]byte{}, data[:min(n, len(data))]...)
}
func saveRecord(r *kgo.Record, store *payloadStore) (*storedRecord, error) {
	record := &storedRecord{id: recordID{partKey{r.Topic, r.Partition}, r.Offset}, timestamp: r.Timestamp, key: clip(r.Key, 4096),
		value: clip(r.Value, 65536), headerCount: len(r.Headers), valueSize: len(r.Value), store: store}
	if r.Timestamp.Equal(time.UnixMilli(-1)) {
		record.timestamp = time.Time{}
	}
	record.cost = 128 + len(record.key) + len(record.value) + len(record.id.Topic)
	for i, header := range r.Headers {
		// Use the complete value for type matching, even when it is outside
		// the displayed header preview. Account for the retained bytes.
		if protoreflect.FullName(header.Value).IsValid() {
			hint := string(header.Value)
			record.protoTypeHints = append(record.protoTypeHints, hint)
			record.cost += len(hint) + 16
		}
		if i >= 64 {
			continue
		}
		name := strings.Clone(header.Key[:min(len(header.Key), 256)])
		value := clip(header.Value, 1024)
		record.headers = append(record.headers, kgo.RecordHeader{Key: name, Value: value})
		record.cost += len(name) + len(value) + 32
	}
	if record.truncated() {
		path, err := store.save(r.Value)
		if err != nil && !errors.Is(err, errPayloadQuota) {
			return nil, err
		}
		record.fullPath = path
		if path == "" {
			// Verify the entire value if a web inspector reads it back from Kafka.
			record.valueHash = sha256.Sum256(r.Value)
		}
	}
	return record, nil
}

func timestamp(text string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02"} {
		if at, err := time.Parse(layout, strings.TrimSpace(text)); err == nil {
			if at.UnixMilli() < 0 {
				return time.Time{}, errors.New("timestamp cannot precede the Unix epoch")
			}
			return at, nil
		}
	}
	return time.Time{}, errors.New("use an ISO 8601 timestamp, e.g. 2025-03-14T12:00:00Z")
}
func predicate(data []byte, pattern string, op int) bool {
	if pattern == "" {
		return true
	}
	s := strings.ToLower(strings.ToValidUTF8(string(data), "�"))
	switch op {
	case 1:
		return strings.HasPrefix(s, pattern)
	case 2:
		return s == pattern
	default:
		return strings.Contains(s, pattern)
	}
}

type partitionSelector struct {
	list    *tview.Table
	ids     []partKey
	checked map[partKey]bool
	commits map[partKey]int64
	changed func()
}

func newPartitionSelector(u *ui, showCommitted bool) *partitionSelector {
	s := &partitionSelector{checked: map[partKey]bool{}}
	if showCommitted {
		s.commits = map[partKey]int64{}
	}
	s.list = newRowTable(s.firstRow())
	s.list.SetBorder(true).SetTitle(" Partitions · " + keyHint("Alt+P") + " · " + keyHint("Space") + " ")
	s.list.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
		if e.Key() == tcell.KeyRune && e.Rune() == ' ' {
			row, _ := s.list.GetSelection()
			s.toggle(row)
			return nil
		}
		return u.viewerKeys(e, s.list, nil)
	})
	s.list.SetSelectedFunc(func(r, _ int) { s.toggle(r) })
	return s
}
func (s *partitionSelector) firstRow() int {
	if s.commits != nil {
		return 1
	}
	return 0
}
func (s *partitionSelector) toggle(row int) {
	i := row - s.firstRow()
	if i >= 0 && i < len(s.ids) {
		k := s.ids[i]
		s.checked[k] = !s.checked[k]
		s.draw()
	}
}
func (s *partitionSelector) every(on bool) {
	for _, id := range s.ids {
		s.checked[id] = on
	}
	s.draw()
}
func (s *partitionSelector) selected() []partKey {
	keys := []partKey{}
	for _, id := range s.ids {
		if s.checked[id] {
			keys = append(keys, id)
		}
	}
	return keys
}
func (s *partitionSelector) draw() {
	row, col := s.list.GetSelection()
	top, left := s.list.GetOffset()
	s.list.Clear()
	first := s.firstRow()
	if first != 0 {
		for col, title := range []string{"Use", "Committed", "P", "Topic"} {
			s.list.SetCell(0, col, tview.NewTableCell(title).SetSelectable(false))
		}
	}
	for i, id := range s.ids {
		state := "○ OFF"
		color := tcell.ColorSilver
		if s.checked[id] {
			state = "✓ ON "
			color = tcell.ColorLightGreen
		}
		r := first + i
		s.list.SetCell(r, 0, tview.NewTableCell(state).SetTextColor(color))
		if first != 0 {
			s.list.SetCell(r, 1, tableCell(integer(s.commits[id]), 25)).
				SetCell(r, 2, tview.NewTableCell(strconv.Itoa(int(id.Partition)))).
				SetCell(r, 3, tview.NewTableCell(tview.Escape(safe(id.Topic, false))))
		} else {
			s.list.SetCell(r, 1, tview.NewTableCell(tview.Escape(safe(id.String(), false))))
		}
	}
	selection := 0
	if len(s.ids) > 0 {
		selection = min(max(first, row), first+len(s.ids)-1)
	}
	s.list.SetSelectable(len(s.ids) > 0, false).Select(selection, col).SetOffset(top, left)
	if s.changed != nil {
		s.changed()
	}
}
func (u *ui) consume(topic string, id int32) {
	opts, previous := u.readers[topic]
	if !previous {
		opts = consumeOptions{start: startRecent, recent: 100, limit: 1000}
	}
	selector := newPartitionSelector(u, false)
	form := tview.NewForm().SetItemPadding(0)
	start := dropdown(form, buttonLabel("Start", "Alt+S"), starts, opts.start, nil)
	recent := field(form, buttonLabel("Recent per partition", "Alt+R"), strconv.FormatInt(opts.recent, 10))
	stamp := field(form, buttonLabel("Timestamp", "Alt+T"), opts.timestamp)
	offset := field(form, buttonLabel("Offset per partition", "Alt+E"), strconv.FormatInt(opts.offset, 10))
	key := field(form, buttonLabel("Key filter", "Alt+K"), opts.key)
	keyOp := dropdown(form, buttonLabel("Key operator", "Alt+O"), operators, opts.keyOp, nil)
	value := field(form, buttonLabel("Value filter", "Alt+V"), opts.value)
	valueOp := dropdown(form, buttonLabel("Value operator", "Alt+W"), operators, opts.valueOp, nil)
	limit := field(form, buttonLabel("Matching limit", "Alt+L"), strconv.FormatInt(opts.limit, 10))
	follow := check(form, buttonLabel("Keep following", "Alt+F"), opts.follow)
	liveFollow := tview.NewCheckbox().SetLabel("Keep following (Live)").SetChecked(true).SetDisabled(true)
	// tview sizes the label column from the visible items. Reserve the width
	// of the longest start setting and one detail row across all modes.
	startLabelWidth := tview.TaggedStringWidth(start.GetLabel())
	detailLabelWidth := max(tview.TaggedStringWidth(recent.GetLabel()),
		tview.TaggedStringWidth(stamp.GetLabel()), tview.TaggedStringWidth(offset.GetLabel()))
	start.SetLabel(start.GetLabel() + strings.Repeat(" ", max(0, detailLabelWidth-startLabelWidth)))
	startSpacer := tview.NewTextView().SetSize(1, 0).SetScrollable(false)
	renderForm := func(mode int) {
		form.Clear(false).AddFormItem(start)
		switch mode {
		case startRecent:
			form.AddFormItem(recent)
		case startTimestamp:
			form.AddFormItem(stamp)
		case startOffset:
			form.AddFormItem(offset)
		default:
			form.AddFormItem(startSpacer)
		}
		form.AddFormItem(key).AddFormItem(keyOp).AddFormItem(value).AddFormItem(valueOp).AddFormItem(limit)
		if mode == startEnd {
			form.AddFormItem(liveFollow)
		} else {
			form.AddFormItem(follow)
		}
	}
	renderForm(opts.start)
	start.SetSelectedFunc(func(_ string, mode int) {
		renderForm(mode)
		focusForm(u, form, 0)
	})
	split := tview.NewFlex().SetDirection(tview.FlexRow).AddItem(selector.list, 0, 1, true).AddItem(form, 0, 2, false)
	d := u.dialog("Consume · "+topic, split, selector.list)
	d.focusables = []tview.Primitive{selector.list, form}
	if u.width >= 100 {
		split.SetDirection(tview.FlexColumn)
	}
	d.say("Loading partitions…")
	loading := true
	selector.changed = func() {
		d.hint(fmt.Sprintf("%d / %d partitions selected\n", len(selector.selected()), len(selector.ids)) + keyHint("Alt+C") + " Start from any field")
	}
	goRead := func() {
		if loading {
			return
		}
		selected := selector.selected()
		if len(selected) == 0 {
			d.say("Select at least one partition")
			return
		}
		opts.partitions = nil
		for _, p := range selected {
			opts.partitions = append(opts.partitions, p.Partition)
		}
		opts.start, _ = start.GetCurrentOption()
		opts.keyOp, _ = keyOp.GetCurrentOption()
		opts.valueOp, _ = valueOp.GetCurrentOption()
		opts.key = key.GetText()
		opts.value = value.GetText()
		opts.timestamp = stamp.GetText()
		opts.follow = follow.IsChecked()
		switch opts.start {
		case startRecent:
			n := nonnegative(recent.GetText())
			if n == nil {
				d.say("Recent offsets must be a nonnegative integer")
				return
			}
			opts.recent = *n
		case startTimestamp:
			if _, err := timestamp(opts.timestamp); err != nil {
				d.say(err.Error())
				return
			}
		case startOffset:
			n := nonnegative(offset.GetText())
			if n == nil {
				d.say("Starting offset must be a nonnegative integer")
				return
			}
			opts.offset = *n
		}
		n := nonnegative(limit.GetText())
		if n == nil {
			d.say("Matching limit must be a nonnegative integer")
			return
		}
		opts.limit = *n
		if err := u.beginReader(topic, opts); err != nil {
			d.say(err.Error())
			return
		}
		u.readers[topic] = opts
		d.close()
		u.refreshView()
		u.focus(u.table)
	}
	d.button("All", "a", func() { selector.every(true) })
	d.button("None", "n", func() { selector.every(false) })
	ctx, cancel := context.WithTimeout(u.ctx, u.b.timeout)
	d.cancel = func() {
		cancel()
		d.close()
	}
	d.button("Cancel", "Esc", d.cancel)
	goBtn := d.button("Start", "Alt+C", goRead).SetDisabled(true)
	fieldKeys := map[rune]tview.FormItem{
		's': start, 'r': recent, 't': stamp, 'e': offset, 'k': key,
		'o': keyOp, 'v': value, 'w': valueOp, 'l': limit, 'f': follow,
	}
	d.keymap(func(e *tcell.EventKey) bool {
		switch a := alt(e); a {
		case 'p':
			u.app.SetFocus(selector.list)
		default:
			if item := fieldKeys[a]; item != nil {
				focusForm(u, form, form.GetFormItemIndex(item.GetLabel()))
				return true
			}
			return false
		}
		return true
	})
	capture := d.root.GetInputCapture()
	d.root.SetInputCapture(func(e *tcell.EventKey) *tcell.EventKey {
		if !start.HasFocus() {
			return capture(e)
		}
		// While expanded, tview routes keys to the dropdown's internal list.
		// Translate navigation before that list can interpret letters as text.
		switch shortcutRune(e) {
		case 'j':
			e = tcell.NewEventKey(tcell.KeyDown, 0, 0)
		case 'k':
			e = tcell.NewEventKey(tcell.KeyUp, 0, 0)
		}
		switch e.Key() {
		case tcell.KeyEscape:
			if list, ok := u.app.GetFocus().(*tview.List); ok && start.IsOpen() {
				index, _ := start.GetCurrentOption()
				list.SetCurrentItem(index)
			}
		case tcell.KeyEnter, tcell.KeyUp, tcell.KeyDown, tcell.KeyHome, tcell.KeyEnd, tcell.KeyPgUp, tcell.KeyPgDn:
		case tcell.KeyTab, tcell.KeyBacktab:
			if start.IsOpen() {
				return nil
			}
		default:
			if !start.IsOpen() && alt(e) != 0 {
				capture(e)
			}
			return nil
		}
		return capture(e)
	})
	populate := func(md kadm.TopicDetail) {
		if d.closed {
			return
		}
		loading = false
		if md.Err != nil {
			d.say(md.Err.Error())
			return
		}
		for _, p := range md.Partitions.Numbers() {
			k := partKey{topic, p}
			selector.ids = append(selector.ids, k)
			selector.checked[k] = id == p || id < 0 && (!previous || slices.Contains(opts.partitions, p))
		}
		selector.draw()
		goBtn.SetDisabled(len(selector.ids) == 0)
	}
	if md, ok := u.metadata[topic]; ok && md.Err == nil {
		cancel()
		populate(md)
		return
	}
	go func() {
		defer cancel()
		metadata, err := u.b.metadata(ctx, topic)
		u.post(func() {
			if err != nil {
				d.say(err.Error())
				return
			}
			if md, ok := metadata[topic]; ok {
				populate(md)
			} else {
				d.say("Topic is unavailable")
			}
		})
	}()
}
func (u *ui) beginReader(topic string, opts consumeOptions) error {
	if u.store == nil {
		dir, err := os.MkdirTemp("", "katui-payloads-*")
		if err != nil {
			return err
		}
		limit := int64(payloadQuota)
		if u.b.payloadStorageSet {
			limit = u.b.payloadStorage
		}
		u.store = newPayloadStore(dir, limit)
	}
	u.stopReader()
	u.resetMessages()
	u.reloadInspectorPreferences()
	u.readTopic = topic
	// Apply Live to this read only. Preserve the user's setting for other starts.
	if opts.start == startEnd {
		opts.follow = true
	}
	u.readOptions = opts
	if u.workspace != 2 {
		u.workspaceBeforeMessages = u.workspace
		u.changeWorkspace(2)
	}
	ctx, cancel := context.WithCancel(u.ctx)
	session := &readerSession{cancel: cancel, wake: make(chan struct{}, 1)}
	u.reader = session
	u.readerState = readerUpdate{state: "CONNECTING"}
	go u.b.readRecords(ctx, session, topic, opts, u.store, func(update readerUpdate) {
		posted := u.post(func() {
			if u.reader != session {
				for _, r := range update.records {
					r.discardPayload()
				}
				return
			}
			if session.paused.Load() && update.state == "READING" {
				update.state = "PAUSED"
			}
			u.readerState = update
			u.readerState.records = nil
			for _, r := range update.records {
				u.buffer(r)
			}
			if u.workspace == 2 && len(update.records) > 0 {
				u.readerViewDirty.Store(true)
			}
		})
		if !posted {
			for _, r := range update.records {
				r.releasePayload()
			}
		}
	})
	return nil
}
func (u *ui) stopReader() {
	if u.reader != nil {
		u.reader.cancel()
		u.reader = nil
		u.readerState.state = "STOPPED"
		u.readerState.info = ""
	}
}
func (u *ui) pauseReader() {
	if u.reader == nil || u.readerState.state == "COMPLETE" || u.readerState.state == "ERROR" {
		return
	}
	r := u.reader
	paused := !r.paused.Load()
	r.setPaused(paused)
	if paused {
		u.readerState.state = "PAUSED"
	} else {
		u.readerState.state = "READING"
	}
	u.updateStatus()
}

type readPosition struct {
	next, end int64
}

type readerFetch struct {
	leader     int32
	partitions []int32
}

func readerFetches(md kadm.TopicDetail, positions map[int32]readPosition, opts consumeOptions, round uint64) ([]readerFetch, error) {
	var fetches []readerFetch
	byLeader := make(map[int32][]int32)
	for _, id := range opts.partitions {
		pos := positions[id]
		if !opts.follow && pos.next >= pos.end {
			continue
		}
		p, ok := md.Partitions[id]
		if !ok {
			return nil, kerr.UnknownTopicOrPartition
		}
		if p.Err != nil {
			return nil, p.Err
		}
		if p.Leader < 0 {
			return nil, kerr.LeaderNotAvailable
		}
		if opts.follow {
			byLeader[p.Leader] = append(byLeader[p.Leader], id)
		} else {
			// A single-partition request distinguishes a compacted tail from
			// an empty reply caused by another partition using the byte budget.
			fetches = append(fetches, readerFetch{p.Leader, []int32{id}})
		}
	}
	for leader, ids := range byLeader {
		// Only the first nonempty partition is guaranteed its oversized batch.
		// Give each partition that position once per cycle on its own broker.
		first := int(round % uint64(len(ids)))
		if first != 0 {
			ids = slices.Concat(ids[first:], ids[:first])
		}
		fetches = append(fetches, readerFetch{leader, ids})
	}
	return fetches, nil
}

func (b *broker) readerPositions(ctx context.Context, topic string, o consumeOptions) (map[int32]readPosition, error) {
	high, err := b.admin.ListEndOffsets(ctx, topic)
	if err != nil {
		return nil, err
	}
	low, err := b.admin.ListStartOffsets(ctx, topic)
	if err != nil {
		return nil, err
	}
	var at kadm.ListedOffsets
	if o.start == startTimestamp {
		t, err := timestamp(o.timestamp)
		if err != nil {
			return nil, err
		}
		at, err = b.admin.ListOffsetsAfterMilli(ctx, t.UnixMilli(), topic)
		if err != nil {
			return nil, err
		}
	}
	positions := map[int32]readPosition{}
	for _, id := range o.partitions {
		k := partKey{topic, id}
		lo, err := listed(low, k)
		if err != nil {
			return nil, err
		}
		hi, err := listed(high, k)
		if err != nil {
			return nil, err
		}
		if *hi < *lo {
			return nil, fmt.Errorf("%s: captured end precedes retained beginning", k)
		}
		next := *hi
		switch o.start {
		case startRecent:
			next = max(*lo, *hi-o.recent)
		case startBeginning:
			next = *lo
		case startTimestamp:
			n, err := listed(at, k)
			if err != nil {
				return nil, err
			}
			next = max(*lo, min(*hi, *n))
		case startOffset:
			if o.offset < *lo || o.offset > *hi {
				return nil, fmt.Errorf("%s: %w (requested %d, available %d–%d)", k, errReaderOffset, o.offset, *lo, *hi)
			}
			next = o.offset
		}
		positions[id] = readPosition{next, *hi}
	}
	return positions, nil
}

// Fetch a single topic from one leader, without joining a group or moving
// any consumer offsets. Both the reader and on-demand reads use this path.
func (b *broker) fetchPartitions(ctx context.Context, md kadm.TopicDetail, batch readerFetch, positions map[int32]readPosition, maxBytes int32) ([]kmsg.FetchResponseTopicPartition, error) {
	request := kmsg.NewPtrFetchRequest()
	request.MaxWaitMillis = 250
	request.MinBytes = 1
	request.MaxBytes = maxBytes
	request.SessionID = 0
	request.SessionEpoch = -1
	t := kmsg.NewFetchRequestTopic()
	t.Topic = md.Topic
	t.TopicID = [16]byte(md.ID)
	for _, id := range batch.partitions {
		item := kmsg.NewFetchRequestTopicPartition()
		item.Partition = id
		item.FetchOffset = positions[id].next
		item.PartitionMaxBytes = min(maxBytes, 2<<20)
		item.CurrentLeaderEpoch = md.Partitions[id].LeaderEpoch
		t.Partitions = append(t.Partitions, item)
	}
	request.Topics = []kmsg.FetchRequestTopic{t}
	response, err := b.client.Broker(int(batch.leader)).Request(ctx, request)
	if err != nil {
		return nil, err
	}
	fetch := response.(*kmsg.FetchResponse)
	if err := kerr.ErrorForCode(fetch.ErrorCode); err != nil {
		return nil, err
	}
	for _, ft := range fetch.Topics {
		if fetch.Version >= 13 && ft.TopicID == t.TopicID || fetch.Version < 13 && ft.Topic == t.Topic {
			return ft.Partitions, nil
		}
	}
	return nil, io.ErrUnexpectedEOF
}

func (b *broker) readRecords(ctx context.Context, s *readerSession, topic string, o consumeOptions, store *payloadStore, send func(readerUpdate)) {
	state := readerUpdate{state: "CONNECTING"}
	defer func() {
		for _, r := range state.records {
			r.releasePayload()
		}
	}()
	emit := func(name, info string) { state.state = name; state.info = info; send(state); state.records = nil }
	// The reader owns its transport, so recovery can discard stale connections
	// without resetting its cursors or disturbing monitoring.
	opts, err := b.kafkaOptions(b.config)
	if err != nil {
		emit("ERROR", err.Error())
		return
	}
	connection := &broker{options: b.options}
	defer func() {
		if connection.client != nil {
			connection.client.Close()
		}
	}()

	var positions map[int32]readPosition
	var md kadm.TopicDetail
	retry := time.Second
	var nextMetadata time.Time
	var reportedScanned int64
	var round uint64
	decompressor := kgo.DefaultDecompressor()
	key, value := strings.ToLower(o.key), strings.ToLower(o.value)
	for ctx.Err() == nil {
		if s.paused.Load() {
			emit("PAUSED", "")
			select {
			case <-s.wake:
				continue
			case <-ctx.Done():
				return
			}
		}
		req, cancel := context.WithTimeout(ctx, b.timeout)
		var err error
		if connection.client == nil {
			connection.client, err = kgo.NewClient(opts...)
			if err != nil {
				cancel()
				emit("ERROR", err.Error())
				return
			}
			connection.admin = kadm.NewClient(connection.client)
		}
		if time.Now().After(nextMetadata) {
			topics, e := connection.metadata(req, topic)
			if e != nil {
				err = e
			} else if t, ok := topics[topic]; !ok {
				err = kerr.UnknownTopicOrPartition
			} else if t.Err != nil {
				err = t.Err
			} else if md.Topic != "" && t.ID != md.ID {
				cancel()
				emit("ERROR", "The topic identity changed; start a new reader.")
				return
			} else {
				md = t
				state.topicID = md.ID
				nextMetadata = time.Now().Add(30 * time.Second)
			}
		}
		if err == nil && positions == nil {
			positions, err = connection.readerPositions(req, topic, o)
		}
		if err == nil {
			var fetches []readerFetch
			fetches, err = readerFetches(md, positions, o, round)
			if err == nil && len(fetches) == 0 {
				cancel()
				emit("COMPLETE", "Captured end reached")
				return
			}
			round++
			// Parsing and cursor movement use the broker's batches, including
			// control batches and compacted offset gaps.
			for _, nextFetch := range fetches {
				ids := nextFetch.partitions
				partitions, e := connection.fetchPartitions(req, md, nextFetch, positions, 8<<20)
				if e != nil {
					err = e
					break
				}
				pending := make(map[int32]struct{}, len(ids))
				for _, id := range ids {
					pending[id] = struct{}{}
				}
				for i := range partitions {
					p := &partitions[i]
					if _, expected := pending[p.Partition]; !expected {
						continue
					}
					delete(pending, p.Partition)
					position := positions[p.Partition]
					result, next := kgo.ProcessFetchPartition(kgo.ProcessFetchPartitionOpts{Topic: topic, Partition: p.Partition, Offset: position.next}, p, decompressor, nil)
					if result.Err != nil {
						err = result.Err
						continue
					}
					for _, r := range result.Records {
						if !o.follow && r.Offset >= position.end {
							break
						}
						if r.Offset < position.next {
							continue
						}
						position.next = r.Offset + 1
						positions[p.Partition] = position
						state.scanned++
						if !predicate(r.Key, key, o.keyOp) || !predicate(r.Value, value, o.valueOp) {
							continue
						}
						stored, e := saveRecord(r, store)
						if e != nil {
							cancel()
							emit("ERROR", "Retaining payload: "+e.Error())
							return
						}
						state.matched++
						state.records = append(state.records, stored)
						if len(state.records) >= 64 {
							emit("READING", "")
						}
						if o.limit > 0 && state.matched >= o.limit {
							cancel()
							emit("COMPLETE", "Matching record limit reached")
							return
						}
					}
					position.next = max(position.next, next)
					// A successful single-partition fetch can establish an empty tail.
					if !o.follow && len(ids) == 1 && len(p.RecordBatches) == 0 && p.HighWatermark >= position.end && p.LogStartOffset <= position.next {
						position.next = max(position.next, position.end)
					}
					positions[p.Partition] = position
				}
				if len(pending) != 0 && err == nil {
					err = io.ErrUnexpectedEOF
				}
				if err != nil {
					break
				}
			}
		}
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			if state.scanned != reportedScanned || len(state.records) > 0 || state.state != "READING" {
				emit("READING", "")
				reportedScanned = state.scanned
			}
			retry = time.Second
			continue
		}
		var kafkaErr *kerr.Error
		var certificateError *tls.CertificateVerificationError
		if errors.Is(err, errReaderOffset) || errors.As(err, &certificateError) || (errors.As(err, &kafkaErr) && !kafkaErr.Retriable) {
			emit("ERROR", err.Error())
			return
		}
		connection.client.Close()
		connection.client = nil
		nextMetadata = time.Time{}
		emit("RECONNECTING", fmt.Sprintf("retry in %s · %v", retry, err))
		select {
		case <-time.After(retry):
		case <-ctx.Done():
			return
		}
		retry = min(30*time.Second, retry*2)
	}
}
