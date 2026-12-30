package katui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/orn1983/katui/internal/topicconfig"
	"github.com/orn1983/katui/internal/webui"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kmsg"
)

func (b *webBroker) AdminFields(ctx context.Context, view, target string) (webui.AdminFields, error) {
	ctx, cancel := context.WithTimeout(ctx, b.timeout)
	defer cancel()
	var out webui.AdminFields
	switch view {
	case "settings", "topic-info":
		if view == "topic-info" {
			if !topicName.MatchString(target) || target == "." || target == ".." {
				return out, errors.New("invalid topic name")
			}
			_, topic, err := describeTopic(ctx, b.client, target)
			if err != nil {
				return out, err
			}
			out.TopicInfo = webTopicInfo(topic)
		}
		settings, err := b.settings(ctx, target)
		if err != nil {
			// Describe and DescribeConfigs are independent permissions.
			if out.TopicInfo != nil {
				out.SettingsError = err.Error()
				return out, nil
			}
			return out, err
		}
		for _, name := range sortedKeys(settings) {
			entry := settings[name]
			row := webui.ConfigRow{Name: name, Source: entry.source, Editable: modifiable(name, entry) == nil}
			if out.TopicInfo != nil {
				row.Display, row.Raw = entry.displayValues(name)
			} else if row.Editable {
				hint := topicconfig.Lookup(name)
				row.Help, row.Examples = hint.Help, hint.Examples
				row.Value = topicconfig.EditValue(name, entry.value)
				row.Display = topicconfig.Describe(name, entry.value)
			}
			out.Settings = append(out.Settings, row)
		}
	case "offsets":
		offsets, err := b.storedOffsets(ctx, target)
		if err != nil {
			return out, err
		}
		for key, offset := range offsets {
			out.Offsets = append(out.Offsets, webui.OffsetRow{
				PartitionRef: webui.PartitionRef{Topic: key.Topic, ID: key.Partition},
				Offset:       strconv.FormatInt(offset, 10),
			})
		}
		slices.SortFunc(out.Offsets, func(a, b webui.OffsetRow) int {
			return comparePart(partKey{a.Topic, a.ID}, partKey{b.Topic, b.ID})
		})
	default:
		return out, errors.New("unknown administration view")
	}
	return out, nil
}

func webTopicInfo(topic kmsg.MetadataResponseTopic) *webui.TopicInfo {
	out := &webui.TopicInfo{
		Internal:   topic.IsInternal || (topic.Topic != nil && strings.HasPrefix(*topic.Topic, "__")),
		Partitions: make([]webui.TopicPartition, 0, len(topic.Partitions)),
	}
	if topic.TopicID != ([16]byte{}) {
		out.TopicID = kadm.TopicID(topic.TopicID).String()
	}
	for _, p := range topic.Partitions {
		row := webui.TopicPartition{
			ID: p.Partition, Leader: p.Leader,
			Replicas: append([]int32{}, p.Replicas...),
			InSync:   append([]int32{}, p.ISR...),
			Offline:  append([]int32{}, p.OfflineReplicas...),
		}
		if err := kerr.ErrorForCode(p.ErrorCode); err != nil {
			row.Error = err.Error()
		}
		out.Partitions = append(out.Partitions, row)
	}
	slices.SortFunc(out.Partitions, func(a, b webui.TopicPartition) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

func readACL(input *webui.ACLDraft) (aclBinding, error) {
	if input == nil {
		return aclBinding{}, nil
	}
	kind, errKind := kmsg.ParseACLResourceType(input.Kind)
	pattern, errPattern := kmsg.ParseACLResourcePatternType(input.Pattern)
	operation := aclTwoPhaseCommit
	var errOperation error
	if input.Operation != "TWO_PHASE_COMMIT" {
		operation, errOperation = kmsg.ParseACLOperation(input.Operation)
	}
	permission, errPermission := kmsg.ParseACLPermissionType(input.Permission)
	if err := errors.Join(errKind, errPattern, errOperation, errPermission); err != nil {
		return aclBinding{}, err
	}
	return aclBinding{kind: kind, pattern: pattern, operation: operation, permission: permission,
		resource: input.Resource, principal: input.Principal, host: input.Host}, nil
}

func (b *webBroker) PrepareAdmin(ctx context.Context, draft webui.AdminDraft) (webui.AdminReview, error) {
	ctx, cancel := context.WithTimeout(ctx, b.timeout)
	defer cancel()
	switch draft.Action {
	case "scram-add", "scram-rotate", "scram-revoke":
		return b.prepareWebSCRAM(ctx, draft)
	case "acl-create", "acl-edit", "acl-delete":
		valid := map[string]bool{
			"acl-create": draft.Before == nil && draft.After != nil,
			"acl-edit":   draft.Before != nil && draft.After != nil,
			"acl-delete": draft.Before != nil && draft.After == nil,
		}
		if !valid[draft.Action] {
			return webui.AdminReview{}, errors.New("invalid ACL draft")
		}
		before, err := readACL(draft.Before)
		if err != nil {
			return webui.AdminReview{}, err
		}
		after, err := readACL(draft.After)
		if err != nil {
			return webui.AdminReview{}, err
		}
		plan, err := b.prepareACL(ctx, aclChange{before: before, after: after})
		if err != nil {
			return webui.AdminReview{}, err
		}
		return b.webAdminReview(plan, strings.ToUpper(plan.operation)), nil
	}

	op, valid := map[string]string{
		"topic-create": opCreate, "topic-configure": opConfig, "topic-delete": opDeleteTopic,
		"group-reset": opReset, "group-rebalance": opRebalance, "group-delete": opDeleteGroup,
	}[draft.Action]
	if !valid || draft.Target == "" {
		return webui.AdminReview{}, errors.New("choose an administration action and target")
	}
	input := adminInput{operation: op, target: draft.Target, partitions: draft.Partitions, replicas: draft.Replicas}
	if op == opCreate || op == opConfig {
		input.settings = make(map[string]*string, len(draft.Settings))
		for _, key := range sortedKeys(draft.Settings) {
			if strings.TrimSpace(key) == "" {
				return webui.AdminReview{}, errors.New("enter all setting names")
			}
			value := draft.Settings[key]
			if value == nil {
				if op == opConfig {
					input.settings[key] = nil
				}
				continue
			}
			raw, err := topicconfig.Parse(key, *value)
			if err != nil {
				return webui.AdminReview{}, fmt.Errorf("%s: %w", key, err)
			}
			input.settings[key] = ptr(raw)
		}
	}
	if op == opReset {
		modes := map[string]offsetResetMode{"absolute": resetAbsolute, "relative": resetRelative,
			"timestamp": resetTimestamp, "earliest": resetEarliest, "latest": resetLatest}
		mode, exists := modes[draft.Mode]
		if !exists {
			return webui.AdminReview{}, errors.New("choose a reset mode")
		}
		input.mode, input.value = mode, draft.Value
		for _, selected := range draft.Selected {
			if !topicName.MatchString(selected.Topic) || selected.ID < 0 {
				return webui.AdminReview{}, errors.New("invalid partition selection")
			}
			input.selected = append(input.selected, partKey{selected.Topic, selected.ID})
		}
		slices.SortFunc(input.selected, comparePart)
		input.selected = slices.Compact(input.selected)
	}
	plan, err := b.prepareAdmin(ctx, input)
	if err != nil {
		return webui.AdminReview{}, err
	}
	return b.webAdminReview(plan, plan.target), nil
}

func (b *webBroker) webAdminReview(plan adminPlan, confirm string) webui.AdminReview {
	return webui.AdminReview{Summary: plan.review, Confirm: confirm, SettingCount: len(plan.settings),
		Apply: func(ctx context.Context, _ string) webui.AdminResult {
			ctx, cancel := context.WithTimeout(ctx, b.timeout)
			defer cancel()
			sent, err := b.applyAdmin(ctx, plan)
			message := "Kafka accepted " + strings.ToLower(plan.operation) + " for " + plan.target + "."
			if err == nil && plan.operation == opRebalance {
				message += " Group convergence is pending."
			}
			return webAdminOutcome(sent, err, message)
		}}
}

func (b *webBroker) prepareWebSCRAM(ctx context.Context, draft webui.AdminDraft) (webui.AdminReview, error) {
	op := map[string]scramOperation{"scram-add": scramAdd, "scram-rotate": scramRotate, "scram-revoke": scramRevoke}[draft.Action]
	mechanism := map[string]kadm.ScramMechanism{"SCRAM-SHA-256": kadm.ScramSha256, "SCRAM-SHA-512": kadm.ScramSha512}[draft.Mechanism]
	iterations := draft.Iterations
	if op == scramAdd {
		iterations = scramDefaultIterations
	}
	target := scramCredential{user: draft.Target, mechanism: mechanism, iterations: iterations}
	plan, err := b.prepareSCRAM(ctx, op, target)
	if err != nil {
		return webui.AdminReview{}, err
	}
	summary := fmt.Sprintf("Cluster    %s (%s)\nAction     %s\nUsername   %q\nMechanism  %s\nIterations %d",
		b.cluster, plan.cluster, op, target.user, target.mechanism, target.iterations)
	if op == scramAdd {
		summary += "\n\nKafka may replace a credential added concurrently for the same username and mechanism."
	} else {
		summary += "\n\nCheck the clients that rely on this credential before continuing."
	}
	return webui.AdminReview{Summary: summary, Confirm: draft.Target, Password: op != scramRevoke,
		Apply: func(ctx context.Context, password string) webui.AdminResult {
			ctx, cancel := context.WithTimeout(ctx, b.timeout)
			defer cancel()
			sent, err := b.applySCRAM(ctx, plan, password)
			return webAdminOutcome(sent, err, fmt.Sprintf("Kafka accepted %s for %q (%s).", strings.ToLower(string(op)), target.user, target.mechanism))
		}}, nil
}

func webAdminOutcome(sent bool, err error, accepted string) webui.AdminResult {
	if err == nil {
		return webui.AdminResult{Accepted: true, Message: accepted}
	}
	prefix := "Review rejected. "
	if sent {
		prefix = "Kafka may have changed some state. Reload and check before trying again. "
	}
	return webui.AdminResult{Uncertain: sent, Message: prefix + err.Error()}
}
