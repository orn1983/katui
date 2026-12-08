package katui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/twmb/franz-go/pkg/kmsg"
)

// Kafka defines TWO_PHASE_COMMIT as 15. kmsg does not name it yet.
const aclTwoPhaseCommit kmsg.ACLOperation = 15

type aclBinding struct {
	kind                      kmsg.ACLResourceType
	pattern                   kmsg.ACLResourcePatternType
	operation                 kmsg.ACLOperation
	permission                kmsg.ACLPermissionType
	resource, principal, host string
}

type aclChange struct {
	before, after aclBinding // A zero binding means there is nothing to remove or create.
}

func aclOperationName(op kmsg.ACLOperation) string {
	if op == aclTwoPhaseCommit {
		return "TWO_PHASE_COMMIT"
	}
	return op.String()
}

func compareACL(a, b aclBinding) int {
	return cmp.Or(cmp.Compare(a.principal, b.principal), cmp.Compare(a.kind, b.kind),
		cmp.Compare(a.resource, b.resource), cmp.Compare(a.pattern, b.pattern),
		cmp.Compare(a.host, b.host), cmp.Compare(a.operation, b.operation), cmp.Compare(a.permission, b.permission))
}

func (a aclBinding) validate() error {
	switch {
	case a.kind <= kmsg.ACLResourceTypeAny || a.kind > kmsg.ACLResourceTypeUser:
		return errors.New("choose a resource type")
	case a.pattern != kmsg.ACLResourcePatternTypeLiteral && a.pattern != kmsg.ACLResourcePatternTypePrefixed:
		return errors.New("choose a literal or prefixed resource pattern")
	case a.operation <= kmsg.ACLOperationAny || a.operation > aclTwoPhaseCommit:
		return errors.New("choose an ACL operation")
	case a.permission != kmsg.ACLPermissionTypeAllow && a.permission != kmsg.ACLPermissionTypeDeny:
		return errors.New("choose ALLOW or DENY")
	case a.kind == kmsg.ACLResourceTypeCluster && (a.resource != "kafka-cluster" || a.pattern != kmsg.ACLResourcePatternTypeLiteral):
		return errors.New("use the LITERAL resource kafka-cluster for a cluster ACL")
	case strings.TrimSpace(a.resource) == "":
		return errors.New("enter a resource name or prefix")
	case !strings.Contains(a.principal, ":"):
		return errors.New("enter a principal including its type, for example User:alice")
	case strings.TrimSpace(a.host) == "":
		return errors.New("enter a host or use * for every host")
	}
	return nil
}

func (a aclBinding) summary() string {
	return fmt.Sprintf("Resource    %s %q (%s)\nPrincipal   %q\nHost        %q\nPermission  %s %s\n",
		a.kind, a.resource, a.pattern, a.principal, a.host, a.permission, aclOperationName(a.operation))
}

func describeACLs(ctx context.Context, client kmsg.Requestor, req *kmsg.DescribeACLsRequest) ([]aclBinding, error) {
	raw, err := client.Request(ctx, req)
	if err != nil {
		return nil, err
	}
	resp := raw.(*kmsg.DescribeACLsResponse)
	if err := kafkaError(resp.ErrorCode, resp.ErrorMessage); err != nil {
		return nil, err
	}
	var bindings []aclBinding
	for _, r := range resp.Resources {
		for _, a := range r.ACLs {
			bindings = append(bindings, aclBinding{
				kind: r.ResourceType, resource: r.ResourceName, pattern: r.ResourcePatternType,
				principal: a.Principal, host: a.Host, operation: a.Operation, permission: a.PermissionType,
			})
		}
	}
	return bindings, nil
}

func (b *broker) listACLs(ctx context.Context) ([]aclBinding, error) {
	return describeACLs(ctx, b.client, &kmsg.DescribeACLsRequest{
		ResourceType: kmsg.ACLResourceTypeAny, ResourcePatternType: kmsg.ACLResourcePatternTypeAny,
		Operation: kmsg.ACLOperationAny, PermissionType: kmsg.ACLPermissionTypeAny,
	})
}

func (b *broker) aclExists(ctx context.Context, id int32, a aclBinding) (bool, error) {
	rows, err := describeACLs(ctx, b.client.Broker(int(id)), &kmsg.DescribeACLsRequest{
		ResourceType: a.kind, ResourceName: &a.resource, ResourcePatternType: a.pattern,
		Principal: &a.principal, Host: &a.host, Operation: a.operation, PermissionType: a.permission,
	})
	if err != nil || len(rows) == 0 {
		return false, err
	}
	if len(rows) != 1 || rows[0] != a {
		return false, errors.New("Kafka returned unexpected matches for the exact ACL")
	}
	return true, nil
}

func (b *broker) checkACLChange(ctx context.Context, id int32, c aclChange) error {
	if c.before != (aclBinding{}) {
		exists, err := b.aclExists(ctx, id, c.before)
		if err != nil {
			return err
		}
		if !exists {
			return errors.New("the original ACL no longer exists")
		}
	}
	if c.after != (aclBinding{}) {
		exists, err := b.aclExists(ctx, id, c.after)
		if err != nil {
			return err
		}
		if exists {
			return errors.New("the proposed ACL already exists")
		}
	}
	return nil
}

func (b *broker) prepareACL(ctx context.Context, c aclChange) (adminPlan, error) {
	p := adminPlan{acl: &c, target: c.before.resource}
	switch {
	case c.before == c.after:
		return p, errors.New("change at least one ACL field")
	case c.before == (aclBinding{}):
		p.operation, p.target = "Create ACL", c.after.resource
	case c.after == (aclBinding{}):
		p.operation = "Delete ACL"
	default:
		p.operation = "Replace ACL"
	}
	for _, a := range []aclBinding{c.before, c.after} {
		if a != (aclBinding{}) {
			if err := a.validate(); err != nil {
				return p, err
			}
		}
	}
	cluster, id, err := b.metadataBroker(ctx)
	if err != nil {
		return p, err
	}
	if err := b.checkACLChange(ctx, id, c); err != nil {
		return p, err
	}
	p.cluster = cluster
	var review strings.Builder
	fmt.Fprintf(&review, "Cluster  %s (%s)\nAction   %s\n\n", b.cluster, cluster, p.operation)
	if c.after != (aclBinding{}) {
		review.WriteString("Add binding\n" + c.after.summary() + "\n")
	}
	if c.before != (aclBinding{}) {
		review.WriteString("Remove binding\n" + c.before.summary() + "\n")
	}
	if c.before != (aclBinding{}) && c.after != (aclBinding{}) {
		review.WriteString("Kafka applies these as two requests. Katui adds the replacement first. Both entries can exist if removal fails.\n")
	}
	p.review = review.String()
	return p, nil
}

func (b *broker) createACL(ctx context.Context, id int32, a aclBinding) error {
	raw, err := b.client.Broker(int(id)).Request(ctx, &kmsg.CreateACLsRequest{
		Creations: []kmsg.CreateACLsRequestCreation{{
			ResourceType: a.kind, ResourceName: a.resource, ResourcePatternType: a.pattern,
			Principal: a.principal, Host: a.host, Operation: a.operation, PermissionType: a.permission,
		}},
	})
	if err != nil {
		return err
	}
	results := raw.(*kmsg.CreateACLsResponse).Results
	if len(results) != 1 {
		return errors.New("Kafka did not return one ACL creation result")
	}
	return kafkaError(results[0].ErrorCode, results[0].ErrorMessage)
}

func (b *broker) deleteACL(ctx context.Context, id int32, a aclBinding) error {
	// A nil field or ANY/MATCH enum could remove unrelated bindings.
	if err := a.validate(); err != nil {
		return err
	}
	raw, err := b.client.Broker(int(id)).Request(ctx, &kmsg.DeleteACLsRequest{
		Filters: []kmsg.DeleteACLsRequestFilter{{
			ResourceType: a.kind, ResourceName: &a.resource, ResourcePatternType: a.pattern,
			Principal: &a.principal, Host: &a.host, Operation: a.operation, PermissionType: a.permission,
		}},
	})
	if err != nil {
		return err
	}
	results := raw.(*kmsg.DeleteACLsResponse).Results
	if len(results) != 1 {
		return errors.New("Kafka did not return one ACL deletion result")
	}
	if result := results[0]; result.ErrorCode != 0 {
		return kafkaError(result.ErrorCode, result.ErrorMessage)
	}
	matches := results[0].MatchingACLs
	if len(matches) != 1 {
		return fmt.Errorf("Kafka returned %d ACL deletion matches, expected one", len(matches))
	}
	m := matches[0]
	removed := aclBinding{
		kind: m.ResourceType, pattern: m.ResourcePatternType, operation: m.Operation, permission: m.PermissionType,
		resource: m.ResourceName, principal: m.Principal, host: m.Host,
	}
	if removed != a {
		return errors.New("Kafka returned a deletion result for a different ACL")
	}
	return kafkaError(m.ErrorCode, m.ErrorMessage)
}

func (b *broker) applyACL(ctx context.Context, id int32, c aclChange) (bool, error) {
	if err := b.checkACLChange(ctx, id, c); err != nil {
		return false, err
	}
	creating := c.after != (aclBinding{})
	if creating {
		if err := b.createACL(ctx, id, c.after); err != nil {
			return true, err
		}
	}
	if c.before != (aclBinding{}) {
		err := b.deleteACL(ctx, id, c.before)
		if creating && err != nil {
			return true, fmt.Errorf("Kafka accepted the replacement but did not confirm removal of the original: %w", err)
		}
		return true, err
	}
	return true, nil
}
