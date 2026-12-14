package katui

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/orn1983/katui/internal/webui"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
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

	first := web.Monitor(ctx, webui.MonitorRequest{Topics: []string{"orders"}, RefreshMetadata: true, RefreshGroups: true, RefreshSizes: true})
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

	second := web.Monitor(ctx, webui.MonitorRequest{Topics: []string{"orders"}, Groups: map[string]bool{"fulfillment": true}})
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
