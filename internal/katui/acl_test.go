package katui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kmsg"
	"github.com/twmb/franz-go/pkg/kversion"
)

func aclTestCluster(t *testing.T, extra ...kfake.Opt) (*kfake.Cluster, string) {
	t.Helper()
	options := []kfake.Opt{kfake.NumBrokers(1), kfake.EnableACLs(), kfake.EnableSASL(),
		kfake.Superuser("SCRAM-SHA-256", "acl-test", "fixture")}
	c := kfake.MustCluster(append(options, extra...)...)
	t.Cleanup(c.Close)
	config := filepath.Join(t.TempDir(), "client.json")
	if err := os.WriteFile(config, []byte(`{"sasl":{"mechanism":"SCRAM-SHA-256","username":"acl-test","password":"fixture"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	return c, config
}

func TestACLDeleteRefusesDowngradeWithoutPattern(t *testing.T) {
	versions := kversion.V4_0_0()
	versions.SetMaxKeyVersion(int16(kmsg.DeleteACLs), 0)
	cluster, config := aclTestCluster(t, kfake.MaxVersions(versions))
	b := &broker{options: options{brokers: cluster.ListenAddrs(), config: config, timeout: 3 * time.Second}}
	if err := b.open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.close)
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	_, id, err := b.metadataBroker(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	cluster.ControlKey(int16(kmsg.DeleteACLs), func(kmsg.Request) (kmsg.Response, error, bool) {
		requests.Add(1)
		return nil, nil, false
	})
	a := aclBinding{kind: kmsg.ACLResourceTypeTopic, resource: "parcel.", pattern: kmsg.ACLResourcePatternTypePrefixed,
		principal: "User:reader", host: "*", operation: kmsg.ACLOperationRead, permission: kmsg.ACLPermissionTypeAllow}
	if err := b.deleteACL(ctx, id, a); err == nil || requests.Load() != 0 {
		t.Fatalf("patternless deletion reached Kafka: requests=%d, err=%v", requests.Load(), err)
	}
}

func TestACLBindingRequiresExactFields(t *testing.T) {
	a := aclBinding{kind: kmsg.ACLResourceTypeTopic, resource: "*", pattern: kmsg.ACLResourcePatternTypeLiteral,
		principal: "User:*", host: "*", operation: kmsg.ACLOperationAll, permission: kmsg.ACLPermissionTypeAllow}
	if err := a.validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*aclBinding){
		"any resource":   func(a *aclBinding) { a.kind = kmsg.ACLResourceTypeAny },
		"any pattern":    func(a *aclBinding) { a.pattern = kmsg.ACLResourcePatternTypeAny },
		"matching name":  func(a *aclBinding) { a.pattern = kmsg.ACLResourcePatternTypeMatch },
		"any operation":  func(a *aclBinding) { a.operation = kmsg.ACLOperationAny },
		"any permission": func(a *aclBinding) { a.permission = kmsg.ACLPermissionTypeAny },
		"blank name":     func(a *aclBinding) { a.resource = "" },
		"blank host":     func(a *aclBinding) { a.host = "" },
		"bare principal": func(a *aclBinding) { a.principal = "alice" },
	} {
		t.Run(name, func(t *testing.T) {
			draft := a
			change(&draft)
			if err := draft.validate(); err == nil {
				t.Fatalf("accepted imprecise binding %+v", draft)
			}
		})
	}
}

func TestACLReplaceRevalidatesAndPreservesBindingsOnErrors(t *testing.T) {
	cluster, config := aclTestCluster(t)
	b := &broker{options: options{brokers: cluster.ListenAddrs(), config: config, timeout: 3 * time.Second}}
	if err := b.open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.close)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, id, err := b.metadataBroker(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before := aclBinding{kind: kmsg.ACLResourceTypeTopic, resource: "parcel.", pattern: kmsg.ACLResourcePatternTypePrefixed,
		principal: "User:reader", host: "*", operation: kmsg.ACLOperationRead, permission: kmsg.ACLPermissionTypeAllow}
	after := before
	after.host = "192.0.2.10"
	other := before
	other.pattern = kmsg.ACLResourcePatternTypeLiteral
	for _, a := range []aclBinding{before, other} {
		if err := b.createACL(ctx, id, a); err != nil {
			t.Fatal(err)
		}
	}
	assertBindings := func(want ...aclBinding) {
		t.Helper()
		got, err := b.listACLs(ctx)
		slices.SortFunc(got, compareACL)
		slices.SortFunc(want, compareACL)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("bindings = %+v, error = %v, want %+v", got, err, want)
		}
	}
	review := func(change aclChange) adminPlan {
		t.Helper()
		plan, err := b.prepareACL(ctx, change)
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	change := aclChange{before: before, after: after}
	plan := review(change)
	assertBindings(before, other)
	wrongCluster := plan
	wrongCluster.cluster = "another-cluster"
	if sent, err := b.applyAdmin(ctx, wrongCluster); sent || err == nil {
		t.Fatalf("review for another cluster applied: sent=%t err=%v", sent, err)
	}
	if err := b.createACL(ctx, id, after); err != nil {
		t.Fatal(err)
	}
	if sent, err := b.applyAdmin(ctx, plan); sent || err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("review with a concurrent replacement applied: sent=%t err=%v", sent, err)
	}
	assertBindings(before, after, other)
	deleteReplacement := review(aclChange{before: after})
	if sent, err := b.applyAdmin(ctx, deleteReplacement); !sent || err != nil {
		t.Fatalf("delete replacement: sent=%t err=%v", sent, err)
	}
	assertBindings(before, other)

	plan = review(change)
	cluster.ControlKey(int16(kmsg.CreateACLs), func(req kmsg.Request) (kmsg.Response, error, bool) {
		resp := req.ResponseKind().(*kmsg.CreateACLsResponse)
		resp.Results = []kmsg.CreateACLsResponseResult{{ErrorCode: kerr.RequestTimedOut.Code}}
		return resp, nil, true
	})
	if sent, err := b.applyAdmin(ctx, plan); !sent || !errors.Is(err, kerr.RequestTimedOut) {
		t.Fatalf("timed out create: sent=%t err=%v", sent, err)
	}
	assertBindings(before, other)

	plan = review(change)
	cluster.ControlKey(int16(kmsg.DeleteACLs), func(req kmsg.Request) (kmsg.Response, error, bool) {
		resp := req.ResponseKind().(*kmsg.DeleteACLsResponse)
		resp.Results = []kmsg.DeleteACLsResponseResult{{ErrorCode: kerr.ClusterAuthorizationFailed.Code}}
		return resp, nil, true
	})
	if sent, err := b.applyAdmin(ctx, plan); !sent || !errors.Is(err, kerr.ClusterAuthorizationFailed) ||
		!strings.Contains(err.Error(), "accepted the replacement") {
		t.Fatalf("partial replacement: sent=%t err=%v", sent, err)
	}
	assertBindings(before, after, other)
	deleteOriginal := review(aclChange{before: before})
	if sent, err := b.applyAdmin(ctx, deleteOriginal); !sent || err != nil {
		t.Fatalf("delete prefixed binding: sent=%t err=%v", sent, err)
	}
	assertBindings(after, other)
	if sent, err := b.applyAdmin(ctx, deleteOriginal); sent || err == nil {
		t.Fatalf("replayed deletion: sent=%t err=%v", sent, err)
	}
}
