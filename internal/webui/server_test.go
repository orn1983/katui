package webui

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newServer(ctx context.Context, backend Backend, interval time.Duration, features Features) *server {
	return newWorkspaceServer(ctx, backend, interval, features, auditScope{auth: "test"})
}

type fixture struct {
	topicAdded atomic.Bool
	publish    chan Record
	stopped    chan struct{}
}

func TestDownloadUsesTheActiveTabAndReader(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := newServer(ctx, &fixture{}, time.Minute, Features{})
	const id = "01234567890123456789012345678901"
	active, leave := s.register(ctx, id)
	defer leave()
	s.retain(active, 4, []Record{{Partition: 1, Offset: "9007199254740993", ValueBytes: 5,
		Payload: &Payload{
			Open:    func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("order")), nil },
			Release: func() {},
		},
	}})
	request := func(session, reader string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet,
			"/payload?session="+session+"&reader="+reader+"&partition=1&offset=9007199254740993", nil))
		return w
	}
	if got := request(id, "4"); got.Code != http.StatusOK || got.Body.String() != "order" ||
		!strings.Contains(got.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("download = %d %s %+v", got.Code, got.Body, got.Header())
	}
	if got := request(id, "3"); got.Code != http.StatusNotFound {
		t.Fatalf("previous reader accessed payload: %d", got.Code)
	}
	if got := request("11111111111111111111111111111111", "4"); got.Code != http.StatusNotFound {
		t.Fatalf("other tab accessed payload: %d", got.Code)
	}
	s.clearPayloads(active)
	if got := request(id, "4"); got.Code != http.StatusNotFound {
		t.Fatalf("cleared reader accessed payload: %d", got.Code)
	}
}

func TestAutoFallsBackToFullValueWithoutAnotherFetch(t *testing.T) {
	for _, tc := range []struct {
		mode, input, format, want string
	}{
		{"auto", "{plain text}", "text", "{plain text}"},
		{"auto-compare", "\x00\xff", "base64", "AP8="},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			s := newServer(t.Context(), &fixture{}, time.Minute, Features{})
			active, leave := s.register(t.Context(), schemaTab)
			defer leave()
			calls := 0
			s.retain(active, 7, []Record{{Offset: "1", Value: Preview{Truncated: true}, ValueBytes: len(tc.input),
				Payload: &Payload{Open: func(context.Context) (io.ReadCloser, error) {
					calls++
					return io.NopCloser(strings.NewReader(tc.input)), nil
				}},
			}})
			w := httptest.NewRecorder()
			body := `{"session":"` + schemaTab + `","reader":7,"offset":"1","mode":"` + tc.mode + `"}`
			s.routes().ServeHTTP(w, httptest.NewRequest("POST", "/payload/inspect", strings.NewReader(body)))
			var got Inspection
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Format != tc.format || got.Text != tc.want || calls != 1 {
				t.Fatalf("auto fallback = %d %q, %d reads, err %v", w.Code, w.Body, calls, err)
			}
		})
	}
}

func TestLargePayloadRequestsStayScopedAndCancellable(t *testing.T) {
	s := newServer(t.Context(), &fixture{}, time.Minute, Features{})
	active, leave := s.register(t.Context(), schemaTab)
	defer leave()
	router := s.routes()
	const size = 2 << 20
	started := make(chan struct{})
	var calls atomic.Int32
	s.retain(active, 7, []Record{
		{Offset: "1", ValueBytes: size, Payload: &Payload{Open: func(ctx context.Context) (io.ReadCloser, error) {
			calls.Add(1)
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		}}},
		{Offset: "2", ValueBytes: size, Payload: &Payload{Open: func(context.Context) (io.ReadCloser, error) {
			return nil, ErrPayloadExpired
		}}},
		{Offset: "3", ValueBytes: size, Payload: &Payload{Open: func(context.Context) (io.ReadCloser, error) {
			return nil, errors.New("private-broker-diagnostic")
		}}},
	})
	inspect := func(mode, reader string) *http.Request {
		body := `{"session":"` + schemaTab + `","reader":` + reader + `,"partition":0,"offset":"1","mode":"` + mode + `"}`
		return httptest.NewRequest(http.MethodPost, "/payload/inspect", strings.NewReader(body))
	}
	checkResponse(t, router, inspect("tree", "7"), http.StatusRequestEntityTooLarge)
	checkResponse(t, router, inspect("json", "6"), http.StatusNotFound)
	if calls.Load() != 0 {
		t.Fatal("invalid request contacted the broker")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		router.ServeHTTP(httptest.NewRecorder(), inspect("json", "7").WithContext(ctx))
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("large JSON read did not start")
	}
	download := func(offset string) *http.Request {
		return httptest.NewRequest(http.MethodGet, "/payload?session="+schemaTab+"&reader=7&partition=0&offset="+offset, nil)
	}
	checkResponse(t, router, download("2"), http.StatusGone)
	w := checkResponse(t, router, download("3"), http.StatusServiceUnavailable)
	if strings.Contains(w.Body.String(), "private-broker") {
		t.Fatal("broker diagnostic leaked in HTTP error")
	}
	s.clearPayloads(active)
	if ctx.Err() != nil {
		t.Fatal("a Kafka fetch held the workspace lock")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("client cancellation did not stop the fetch")
	}
	checkResponse(t, router, download("1"), http.StatusNotFound)
}

func (f *fixture) Inventory(context.Context, string) (Inventory, error) {
	return Inventory{Columns: []string{"Setting", "Value"}, Rows: [][]string{{"Cluster ID", "test"}}}, nil
}

func (f *fixture) PrepareProduce(context.Context, Draft, Schema) (ProduceReview, error) {
	return ProduceReview{Summary: "reviewed", Send: func(context.Context) ProduceResult {
		return ProduceResult{Acknowledged: true, Message: "sent"}
	}}, nil
}

func (f *fixture) LoadSchema(context.Context, string, map[string][]byte) (Schema, error) {
	return nil, nil
}

func (f *fixture) Inspect(context.Context, []byte, InspectOptions) (Inspection, error) {
	return Inspection{}, nil
}

func (f *fixture) AdminFields(context.Context, string, string) (AdminFields, error) {
	return AdminFields{}, nil
}

func (f *fixture) PrepareAdmin(context.Context, AdminDraft) (AdminReview, error) {
	return AdminReview{Summary: "reviewed", Confirm: "orders", Apply: func(context.Context, string) AdminResult {
		return AdminResult{Accepted: true, Message: "applied"}
	}}, nil
}

func (f *fixture) Monitor(context.Context, MonitorRequest) Observation {
	rate := 1.5
	topics := []Topic{{Name: "orders", Partitions: []int32{0, 1}}}
	if f.topicAdded.Load() {
		topics = append(topics, Topic{Name: "events", Partitions: []int32{0}})
	}
	return Observation{
		Topics: topics, Groups: []string{"fulfillment"},
		TopicMetrics: map[string]TopicSummary{"orders": {Messages: "9007199254740993", Bytes: "1048576"}},
		GroupDetails: map[string]Detail{"fulfillment": {Name: "fulfillment", State: "Empty",
			Partitions: []Partition{{Topic: "orders", ID: 1, Commit: "9007199254740993", Lag: "12", Rate: &rate}}}},
	}
}

func (f *fixture) Read(ctx context.Context, options ReadOptions, _ <-chan bool, emit func(Update) bool) error {
	defer close(f.stopped)
	if options.Topic != "orders" || len(options.Partitions) != 1 || options.Partitions[0] != 1 {
		panic("wrong stream")
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case record := <-f.publish:
			if !emit(Update{State: "READING", Records: []Record{record}}) {
				return ctx.Err()
			}
		}
	}
}

func TestGroupSummaryDistinguishesPartialTotalsFromMissingSamples(t *testing.T) {
	rate, zero := 1.25, 0.0
	partial := summarizeGroup(Detail{Partitions: []Partition{
		{Lag: "9223372036854775807", Rate: &rate}, {Lag: "1", Rate: &zero}, {},
	}})
	if partial.Lag != "9223372036854775808" || !partial.LagPartial ||
		partial.Rate == nil || *partial.Rate != 1.25 || !partial.RatePartial {
		t.Fatalf("wrong partial totals: %+v", partial)
	}
	empty := summarizeGroup(Detail{Partitions: []Partition{{}}})
	if empty.Lag != "" || empty.Rate != nil || empty.LagPartial || empty.RatePartial {
		t.Fatalf("missing samples were counted: %+v", empty)
	}
	measured := summarizeGroup(Detail{Partitions: []Partition{{Lag: "0", Rate: &zero}}})
	if measured.Lag != "0" || measured.Rate == nil || *measured.Rate != 0 || measured.LagPartial || measured.RatePartial {
		t.Fatalf("measured zero became missing: %+v", measured)
	}
	failed := summarizeGroup(Detail{Error: "incomplete group response", Partitions: []Partition{{Lag: "4", Rate: &rate}}})
	if !failed.LagPartial || !failed.RatePartial {
		t.Fatalf("an incomplete response was presented as exact totals: %+v", failed)
	}
}

func TestEventStreamPushesMetadataAndRecords(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	f := &fixture{publish: make(chan Record, 1), stopped: make(chan struct{})}
	h := httptest.NewServer(auditRequests(auditLog, newServer(ctx, f, 5*time.Millisecond, Features{}).routes()))
	defer h.Close()
	const id = "01234567890123456789012345678901"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, h.URL+"/events?session="+id, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := h.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if got := response.Header.Get("Content-Type"); got != "text/event-stream; charset=utf-8" {
		t.Fatalf("wrong content type %q", got)
	}
	if got := response.Header.Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("wrong proxy buffering header %q", got)
	}
	scan := bufio.NewScanner(response.Body)
	event := ""
	read := func(want string, predicate func(string) bool) {
		t.Helper()
		for scan.Scan() {
			line := scan.Text()
			if value, ok := strings.CutPrefix(line, "event: "); ok {
				event = value
			}
			if value, ok := strings.CutPrefix(line, "data: "); ok && event == want && predicate(value) {
				return
			}
		}
		t.Fatalf("did not receive %s: %v", want, scan.Err())
	}
	read("monitor", func(s string) bool {
		var update monitoring
		if json.Unmarshal([]byte(s), &update) != nil || len(update.Topics) == 0 || len(update.Groups) == 0 {
			return false
		}
		if update.Group != nil || update.Topic != nil {
			t.Fatal("stream included details before selection")
		}
		if orders := update.TopicMetrics["orders"]; orders.Messages != "9007199254740993" ||
			orders.Bytes != "1048576" || !update.Consumers["orders"].Stored {
			t.Fatalf("stream is missing topic metrics or consumer relationships: %+v", update)
		}
		group := update.GroupMetrics["fulfillment"]
		if update.Groups[0] != "fulfillment" || group.Lag != "12" || group.IdleMin != "12" ||
			group.IdleMax != "12" || group.ActiveMin != "" || group.Rate == nil || *group.Rate != 1.5 {
			t.Fatalf("stream is missing cached group totals: %+v", group)
		}
		return true
	})
	command, err := http.NewRequestWithContext(ctx, http.MethodPut, h.URL+"/reader",
		strings.NewReader(`{"session":"`+id+`","id":1,"action":"start","options":{"topic":"orders","partitions":[1],"start":"recent","recent":"20","follow":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	started, err := h.Client().Do(command)
	if err != nil {
		t.Fatal(err)
	}
	started.Body.Close()
	if started.StatusCode != http.StatusNoContent {
		t.Fatalf("reader status = %d", started.StatusCode)
	}
	watch, err := http.NewRequestWithContext(ctx, http.MethodPut, h.URL+"/watch",
		strings.NewReader(`{"session":"`+id+`","group":"fulfillment"}`))
	if err != nil {
		t.Fatal(err)
	}
	watched, err := h.Client().Do(watch)
	if err != nil {
		t.Fatal(err)
	}
	watched.Body.Close()
	if watched.StatusCode != http.StatusNoContent {
		t.Fatalf("watch status = %d", watched.StatusCode)
	}
	read("monitor", func(s string) bool {
		var update monitoring
		return json.Unmarshal([]byte(s), &update) == nil && update.Group != nil &&
			update.Group.Name == "fulfillment" && update.Group.Partitions[0].Commit == "9007199254740993" &&
			update.Group.Partitions[0].Lag == "12"
	})
	f.topicAdded.Store(true)
	read("monitor", func(s string) bool { return strings.Contains(s, "events") })
	f.publish <- Record{Offset: "9007199254740993", Value: Preview{Text: "<script>\n", Encoding: "text"}}
	read("records", func(s string) bool {
		var update Update
		return json.Unmarshal([]byte(s), &update) == nil && len(update.Records) == 1 &&
			update.ID == 1 && update.Records[0].Offset == "9007199254740993" && update.Records[0].Value.Text == "<script>\n"
	})
	response.Body.Close()
	select {
	case <-f.stopped:
	case <-ctx.Done():
		t.Fatal("closing the browser stream did not cancel the tail")
	}
}

func TestHTTPRejectsInvalidStreamAndServesApp(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := newServer(ctx, &fixture{}, time.Minute, Features{}).routes()
	for _, test := range []struct {
		path, method string
		status       int
	}{
		{"/", "GET", 200},
		{"/app.js", "GET", 200},
		{"/charts.js", "GET", 200},
		{"/monitor.js", "GET", 200},
		{"/overview.js", "GET", 200},
		{"/highlights.js", "GET", 200},
		{"/keys.js", "GET", 200},
		{"/themes.css", "GET", 200},
		{"/healthz", "GET", 200},
		{"/events?topic=orders&partition=-1", "GET", 400},
		{"/events?topic=orders", "GET", 400},
		{"/events", "POST", 405},
		{"/produce/send", "POST", 404},
		{"/admin/fields/topic-info?target=orders", "GET", 200},
		{"/admin/fields/topic-info", "GET", 400},
		{"/admin/fields/settings?target=orders", "GET", 404},
		{"/admin/fields/offsets?target=orders", "GET", 404},
		{"/admin/review", "POST", 404},
		{"/admin/apply", "POST", 404},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(test.method, test.path, nil))
		if w.Code != test.status {
			t.Errorf("%s %s: got %d, want %d", test.method, test.path, w.Code, test.status)
		}
	}
}

func TestProduceReviewBelongsToTheTabAndCanOnlyBeUsedOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := newServer(ctx, &fixture{}, time.Minute, Features{Produce: true})
	const tab = "01234567890123456789012345678901"
	const other = "11111111111111111111111111111111"
	_, leave := s.register(ctx, tab)
	defer leave()
	_, leaveOther := s.register(ctx, other)
	defer leaveOther()
	router := s.routes()
	request := func(path, payload string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(payload)))
		return w
	}
	review := request("/produce/review", `{"session":"`+tab+`","draft":{"topic":"orders","value":"demo"}}`)
	var token struct{ Token string }
	if err := json.Unmarshal(review.Body.Bytes(), &token); err != nil || token.Token == "" || review.Code != http.StatusOK {
		t.Fatalf("review = %d %s (%v)", review.Code, review.Body, err)
	}
	send := func(session string) *httptest.ResponseRecorder {
		return request("/produce/send", `{"session":"`+session+`","token":"`+token.Token+`"}`)
	}
	if got := send(other); got.Code != http.StatusConflict {
		t.Fatalf("other tab used review: %d", got.Code)
	}
	if got := send(tab); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"acknowledged":true`) {
		t.Fatalf("first send = %d %s", got.Code, got.Body)
	}
	if got := send(tab); got.Code != http.StatusConflict {
		t.Fatalf("review reused: %d", got.Code)
	}
}

func TestAdminReviewRequiresExactConfirmationAndIsSingleUse(t *testing.T) {
	s := newServer(t.Context(), &fixture{}, time.Minute, Features{Admin: true})
	const tab = "01234567890123456789012345678901"
	_, leave := s.register(t.Context(), tab)
	defer leave()
	handler := s.routes()
	post := func(path, data string) *httptest.ResponseRecorder {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/admin/"+path, strings.NewReader(data)))
		return res
	}
	review := post("review", `{"session":"`+tab+`","draft":{"action":"topic-delete","target":"orders"}}`)
	var token struct{ Token string }
	if err := json.Unmarshal(review.Body.Bytes(), &token); err != nil || token.Token == "" || review.Code != http.StatusOK {
		t.Fatalf("review = %d %s (%v)", review.Code, review.Body, err)
	}
	apply := func(session, phrase string) *httptest.ResponseRecorder {
		return post("apply", `{"session":"`+session+`","token":"`+token.Token+`","confirm":"`+phrase+`"}`)
	}
	if res := apply(tab, "ORDERs"); res.Code != http.StatusBadRequest {
		t.Fatalf("accepted wrong phrase: %d", res.Code)
	}
	if res := apply("11111111111111111111111111111111", "orders"); res.Code != http.StatusConflict {
		t.Fatalf("accepted wrong tab: %d", res.Code)
	}
	if res := apply(tab, "orders"); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"accepted":true`) {
		t.Fatalf("did not accept exact phrase: %d %s", res.Code, res.Body)
	}
	if res := apply(tab, "orders"); res.Code != http.StatusConflict {
		t.Fatalf("accepted replay: %d", res.Code)
	}
}

type clusterFixture struct {
	fixture
	topic string
}

func (f *clusterFixture) Monitor(context.Context, MonitorRequest) Observation {
	return Observation{Topics: []Topic{{Name: f.topic, Partitions: []int32{0}}}}
}

type testProfileHistory struct{ name string }

func (h *testProfileHistory) Last() string         { return h.name }
func (h *testProfileHistory) Remember(name string) { h.name = name }

func TestLastProfileRequiresLiveWorkspace(t *testing.T) {
	history := &testProfileHistory{"First"}
	s := &server{features: Features{ProfileHistory: history}, profileName: "Second",
		watches: make(map[string]*watch), wake: make(chan struct{}, 1), changed: make(chan struct{})}
	const tab = "0123456789abcdef0123456789abcdef"
	request := func(remember bool, status int, want string) {
		t.Helper()
		body, _ := json.Marshal(watchRequest{Session: tab, Remember: remember})
		w := httptest.NewRecorder()
		s.watch(w, httptest.NewRequest("PUT", "/watch", strings.NewReader(string(body))))
		if w.Code != status || history.name != want {
			t.Fatalf("watch returned %d and last profile %q, want %d and %q", w.Code, history.name, status, want)
		}
	}
	request(true, 409, "First")
	viewer, leave := s.register(t.Context(), tab)
	defer leave()
	// The backend allocates GroupDetails even without a group listing.
	// That empty map is not proof of a working connection.
	s.publish(Observation{TopicsError: context.DeadlineExceeded, GroupDetails: map[string]Detail{}}, MonitorRequest{RefreshMetadata: true})
	request(true, 204, "First")
	s.publish(Observation{}, MonitorRequest{Idle: true, RefreshMetadata: true})
	request(true, 204, "First")
	// A successful idle readiness check may have left cached topic names.
	s.publish(Observation{Topics: []Topic{{Name: "cached"}}, GroupsError: context.DeadlineExceeded}, MonitorRequest{RefreshGroups: true})
	request(true, 204, "First")
	s.publish(Observation{GroupDetails: map[string]Detail{}}, MonitorRequest{TopicsVisible: true})
	request(true, 204, "First")
	s.publish(Observation{}, MonitorRequest{RefreshMetadata: true})
	s.publish(Observation{}, MonitorRequest{TopicsVisible: true})
	if payload, _, _ := s.monitoring(viewer); !payload.RememberProfile {
		t.Fatal("workspace did not offer shared profile selection")
	}
	request(false, 204, "First")
	request(true, 204, "Second")
	history.name = "First"
	s.publish(Observation{TopicsError: context.DeadlineExceeded, GroupsError: context.DeadlineExceeded},
		MonitorRequest{RefreshMetadata: true, RefreshGroups: true})
	request(true, 204, "First")
	s.publish(Observation{TopicsError: context.DeadlineExceeded, GroupDetails: map[string]Detail{}}, MonitorRequest{RefreshGroups: true})
	request(true, 204, "Second")
	history.name = "First"
	s.features.ProfileHistory = nil
	request(true, 204, "First")
}

func TestLocalPickerOnlyConnectsSelectedProfileOnce(t *testing.T) {
	var first, second atomic.Int32
	history := &testProfileHistory{"Second"}
	h := clusterRoutes(t.Context(), Features{OnDemand: true, ProfileHistory: history}, []Cluster{
		{Name: "First", Backend: &fixture{}, Connect: func() error { first.Add(1); return nil }},
		{Name: "Second", Backend: &fixture{}, Connect: func() error { second.Add(1); return nil }},
	})
	get := func(path string) string {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected response for %q: %d, %v", path, w.Code, w.Header())
		}
		return w.Body.String()
	}
	if !strings.Contains(get("/"), "Choose a cluster") || !strings.Contains(get("/picker.js"), "startPicker") {
		t.Fatal("missing picker")
	}
	var links []profileLink
	if err := json.Unmarshal([]byte(get("/connections")), &links); err != nil || len(links) != 2 || links[0].Active || links[1].Active {
		t.Fatalf("picker links: %+v, %v", links, err)
	}
	if links[0].LastUsed || !links[1].LastUsed || links[1].Name != "Second" {
		t.Fatalf("missing last profile: %+v", links)
	}
	history.name = "First"
	var updated []profileLink
	if err := json.Unmarshal([]byte(get("/connections")), &updated); err != nil || len(updated) != 2 ||
		!updated[0].LastUsed || updated[1].LastUsed || updated[1].URL != links[1].URL {
		t.Fatalf("picker did not reload preference with stable URLs: %+v, %v", updated, err)
	}
	if first.Load() != 0 || second.Load() != 0 {
		t.Fatal("picker opened a connection")
	}
	get(links[1].URL)
	get(links[1].URL)
	if err := json.Unmarshal([]byte(get(links[1].URL+"connections")), &links); err != nil || !links[1].Active || links[0].Active {
		t.Fatalf("selected links: %+v, %v", links, err)
	}
	if first.Load() != 0 || second.Load() != 1 {
		t.Fatalf("unexpected connection counts %d, %d", first.Load(), second.Load())
	}
}

func TestConfiguredProfilesKeepTheirOwnCatalogs(t *testing.T) {
	h := httptest.NewServer(clusterRoutes(t.Context(), Features{}, []Cluster{
		{Name: "Local", Backend: &clusterFixture{topic: "local-only"}},
		{Name: "Secondary", Backend: &clusterFixture{topic: "secondary-only"}},
	}))
	defer h.Close()
	for _, row := range []struct{ prefix, name, topic string }{
		{"", "Local", "local-only"}, {"/clusters/1", "Secondary", "secondary-only"},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.URL+row.prefix+"/events", nil)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		res, err := h.Client().Do(req)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		scan := bufio.NewScanner(res.Body)
		var found bool
		for scan.Scan() {
			line, ok := strings.CutPrefix(scan.Text(), "data: ")
			if !ok {
				continue
			}
			var update monitoring
			if err := json.Unmarshal([]byte(line), &update); err != nil {
				break
			}
			if update.TopicState != "ready" {
				continue
			}
			found = update.Connection == row.name && len(update.Topics) == 1 && update.Topics[0].Name == row.topic
			break
		}
		res.Body.Close()
		cancel()
		if !found {
			t.Fatalf("did not receive %s catalog (%v)", row.name, scan.Err())
		}
	}
}
