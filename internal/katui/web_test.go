package katui

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/orn1983/katui/internal/webui"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
)

func TestWebBrokerReusesLiveKafkaReader(t *testing.T) {
	cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "orders"))
	defer cluster.Close()
	b := &broker{options: options{brokers: cluster.ListenAddrs(), timeout: 2 * time.Second}}
	if err := b.open(); err != nil {
		t.Fatal(err)
	}
	defer b.close()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	web := &webBroker{broker: b}
	sample := web.Monitor(ctx, webui.MonitorRequest{Idle: true, RefreshMetadata: true})
	if sample.TopicsError != nil || len(sample.Topics) != 1 || sample.Topics[0].Name != "orders" || len(sample.Topics[0].Partitions) != 1 {
		t.Fatalf("topics = %+v; error = %v", sample.Topics, sample.TopicsError)
	}
	producer, err := kgo.NewClient(kgo.SeedBrokers(cluster.ListenAddrs()...))
	if err != nil {
		t.Fatal(err)
	}
	defer producer.Close()
	updates := make(chan webui.Update)
	finished := make(chan error, 1)
	go func() {
		finished <- web.Read(ctx, webui.ReadOptions{Topic: "orders", Partitions: []int32{0}, Start: "recent", Recent: 20, Follow: true}, nil, func(update webui.Update) bool {
			select {
			case updates <- update:
				return true
			case <-ctx.Done():
				return false
			}
		})
	}()
	next := func() webui.Update {
		t.Helper()
		select {
		case update := <-updates:
			if update.State == "ERROR" {
				t.Fatal("Kafka read failed")
			}
			return update
		case err := <-finished:
			t.Fatalf("reader ended before a record arrived: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return webui.Update{}
	}
	for next().State != "READING" {
	}
	if err := producer.ProduceSync(ctx, &kgo.Record{Topic: "orders", Key: []byte("key"), Value: []byte(`{"id":9007199254740993}`)}).FirstErr(); err != nil {
		t.Fatal(err)
	}
	for {
		u := next()
		if len(u.Records) == 0 {
			continue
		}
		r := u.Records[0]
		if r.Offset != "0" || r.Key.Text != "key" || r.Value.Encoding != "json" ||
			r.Value.Text != "{\n  \"id\": 9007199254740993\n}" {
			t.Fatalf("unexpected record: %+v", r)
		}
		break
	}
	cancel()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Kafka reader did not terminate")
	}
}

func TestWebMonitorReportsGroupLagAndTopicOffsets(t *testing.T) {
	cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "orders"))
	defer cluster.Close()
	b := &broker{options: options{brokers: cluster.ListenAddrs(), timeout: 5 * time.Second}}
	if err := b.open(); err != nil {
		t.Fatal(err)
	}
	defer b.close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	record := &kgo.Record{Topic: "orders", Value: []byte("order")}
	if err := b.client.ProduceSync(ctx, record).FirstErr(); err != nil {
		t.Fatal(err)
	}
	var commits kadm.Offsets
	commits.AddOffset("orders", 0, 0, -1)
	seedTestGroup(t, ctx, b.admin, "fulfillment", commits)
	seedTestGroup(t, ctx, b.admin, "analytics", commits)
	web := &webBroker{broker: b}

	first := web.Monitor(ctx, webui.MonitorRequest{TopicsVisible: true, Topics: []string{"orders"}, RefreshMetadata: true, RefreshGroups: true, RefreshSizes: true})
	if first.GroupsError != nil || len(first.Groups) != 2 || len(first.GroupDetails) != 2 {
		t.Fatalf("startup should sample both groups: groups = %v, error = %v, details = %+v", first.Groups, first.GroupsError, first.GroupDetails)
	}
	for _, name := range []string{"fulfillment", "analytics"} {
		rows := first.GroupDetails[name].Partitions
		if len(rows) != 1 || rows[0].Commit != "0" || rows[0].End != "1" || rows[0].Lag != "1" {
			t.Fatalf("unexpected %s snapshot: %+v", name, rows)
		}
	}
	if rows := first.TopicDetails["orders"].Partitions; len(rows) != 1 || rows[0].Low != "0" || rows[0].End != "1" {
		t.Fatalf("unexpected topic partitions: %+v", rows)
	}

	second := web.Monitor(ctx, webui.MonitorRequest{TopicsVisible: true, Topics: []string{"orders"}, Groups: map[string]bool{"fulfillment": true}})
	if rows := second.TopicDetails["orders"].Partitions; len(rows) != 1 || rows[0].Rate == nil || rows[0].Bytes != first.TopicDetails["orders"].Partitions[0].Bytes {
		t.Fatalf("lost topic sample or cached sizes between refreshes: %+v", rows)
	}
	if rows := second.GroupDetails["fulfillment"].Partitions; len(rows) != 1 || rows[0].Rate == nil || *rows[0].Rate != 0 {
		t.Fatalf("the selected group should have a new rate sample: %+v", rows)
	}
	analytics := second.GroupDetails["analytics"]
	if !analytics.At.Equal(first.GroupDetails["analytics"].At) || len(analytics.Partitions[0].History) != 1 {
		t.Fatalf("an unselected group should keep its cached sample until the next background poll: %+v", analytics)
	}

	commits.AddOffset("orders", 0, 1, -1)
	seedTestGroup(t, ctx, b.admin, "analytics", commits)

	warmed := web.Monitor(ctx, webui.MonitorRequest{RefreshGroups: true}).GroupDetails["analytics"].Partitions
	if len(warmed) != 1 || warmed[0].Lag != "0" || warmed[0].Rate == nil || *warmed[0].Rate <= 0 ||
		len(warmed[0].History) != 2 {
		t.Fatalf("the background sample should update the lag and warm the rate without a selection: %+v", warmed)
	}
	idle := web.Monitor(ctx, webui.MonitorRequest{Idle: true})
	if len(idle.Topics) != 1 || len(idle.GroupDetails) != 0 || len(web.measurements) != 0 || len(web.diskSizes) != 0 {
		t.Fatalf("idle sampler should retain only the topic catalog: %+v", idle)
	}
	resumed := web.Monitor(ctx, webui.MonitorRequest{RefreshGroups: true}).GroupDetails["analytics"].Partitions
	if len(resumed) != 1 || resumed[0].Rate != nil || len(resumed[0].History) != 1 {
		t.Fatalf("rates should restart after the last browser leaves: %+v", resumed)
	}
}

func TestWebMonitorSamplesGroupsDuringPartialListing(t *testing.T) {
	cluster := kfake.MustCluster(kfake.NumBrokers(2), kfake.SeedTopics(1, "orders"))
	defer cluster.Close()
	b := &broker{options: options{brokers: cluster.ListenAddrs(), timeout: 5 * time.Second}}
	if err := b.open(); err != nil {
		t.Fatal(err)
	}
	defer b.close()
	var commits kadm.Offsets
	commits.AddOffset("orders", 0, 0, -1)
	seedTestGroup(t, t.Context(), b.admin, "healthy", commits)
	seedTestGroup(t, t.Context(), b.admin, "watched", commits)
	web := &webBroker{broker: b, last: webui.Observation{Groups: []string{"removed", "watched"}}}
	// One broker lists a new group. The other fails just this listing.
	cluster.ControlKey(int16(kmsg.ListGroups), func(req kmsg.Request) (kmsg.Response, error, bool) {
		resp := req.ResponseKind().(*kmsg.ListGroupsResponse)
		resp.Groups = []kmsg.ListGroupsResponseGroup{{Group: "healthy", ProtocolType: "consumer"}}
		return resp, nil, true
	})
	cluster.ControlKey(int16(kmsg.ListGroups), func(req kmsg.Request) (kmsg.Response, error, bool) {
		resp := req.ResponseKind().(*kmsg.ListGroupsResponse)
		resp.ErrorCode = kerr.UnknownServerError.Code
		return resp, nil, true
	})
	req := webui.MonitorRequest{RefreshGroups: true, Groups: map[string]bool{"watched": true}}
	partial := web.Monitor(t.Context(), req)
	if partial.GroupsError == nil || !slices.Equal(partial.Groups, []string{"healthy", "removed", "watched"}) {
		t.Fatalf("partial listing: %v, %v", partial.Groups, partial.GroupsError)
	}
	for _, name := range []string{"healthy", "watched"} {
		rows := partial.GroupDetails[name].Partitions
		if len(rows) != 1 || rows[0].Commit != "0" {
			t.Fatalf("missing sample for %s: %+v", name, partial.GroupDetails[name])
		}
	}
	full := web.Monitor(t.Context(), req)
	if full.GroupsError != nil || !slices.Equal(full.Groups, []string{"healthy", "watched"}) || len(full.GroupDetails) != 2 {
		t.Fatalf("recovered listing: %v, %v", full.Groups, full.GroupsError)
	}
}

func TestWebTopicOverviewBatchesWithoutOpeningCharts(t *testing.T) {
	cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.SeedTopics(2, "orders", "shipments"))
	defer cluster.Close()
	b := &broker{options: options{brokers: cluster.ListenAddrs(), timeout: 5 * time.Second}}
	if err := b.open(); err != nil {
		t.Fatal(err)
	}
	defer b.close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	web := &webBroker{broker: b}
	var offsets, sizes atomic.Int32
	cluster.ControlKey(int16(kmsg.ListOffsets), func(kmsg.Request) (kmsg.Response, error, bool) {
		cluster.KeepControl()
		offsets.Add(1)
		return nil, nil, false
	})
	cluster.ControlKey(int16(kmsg.DescribeLogDirs), func(req kmsg.Request) (kmsg.Response, error, bool) {
		cluster.KeepControl()
		sizes.Add(1)
		resp := req.ResponseKind().(*kmsg.DescribeLogDirsResponse)
		resp.ErrorCode = kerr.ClusterAuthorizationFailed.Code
		return resp, nil, true
	})
	first := web.Monitor(ctx, webui.MonitorRequest{RefreshMetadata: true, TopicsVisible: true, RefreshSizes: true})
	if len(first.TopicMetrics) != 2 || len(first.TopicDetails) != 0 || len(web.measurements) != 0 {
		t.Fatalf("overview without selection: %+v", first)
	}
	if first.TopicPreview == nil || first.TopicPreview("missing") != nil {
		t.Fatal("preview must be available only for topics in this poll")
	}
	preview := first.TopicPreview("shipments")
	if preview == nil || len(preview.Partitions) != 2 || preview.Partitions[0].End != "0" ||
		preview.Partitions[0].Rate != nil || preview.Partitions[0].Leader == nil || len(preview.Partitions[1].InSync) != 1 ||
		!preview.At.Equal(first.TopicMetrics["shipments"].At) || len(web.measurements) != 0 {
		t.Fatalf("opening the topic between polls should use its partition snapshot: %+v", preview)
	}
	for name, m := range first.TopicMetrics {
		if m.Incomplete || m.At.IsZero() || m.Messages != "0" || m.Bytes != "" || m.Rate != nil || m.LastAdvance != nil {
			t.Fatalf("initial sample of %s: %+v", name, m)
		}
	}
	if err := b.client.ProduceSync(ctx, &kgo.Record{Topic: "shipments", Value: []byte("order")}).FirstErr(); err != nil {
		t.Fatal(err)
	}
	selected := webui.MonitorRequest{TopicsVisible: true, Topics: []string{"orders"}}
	second := web.Monitor(ctx, selected)
	m := second.TopicMetrics["shipments"]
	if m.Messages != "1" || m.Rate == nil || *m.Rate <= 0 || m.LastAdvance == nil || !m.LastAdvance.Equal(m.At) {
		t.Fatalf("unselected topic failed to advance: %+v", m)
	}
	if rows := second.TopicDetails["orders"].Partitions; len(web.measurements) != 2 || len(second.TopicDetails) != 1 || len(rows) != 2 ||
		rows[0].Rate == nil || *rows[0].Rate != 0 || len(rows[0].History) != 2 {
		t.Fatalf("the newly selected topic should have a measured zero from the overview: %+v", second.TopicDetails)
	}
	updated := second.TopicPreview("shipments")
	if updated == nil || len(updated.Partitions) != 2 || updated.Partitions[0].Rate == nil || updated.Partitions[1].Rate == nil ||
		*updated.Partitions[0].Rate+*updated.Partitions[1].Rate != *m.Rate || len(updated.Partitions[0].History) != 2 ||
		len(web.measurements) != 2 || first.TopicPreview("shipments").Partitions[0].Rate != nil {
		t.Fatalf("preview did not reuse the latest rate samples independently of watched topics: %+v", updated)
	}
	if offsets.Load() != 4 || sizes.Load() != 1 {
		t.Fatalf("want one low/high offset pair per poll, one disk batch in total; got offsets=%d disk=%d", offsets.Load(), sizes.Load())
	}
	hidden := web.Monitor(ctx, webui.MonitorRequest{RefreshMetadata: true})
	if !hidden.TopicMetrics["shipments"].At.Equal(m.At) || len(web.topicEnds) != 0 || offsets.Load() != 4 || sizes.Load() != 1 {
		t.Fatalf("hidden topics should retain the snapshot without sampling: %+v", hidden)
	}
	if saved := hidden.TopicPreview("shipments"); saved == nil || !saved.At.Equal(m.At) || saved.Partitions[0].Rate != nil ||
		saved.Partitions[0].End != updated.Partitions[0].End || saved.Partitions[1].End != updated.Partitions[1].End {
		t.Fatalf("reopening Topics should have the last offsets without stale rates: %+v", saved)
	}
	resumed := web.Monitor(ctx, selected)
	if sizes.Load() != 1 {
		t.Fatalf("switching views triggered another replica size request: %d", sizes.Load())
	}
	if resumed.TopicMetrics["shipments"].Rate != nil || resumed.TopicDetails["orders"].Partitions[0].Rate != nil {
		t.Fatal("rates bridged the hidden interval")
	}
	if first.TopicMetrics["shipments"].Messages != "0" {
		t.Fatal("published overview was mutated")
	}
	// Simulate the next metadata response discovering a different topic ID
	// under the same name, and an expanded partition layout on the other one.
	replaced := web.catalog["shipments"]
	replaced.ID[0] ^= 1
	web.catalog["shipments"] = replaced
	delete(web.catalog["orders"].Partitions, 1)
	invalidated := web.Monitor(ctx, webui.MonitorRequest{RefreshMetadata: true})
	if invalidated.TopicPreview("shipments") != nil || invalidated.TopicPreview("orders") != nil {
		t.Fatal("a topic preview survived replacement or a partition layout change")
	}
	fresh := web.Monitor(ctx, webui.MonitorRequest{TopicsVisible: true, RefreshMetadata: true})
	if len(fresh.TopicMetrics) != 2 || fresh.TopicMetrics["shipments"].LastAdvance != nil ||
		fresh.TopicMetrics["shipments"].Rate != nil || fresh.TopicMetrics["orders"].Rate != nil {
		t.Fatalf("metadata change should reset the baseline: %+v", fresh.TopicMetrics)
	}
	idle := web.Monitor(ctx, webui.MonitorRequest{Idle: true})
	if len(idle.TopicMetrics) != 0 || len(web.topicEnds) != 0 || idle.TopicPreview != nil {
		t.Fatal("overview survived the end of the session")
	}
}

func TestWebTopicHistoryRemainsReadableDuringRollover(t *testing.T) {
	var history topicEndHistory
	for i := range chartSamples + 1 {
		history = history.add(time.Unix(int64(i), 0), []int64{int64(i)})
	}
	published := history
	history = history.add(time.Unix(chartSamples+1, 0), []int64{chartSamples + 1})
	if len(history) != len(published) || len(published[0].ends) != 1 || published[0].ends[0] != 0 || history[0].ends[0] != 1 {
		t.Fatal("rollover changed the published history")
	}
}

func TestWebTopicRatesMatchTerminalWhenOpeningAfterManyPolls(t *testing.T) {
	const topic = "orders"
	md := kadm.TopicDetail{Topic: topic}
	terminal := ui{metadata: kadm.TopicDetails{topic: md}, topics: map[string]topicSample{}, metrics: map[observationKey]*measurement{}}
	var history topicEndHistory
	var summary webui.TopicSummary
	var ends []int64
	at := time.Unix(100, 0)
	var sample topicSample
	for i := 0; i < 2*chartSamples; i++ {
		at = at.Add(time.Duration(4+i%3) * time.Second)
		sample = topicSample{Name: topic, ID: md.ID.String(), At: at, Partitions: []partition{
			{partKey: partKey{topic, 0}, Low: ptr(int64(0)), End: ptr(int64(i * i))},
			{partKey: partKey{topic, 1}, Low: ptr(int64(0)), End: ptr(int64(i / 3 * 30))},
		}}
		terminal.acceptTopics(map[string]topicSample{topic: sample})
		summary, ends = summarizeWebTopic(sample, summary, ends)
		history = history.add(at, ends)
		want, ok := terminal.metric("", partKey{topic, -1}).end.instant()
		if ok != (summary.Rate != nil) || ok && *summary.Rate != want {
			t.Fatalf("overview diverged on poll %d: %+v, terminal %v", i, summary, want)
		}
	}
	if len(history) != chartSamples+1 {
		t.Fatalf("kept %d polls, want one baseline and %d rate samples", len(history), chartSamples)
	}
	for i, p := range sample.Partitions {
		var m measurement
		history.warm(&m, i)
		m.observeTopic(sample.At, p.End)
		got := monitoredPartition(p, &m, false)
		want := terminal.metric("", p.partKey)
		instant, _ := want.end.instant()
		avg, _, _ := want.end.average()
		if got.Rate == nil || *got.Rate != instant || got.AverageRate == nil || *got.AverageRate != avg || !slices.Equal(m.history, want.history) {
			t.Fatalf("partition %d after opening: rates or history differ from the terminal", i)
		}
	}
	history = history.add(at.Add(5*time.Second), nil).add(at.Add(10*time.Second), ends)
	var afterGap measurement
	history.warm(&afterGap, 0)
	afterGap.observeTopic(at.Add(10*time.Second), &ends[0])
	if _, ok := afterGap.end.instant(); ok {
		t.Fatal("opening a chart computed a rate across an incomplete poll")
	}
}

func TestWebTopicSummaryTracksEndsIndependentlyOfRetentionAndDisk(t *testing.T) {
	sample := topicSample{At: time.Unix(100, 0), Partitions: []partition{
		{Low: ptr(int64(10)), End: ptr(int64(20)), Bytes: ptr(int64(9007199254740993))},
		{Low: ptr(int64(0)), End: ptr(int64(7)), Bytes: ptr(int64(2))},
	}}
	first, ends := summarizeWebTopic(sample, webui.TopicSummary{}, nil)
	if first.Messages != "17" || first.Bytes != "9007199254740995" || first.Rate != nil {
		t.Fatalf("exact totals: %+v", first)
	}
	sample.At = sample.At.Add(5 * time.Second)
	sample.Partitions[0].Low = ptr(int64(19))
	sample.Partitions[0].Bytes = nil
	sample.Partitions[1].End = ptr(int64(17))
	second, ends := summarizeWebTopic(sample, first, ends)
	if second.Incomplete || second.Messages != "18" || second.Bytes != "" || second.Rate == nil || *second.Rate != 2 {
		t.Fatalf("retention changed or disk inaccessible: %+v", second)
	}
	sample.At = sample.At.Add(5 * time.Second)
	quiet, ends := summarizeWebTopic(sample, second, ends)
	if quiet.Rate == nil || *quiet.Rate != 0 || quiet.LastAdvance == nil || !quiet.LastAdvance.Equal(second.At) {
		t.Fatalf("idle topic lost last observed activity: %+v", quiet)
	}
	sample.At = sample.At.Add(5 * time.Second)
	sample.Partitions[1].End = nil
	missing, gap := summarizeWebTopic(sample, quiet, ends)
	if !missing.Incomplete || missing.Messages != "18" || !missing.At.Equal(quiet.At) || missing.Rate != nil {
		t.Fatalf("failed offsets should mark the previous count stale: %+v", missing)
	}
	sample.At = sample.At.Add(5 * time.Second)
	sample.Partitions[1].End = ptr(int64(18))
	resumed, ends := summarizeWebTopic(sample, missing, gap)
	if resumed.Incomplete || resumed.Messages != "19" || resumed.Rate != nil {
		t.Fatalf("recovered from a gap: %+v", resumed)
	}
	sample.At = sample.At.Add(5 * time.Second)
	sample.Partitions[0].End, sample.Partitions[1].End = ptr(int64(50)), ptr(int64(5))
	reset, _ := summarizeWebTopic(sample, resumed, ends)
	if reset.Rate != nil || reset.LastAdvance != nil {
		t.Fatal("an advancing partition masked another partition's rollback")
	}
}

func TestWebUsesSavedKatuiConnections(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if _, err := webTargets(options{}, "", ""); err == nil {
		t.Fatal("expected a missing profile hint")
	}
	profiles := map[string]connectionProfile{
		"Beta": {Brokers: []string{"beta:9092"}, Security: &securityConfig{TLS: true}},
	}
	save := func() {
		t.Helper()
		if err := saveConnectionProfiles(profiles); err != nil {
			t.Fatal(err)
		}
	}
	save()
	one, err := webTargets(options{}, "", "")
	if err != nil || len(one) != 1 || one[0].profileName != "Beta" || one[0].security == nil || !one[0].security.TLS || !one[0].noCache {
		t.Fatalf("single saved profile: %+v, %v", one, err)
	}
	profiles["Alpha"] = connectionProfile{Brokers: []string{"alpha:9092"}, ClientConfig: "client.json"}
	profiles["Prompt"] = connectionProfile{Brokers: []string{"private:9092"}, PromptPassword: true}
	save()
	targets, err := webTargets(options{inspector: inspectorPath()}, "", "")
	if err != nil || len(targets) != 2 || targets[0].profileName != "Alpha" || targets[0].config != "client.json" ||
		targets[1].profileName != "Beta" || targets[1].config != "" || targets[1].security == nil {
		t.Fatalf("local profiles: %+v, %v", targets, err)
	}
	for _, target := range targets {
		if target.inspector != inspectorPath() {
			t.Fatalf("profile %s did not inherit inspector preferences", target.profileName)
		}
	}
	if _, err := webTargets(options{config: "client.json"}, "", ""); err == nil {
		t.Fatal("ambiguous client settings accepted")
	}
	if _, err := webTargets(options{profileName: "Prompt"}, "", ""); !errors.Is(err, errProfilePassword) {
		t.Fatalf("prompt-only profile: %v", err)
	}
	targets, err = webTargets(options{profileName: "Prompt", config: "other.json"}, "", "")
	if err != nil || len(targets) != 1 || targets[0].config != "other.json" || targets[0].cluster != "private:9092" {
		t.Fatalf("explicit selection: %+v, %v", targets, err)
	}
	targets, err = webTargets(options{}, "temporary:9092", "")
	if err != nil || len(targets) != 1 || targets[0].cluster != "temporary:9092" {
		t.Fatalf("explicit brokers: %+v, %v", targets, err)
	}
}

func TestVersionBypassesStartup(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("KATUI_DEVICE_KEY", "") // Invalid for normal hosted startup.
	for name, run := range map[string]func(context.Context, []string) int{"katui": Run, "katui-web": RunWeb} {
		if code := run(t.Context(), []string{"--version"}); code != 0 {
			t.Errorf("%s --version exited with %d", name, code)
		}
	}
}

func TestWebRequiresExplicitTargetForNonLocalListeners(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := saveConnectionProfiles(map[string]connectionProfile{"one": {Brokers: []string{"127.0.0.1:1"}}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, args := range [][]string{
		{"--listen", ":0"}, {"--listen", "[::]:0"}, {"--allowed-host", "example.org"},
		{"-b", "one", "--listen", ":0", "--inspector-config", "file.json"},
		{"--cluster", "one", "--allowed-host", "example.org", "--inspector-config", "file.json"},
		{"--cluster", ""}, {"-b", ""}, {"-b", "one", "--cluster", "one"},
	} {
		if code := RunWeb(ctx, args); code != 2 {
			t.Fatalf("expected usage error for %v, got %d", args, code)
		}
	}
}

func TestHostedStartupIsExclusiveAndFailsClosed(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	const key = "KATUI_ENABLE_PLAINTEXT_WRITES"
	t.Setenv(key, "")
	t.Setenv("KATUI_OIDC_CLIENT_SECRET", "fixture-secret")
	t.Setenv("KATUI_DEVICE_KEY", strings.Repeat("x", 32))
	var discoveries atomic.Int32
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/openid-configuration" {
			discoveries.Add(1)
		}
		// Stop startup at discovery, before the listener opens.
		http.Error(w, "provider unavailable", http.StatusServiceUnavailable)
	}))
	defer idp.Close()
	args := []string{"--public-url", "http://localhost:8888", "--oidc-client-id", "katui", "--oidc-issuer", idp.URL,
		"--allow-broker", "one:9093", "--allow-broker", "two:9093", "--oidc-role", "Katui.User"}
	for _, local := range [][]string{
		{"-b", "broker:9092"}, {"--client-config", "settings.json"}, {"--size-client-config", "size.json"},
		{"--cluster", "local"}, {"--profiles-file", "profiles.json"}, {"--payload-storage-mib", "1"},
		{"--inspector-config", "file.json"},
		{"--allowed-host", "other.example.com"}, {"--allow-broker", "*"}, {"--oidc-role", ""},
		{"--oidc-admin-role="}, {"--oidc-admin-role", "  "},
	} {
		if code := RunWeb(t.Context(), slices.Concat(args, local)); code != 2 {
			t.Fatalf("accepted %v: %d", local, code)
		}
	}
	if RunWeb(t.Context(), nil) != 2 || RunWeb(t.Context(), args[:6]) != 2 || discoveries.Load() != 0 {
		t.Fatal("incomplete or mixed settings were accepted")
	}
	if RunWeb(t.Context(), args) != 1 || discoveries.Load() != 1 {
		t.Fatal("valid repeated broker flags must reach discovery and fail closed when the issuer is offline")
	}
	t.Run("plaintext writes", func(t *testing.T) {
		const plain = "--allow-plaintext-broker=one:9092"
		t.Setenv(key, "true")
		for _, extra := range [][]string{{plain}, {"--enable-admin"}} {
			if RunWeb(t.Context(), slices.Concat(args, extra)) != 2 {
				t.Fatalf("incomplete plaintext write settings accepted: %v", extra)
			}
		}
		full := slices.Concat(args, []string{plain, "--enable-produce", "--enable-admin", "--oidc-admin-role=Katui.Admin"})
		if RunWeb(t.Context(), full) != 1 || discoveries.Load() != 2 {
			t.Fatal("valid settings did not reach OIDC discovery")
		}
		t.Setenv(key, "tru")
		if RunWeb(t.Context(), full) != 2 {
			t.Fatal("accepted invalid setting")
		}
	})
	t.Setenv("KATUI_OIDC_CLIENT_SECRET", "")
	if RunWeb(t.Context(), args) != 2 {
		t.Fatal("empty OIDC secret accepted")
	}
}

func TestKafkaOnlyStartup(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("KATUI_ENABLE_PLAINTEXT_WRITES", "false")
	env := []string{"KATUI_OIDC_CLIENT_SECRET", "KATUI_DEVICE_KEY"}
	for _, key := range env {
		t.Setenv(key, "") // Restore the caller's environment when this test ends.
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	// Exercise startup on an ephemeral listener, then shut down immediately.
	// The connection picker must not require a reachable Kafka broker.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	const mode = "--kafka-only"
	const origin = "--public-url=https://katui.example.org"
	const broker = "--allow-broker=broker.example.org:9093"
	const plaintext = "--allow-plaintext-broker=broker.example.org:9092"
	check := func(t *testing.T, want int, args ...string) {
		t.Helper()
		if code := RunWeb(ctx, append([]string{"--listen=127.0.0.1:0"}, args...)); code != want {
			t.Errorf("RunWeb(%v) = %d, want %d", args, code, want)
		}
	}
	check(t, 0, mode, origin, broker, "--allow-broker=other.example.org:9092")
	check(t, 0, mode, origin, plaintext)
	check(t, 0, mode, origin, broker, plaintext, "--allow-plaintext-broker=other.example.org:9092")
	check(t, 2, plaintext, "--bootstrap-server=local:9092")
	check(t, 2, origin, broker)
	check(t, 2, mode, broker)
	check(t, 2, mode, origin)
	for _, flag := range []string{
		"--allow-broker=*.example.org:9093", "--allow-broker=broker.example.org",
		"--allow-plaintext-broker=*.example.org:9092", "--allow-plaintext-broker=BROKER.example.org:9093",
		"--oidc-issuer=https://id.example.org", "--oidc-client-id=katui", "--oidc-role=Katui.User", "--oidc-admin-role=Katui.Admin",
		"--bootstrap-server=local:9092", "-b=local:9092", "--cluster=local", "--profiles-file=profiles.json",
		"--client-config=settings.json", "--size-client-config=size.json", "--inspector-config=inspectors.json",
		"--allowed-host=other.example.org", "--payload-storage-mib=1",
	} {
		check(t, 2, mode, origin, broker, flag)
	}
	for _, key := range env {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, "")
			check(t, 2, mode, origin, broker)
			t.Setenv(key, strings.Repeat("x", 32))
			check(t, 2, mode, origin, broker)
		})
	}
	t.Run("no anonymous writes without sign-in", func(t *testing.T) {
		t.Setenv("KATUI_ENABLE_PLAINTEXT_WRITES", "true")
		check(t, 2, mode, origin, plaintext, "--enable-admin", "--enable-produce")
	})
	// Origin validation happens in the HTTP server after flag parsing.
	for _, invalid := range []string{"http://katui.example.org", "https://katui.example.org/path", "https://user@katui.example.org"} {
		check(t, 1, mode, broker, "--public-url="+invalid)
	}
	check(t, 1, mode, broker, "--listen=:0", "--public-url=http://localhost:8080")
}

func TestWebBrokerCachePolicy(t *testing.T) {
	profiles := map[string]connectionProfile{
		"secured": {Brokers: []string{"broker:9092"}, Security: &securityConfig{TLS: true}},
	}
	for _, tc := range []struct {
		opts         options
		wantDisabled bool
	}{
		{options{}, false},
		{options{config: "client.json"}, true},
		{options{sizeConfig: "disk.json"}, true},
		{options{profileName: "secured"}, true},
	} {
		o := tc.opts
		if err := configureWebBroker(&o, "broker:9092", profiles); err != nil {
			t.Fatal(err)
		}
		if o.noCache != tc.wantDisabled {
			t.Errorf("profile=%q config=%q disk=%q noCache=%t", o.profileName, o.config, o.sizeConfig, o.noCache)
		}
	}
}

func TestCSVPreviewHintsAreSpecificToTheClient(t *testing.T) {
	value := bytes.Repeat([]byte("a"), 121)
	b := &webBroker{broker: &broker{}}
	for _, mode := range []string{"csv", "pivot"} {
		view, err := b.Inspect(t.Context(), value, webui.InspectOptions{Mode: mode})
		if err != nil || view.Notice != "CSV preview cells limited to 120 characters." {
			t.Fatalf("web %s notice %q, error %v", mode, view.Notice, err)
		}
	}
	u := newUI(t.Context(), b.broker)
	record := retainedRecord(t, nil, value)
	preview := u.preparePayload(t.Context(), []*storedRecord{record}, nil, "csv-table", false, false, b.inspectionLimits(false, false))
	if !strings.Contains(preview.warning, "Press z") {
		t.Fatalf("missing TUI fullscreen hint in %q", preview.warning)
	}
}

func TestWebPreviewAcrossStoredUTF8Boundary(t *testing.T) {
	store := newPayloadStore("", 0)
	defer store.close()
	cross := func(limit int) []byte {
		return append(bytes.Repeat([]byte("a"), limit-1), []byte("🌍end")...)
	}
	value := cross(64 << 10)
	r, err := saveRecord(&kgo.Record{
		Key: cross(4096), Value: value,
		Headers: []kgo.RecordHeader{{Key: "locale", Value: cross(1024)}},
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	if !r.truncated() || r.valueSize != len(value) || r.fullAvailable() {
		t.Fatal("store did not retain the expected preview-only record")
	}
	for _, part := range [][]byte{r.key, r.value, r.headers[0].Value} {
		if got := webPreview(part, 256, false); got.Encoding != "text" || !got.Truncated || len(got.Text) != 256 {
			t.Errorf("split UTF-8 rune gave encoding=%s length=%d", got.Encoding, len(got.Text))
		}
	}
	value[0] = 0xff
	if prefix := clip(value, 64<<10); !bytes.Equal(prefix, value[:64<<10]) || webPreview(prefix, 256, false).Encoding != "base64" {
		t.Fatal("binary prefix was altered or treated as text")
	}
}

func TestWebPreviewsAreBoundedAndLosslessForSmallJSON(t *testing.T) {
	if got := webPreview([]byte("abcá"), 4, false); got.Text != "abc" || !got.Truncated || got.Encoding != "text" {
		t.Errorf("UTF-8 preview: %+v", got)
	}
	if got := webPreview([]byte{0xff, 0x00, 0x42}, 2, false); got.Text != "/wA=" || !got.Truncated || got.Encoding != "base64" {
		t.Errorf("binary preview: %+v", got)
	}
}

func TestWebMonitorKeepsHistoryAcrossDroppedSamples(t *testing.T) {
	start := time.Now()
	part := partKey{"orders", 1}
	for _, group := range []string{"", "fulfillment"} {
		key := observationKey{group, part}
		m := &measurement{}
		observe := func(at time.Time, end int64) {
			if group == "" {
				m.observeTopic(at, &end)
			} else {
				m.observe(at, partition{partKey: part, Commit: &end, End: &end})
			}
		}
		observe(start, 10)
		observe(start.Add(time.Second), 13)
		b := webBroker{measurements: map[observationKey]*measurement{key: m}}
		out := webui.Observation{
			TopicDetails: map[string]webui.Detail{}, GroupDetails: map[string]webui.Detail{},
			TopicsError: errors.New("metadata unavailable"), GroupsError: errors.New("groups unavailable"),
		}
		next := make(map[observationKey]*measurement)
		failed := start.Add(2 * time.Second)
		b.preserveWebGaps(&out, next, []string{"orders"}, map[string]bool{"fulfillment": true}, nil, failed)
		detail := out.TopicDetails["orders"]
		if group != "" {
			detail = out.GroupDetails[group]
		}
		if next[key] != m || len(detail.Partitions) != 1 || detail.Partitions[0].End != "" || detail.Error == "" {
			t.Fatalf("watch %q lost its chart or presented stale offsets: %+v", group, detail)
		}
		history := detail.Partitions[0].History
		if len(history) != 3 || history[1].Value == nil || *history[1].Value != 3 ||
			history[2].Value != nil || !history[2].At.Equal(failed) {
			t.Fatalf("watch %q history after outage: %+v", group, history)
		}
		observe(start.Add(3*time.Second), 80)
		if len(m.history) != 4 || m.history[3].known {
			t.Fatalf("watch %q calculated a rate across the gap: %+v", group, m.history)
		}
	}
}
