package katui

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kmsg"
)

func scramTLSTestCluster(t *testing.T, extra ...kfake.Opt) (*kfake.Cluster, string, *tls.Config) {
	t.Helper()
	ca, cert := writePropertiesTestCA(t, t.TempDir())
	cluster, config := aclTestCluster(t, append([]kfake.Opt{kfake.TLS(&tls.Config{
		Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12,
	})}, extra...)...)
	security, err := loadSecurityConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	security.TLS, security.CAFile, security.CAFileOnly = true, ca, true
	data, err := json.Marshal(security)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, data, 0600); err != nil {
		t.Fatal(err)
	}
	clientTLS, err := security.tlsConfig()
	if err != nil {
		t.Fatal(err)
	}
	return cluster, config, clientTLS
}

func TestSCRAMApplyRejectsStaleReview(t *testing.T) {
	cluster, config, _ := scramTLSTestCluster(t)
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

func TestSCRAMPlaintextBlocksPasswordWrites(t *testing.T) {
	const user = "plaintext-fixture"
	cluster, config := aclTestCluster(t, kfake.Superuser("SCRAM-SHA-512", user, "fixture"))
	b := &broker{options: options{brokers: cluster.ListenAddrs(), config: config, timeout: 3 * time.Second}}
	if err := b.open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.close)
	ctx := t.Context()
	rows, err := b.listSCRAMCredentials(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(rows, func(row scramCredential) bool { return row.user == user })
	if i < 0 {
		t.Fatal("plaintext profile could not list SCRAM credentials")
	}
	target := rows[i]
	clusterID, _, err := b.metadataBroker(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var upserts atomic.Int32
	cluster.ControlKey(int16(kmsg.AlterUserSCRAMCredentials), func(req kmsg.Request) (kmsg.Response, error, bool) {
		upserts.Add(int32(len(req.(*kmsg.AlterUserSCRAMCredentialsRequest).Upsertions)))
		return nil, nil, false
	})
	add := scramCredential{"new-fixture", kadm.ScramSha512, scramDefaultIterations}
	for _, plan := range []scramPlan{{clusterID, scramAdd, add}, {clusterID, scramRotate, target}} {
		if _, err := b.prepareSCRAM(ctx, plan.operation, plan.target); !errors.Is(err, errSCRAMRequiresTLS) {
			t.Fatalf("plaintext review of %s: %v", plan.operation, err)
		}
		if sent, err := b.applySCRAM(ctx, plan, "fixture-password"); sent || !errors.Is(err, errSCRAMRequiresTLS) {
			t.Fatalf("plaintext apply of %s: sent=%v, err=%v", plan.operation, sent, err)
		}
	}
	if upserts.Load() != 0 {
		t.Fatal("a SCRAM upsert reached the plaintext listener")
	}
	revoke, err := b.prepareSCRAM(ctx, scramRevoke, target)
	if err != nil {
		t.Fatal(err)
	}
	if sent, err := b.applySCRAM(ctx, revoke, ""); !sent || err != nil {
		t.Fatalf("plaintext revoke: sent=%v, err=%v", sent, err)
	}
}
