package katui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
)

func TestSCRAMApplyRejectsStaleReview(t *testing.T) {
	cluster, config := aclTestCluster(t)
	b := &broker{options: options{brokers: cluster.ListenAddrs(), config: config, timeout: 3 * time.Second}}
	if err := b.open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.close)
	ctx := t.Context()
	target := scramCredential{"review-fixture", kadm.ScramSha512, scramDefaultIterations}
	prepare := func(operation scramOperation) scramPlan {
		t.Helper()
		plan, err := b.prepareSCRAM(ctx, operation, target)
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	externalChange := func(iterations int32) {
		t.Helper()
		result, err := b.admin.AlterUserSCRAMs(ctx, nil, []kadm.UpsertSCRAM{{
			User: target.user, Mechanism: target.mechanism, Iterations: iterations, Password: "external-fixture",
		}})
		if err != nil || result.Error() != nil {
			t.Fatalf("could not change fixture: %v, %v", err, result.Error())
		}
	}
	rejected := func(plan scramPlan, phrase string) {
		t.Helper()
		sent, err := b.applySCRAM(ctx, plan, "reviewed-fixture")
		if sent || err == nil || !strings.Contains(err.Error(), phrase) {
			t.Fatalf("review should reject with %q before sending a write: sent=%v, err=%v", phrase, sent, err)
		}
	}
	add := prepare(scramAdd)
	wrongCluster := add
	wrongCluster.cluster = "wrong-fixture-cluster"
	rejected(wrongCluster, "cluster identity changed")
	externalChange(target.iterations)
	rejected(add, "already has a password")
	if _, err := b.prepareSCRAM(ctx, scramAdd, target); err == nil {
		t.Fatal("Add allowed review of an existing credential")
	}
	revoke := prepare(scramRevoke)
	externalChange(4096)
	rejected(revoke, "iteration count changed")
	target.iterations = 4096
	revoke = prepare(scramRevoke)
	if sent, err := b.applySCRAM(ctx, revoke, ""); !sent || err != nil {
		t.Fatalf("revoking reviewed credential: sent=%v, err=%v", sent, err)
	}
	rows, err := b.listSCRAMCredentials(ctx)
	if err != nil || slices.ContainsFunc(rows, func(row scramCredential) bool { return row.user == target.user }) {
		t.Fatalf("revoked user still present or listing failed: %v, %v", rows, err)
	}
}
