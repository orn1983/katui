package katui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/orn1983/katui/internal/webui"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
)

func TestWebTopicInfo(t *testing.T) {
	const topic = "orders"
	cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.SeedTopics(2, topic), kfake.AllowAutoTopicCreation())
	t.Cleanup(cluster.Close)
	b := &broker{options: options{brokers: cluster.ListenAddrs(), timeout: 2 * time.Second}}
	if err := b.open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.close)
	web := &webBroker{broker: b}
	if _, err := web.AdminFields(t.Context(), "topic-info", "missing"); err == nil || cluster.TopicInfo("missing") != nil {
		t.Fatalf("looking up a missing topic must fail without creating it: %v", err)
	}

	describe := func(code int16, configs ...kmsg.DescribeConfigsResponseResourceConfig) {
		cluster.ControlKey(int16(kmsg.DescribeConfigs), func(req kmsg.Request) (kmsg.Response, error, bool) {
			resp := req.ResponseKind().(*kmsg.DescribeConfigsResponse)
			resp.Resources = []kmsg.DescribeConfigsResponseResource{{
				ResourceType: kmsg.ConfigResourceTypeTopic, ResourceName: topic, ErrorCode: code, Configs: configs,
			}}
			return resp, nil, true
		})
	}
	describe(0,
		kmsg.DescribeConfigsResponseResourceConfig{Name: "segment.bytes", Value: ptr("1048576"), ReadOnly: true},
		kmsg.DescribeConfigsResponseResourceConfig{Name: "password", Value: ptr("secret"), IsSensitive: true},
		kmsg.DescribeConfigsResponseResourceConfig{Name: "retention.ms", Value: ptr("7200000"), Source: kmsg.ConfigSourceDynamicTopicConfig},
	)
	info, err := web.AdminFields(t.Context(), "topic-info", topic)
	if err != nil || info.TopicInfo == nil || info.TopicID != kadm.TopicID(cluster.TopicInfo(topic).TopicID).String() ||
		len(info.Partitions) != 2 || len(info.Settings) != 3 {
		t.Fatalf("topic info: %+v (%v)", info, err)
	}
	for i, p := range info.Partitions {
		if p.ID != int32(i) || p.Leader < 0 || !slices.Equal(p.Replicas, []int32{p.Leader}) ||
			!slices.Equal(p.InSync, p.Replicas) || len(p.Offline) != 0 || p.Error != "" {
			t.Errorf("unexpected partition: %+v", p)
		}
	}
	sensitive, retention, segment := info.Settings[0], info.Settings[1], info.Settings[2]
	if sensitive.Raw != "<sensitive>" || sensitive.Display != "<sensitive>" || sensitive.Value != "" || sensitive.Editable {
		t.Errorf("unmasked setting: %+v", sensitive)
	}
	if retention.Raw != "7200000" || retention.Display != "2h" || retention.Source != "DYNAMIC_TOPIC_CONFIG" ||
		!retention.Editable || segment.Raw != "1048576" || segment.Display != "1.0 MiB" || segment.Editable {
		t.Errorf("incorrect setting values: %+v", info.Settings)
	}
	describe(kerr.TopicAuthorizationFailed.Code)
	info, err = web.AdminFields(t.Context(), "topic-info", topic)
	if err != nil || info.TopicInfo == nil || len(info.Partitions) != 2 || info.SettingsError == "" || len(info.Settings) != 0 {
		t.Fatalf("expected metadata despite denied configuration access: %+v (%v)", info, err)
	}
}

func TestWebReviewedAdministration(t *testing.T) {
	cluster, config, _ := scramTLSTestCluster(t)
	b := &broker{options: options{brokers: cluster.ListenAddrs(), config: config, timeout: 5 * time.Second}}
	if err := b.open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.close)
	web := &webBroker{broker: b}
	ctx := t.Context()
	apply := func(draft webui.AdminDraft, confirmation, password string) webui.AdminReview {
		t.Helper()
		review, err := web.PrepareAdmin(ctx, draft)
		if err != nil {
			t.Fatalf("review %s: %v", draft.Action, err)
		}
		if review.Confirm != confirmation || review.Password != (password != "") ||
			(password != "" && strings.Contains(review.Summary, password)) {
			t.Fatalf("bad review for %s: %+v", draft.Action, review)
		}
		if outcome := review.Apply(ctx, password); !outcome.Accepted {
			t.Fatalf("apply %s: %s", draft.Action, outcome.Message)
		}
		return review
	}
	const topic = "web-admin-fixture"
	apply(webui.AdminDraft{Action: "topic-create", Target: topic, Partitions: 1, Replicas: 1,
		Settings: map[string]*string{"retention.ms": ptr("2h"), "retention.bytes": ptr("1.5GiB")}}, topic, "")
	if v := cluster.TopicInfo(topic).Configs["retention.bytes"]; v == nil || *v != "1610612736" {
		t.Fatal("creation did not apply the exact byte limit")
	}
	fields, err := web.AdminFields(ctx, "settings", topic)
	if err != nil || !slices.ContainsFunc(fields.Settings, func(row webui.ConfigRow) bool {
		return row.Name == "retention.ms" && row.Value == "2h" && row.Editable && row.Help != "" && len(row.Examples) > 0
	}) {
		t.Fatalf("current settings not reflected: %v (%v)", fields, err)
	}
	// Equivalent units must not turn an inherited setting into a topic override.
	unchanged := webui.AdminDraft{Action: "topic-configure", Target: topic,
		Settings: map[string]*string{"segment.bytes": ptr("100MiB"), "retention.ms": ptr("120m")}}
	if _, err := web.PrepareAdmin(ctx, unchanged); err == nil || !strings.Contains(err.Error(), "no topic setting changes") {
		t.Fatalf("reviewed equivalent settings: %v", err)
	}
	draft := webui.AdminDraft{Action: "topic-configure", Target: topic,
		Settings: map[string]*string{"retention.ms": ptr("1.2d"), "retention.bytes": nil, "segment.bytes": ptr("100MiB")}}
	review, err := web.PrepareAdmin(ctx, draft)
	if err != nil || review.SettingCount != 2 || strings.Contains(review.Summary, "segment.bytes") || !strings.Contains(review.Summary, "1.2d (103680000 ms)") ||
		!strings.Contains(review.Summary, "1.5 GiB (1610612736 bytes)") || !strings.Contains(review.Summary, "inherit broker default") {
		t.Fatalf("expected readable review and raw values: %s (%v)", review.Summary, err)
	}
	if v := cluster.TopicInfo(topic).Configs["retention.ms"]; v == nil || *v != "7200000" {
		t.Fatal("review changed topic retention before apply")
	}
	if result := review.Apply(ctx, ""); !result.Accepted {
		t.Fatal(result.Message)
	}
	configs := cluster.TopicInfo(topic).Configs
	if v := configs["retention.ms"]; v == nil || *v != "103680000" || configs["retention.bytes"] != nil || configs["segment.bytes"] != nil {
		t.Fatal("apply did not set the duration and reset the byte limit")
	}
	if err := b.client.ProduceSync(ctx, &kgo.Record{Topic: topic, Value: []byte("sample")}).FirstErr(); err != nil {
		t.Fatal(err)
	}
	const group = "web-group-fixture"
	var commits kadm.Offsets
	commits.AddOffset(topic, 0, 0, -1)
	seedTestGroup(t, ctx, b.admin, group, commits)
	fields, err = web.AdminFields(ctx, "offsets", group)
	if err != nil || len(fields.Offsets) != 1 || fields.Offsets[0].Offset != "0" {
		t.Fatalf("offsets: %v (%v)", fields, err)
	}
	apply(webui.AdminDraft{Action: "group-reset", Target: group, Mode: "relative", Value: "+1",
		Selected: []webui.PartitionRef{{Topic: topic}}}, group, "")
	fields, err = web.AdminFields(ctx, "offsets", group)
	if err != nil || len(fields.Offsets) != 1 || fields.Offsets[0].Offset != "1" {
		t.Fatalf("reset offsets: %v (%v)", fields, err)
	}
	apply(webui.AdminDraft{Action: "group-delete", Target: group}, group, "")

	binding := &webui.ACLDraft{Principal: "User:web-reader", Kind: "TOPIC", Resource: topic,
		Pattern: "LITERAL", Host: "*", Operation: "READ", Permission: "ALLOW"}
	apply(webui.AdminDraft{Action: "acl-create", After: binding}, "CREATE ACL", "")
	next := *binding
	next.Operation = "DESCRIBE"
	apply(webui.AdminDraft{Action: "acl-edit", Before: binding, After: &next}, "REPLACE ACL", "")
	apply(webui.AdminDraft{Action: "acl-delete", Before: &next}, "DELETE ACL", "")

	const user, mechanism = "web-credential-fixture", "SCRAM-SHA-512"
	apply(webui.AdminDraft{Action: "scram-add", Target: user, Mechanism: mechanism}, user, "test-credential-one")
	apply(webui.AdminDraft{Action: "scram-rotate", Target: user, Mechanism: mechanism, Iterations: 8192}, user, "test-credential-two")
	apply(webui.AdminDraft{Action: "scram-revoke", Target: user, Mechanism: mechanism, Iterations: 8192}, user, "")
	apply(webui.AdminDraft{Action: "topic-delete", Target: topic}, topic, "")
}
