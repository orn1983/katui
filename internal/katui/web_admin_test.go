package katui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/orn1983/katui/internal/webui"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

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
		Settings: map[string]*string{"retention.ms": ptr("2h")}}, topic, "")
	fields, err := web.AdminFields(ctx, "settings", topic)
	if err != nil || !slices.ContainsFunc(fields.Settings, func(row webui.ConfigRow) bool {
		return row.Name == "retention.ms" && row.Value == "2h" && row.Editable
	}) {
		t.Fatalf("current settings not reflected: %v (%v)", fields, err)
	}
	apply(webui.AdminDraft{Action: "topic-configure", Target: topic,
		Settings: map[string]*string{"retention.ms": nil}}, topic, "")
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
