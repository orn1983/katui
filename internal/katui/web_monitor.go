package katui

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/orn1983/katui/internal/webui"
	"github.com/twmb/franz-go/pkg/kadm"
)

const webGroupBackgroundInterval = 15 * time.Second

type webBroker struct {
	*broker
	store *payloadStore
	// The server calls Monitor serially. Published detail snapshots are immutable.
	measurements map[observationKey]*measurement
	groupDetails map[string]webui.Detail
}

func (b *webBroker) Monitor(ctx context.Context, watchTopics, watchGroups []string) webui.Observation {
	ctx, cancel := context.WithTimeout(ctx, b.timeout)
	defer cancel()
	var (
		out       webui.Observation
		topics    map[string]topicSample
		groups    map[string]groupSample
		sizeError error
	)
	topicErrors := make(map[string]string)
	groupPoll := make(map[string]bool)
	var pending sync.WaitGroup
	pending.Go(func() {
		md, err := b.metadata(ctx)
		out.TopicsError = err
		if err != nil {
			return
		}
		for _, name := range md.Names() {
			detail := md[name]
			if detail.Err != nil {
				continue
			}
			summary := summarizeTopicISR(detail)
			out.Topics = append(out.Topics, webui.Topic{
				Name: name, Partitions: detail.Partitions.Numbers(),
				Internal: detail.IsInternal || strings.HasPrefix(name, "__"),
				InSync:   summary.inSync, Replicas: summary.assigned, Affected: summary.degraded,
				Complete: summary.complete, Critical: summary.critical,
			})
		}
		watched := make(kadm.TopicDetails, len(watchTopics))
		for _, name := range watchTopics {
			if t, ok := md[name]; ok {
				if t.Err == nil {
					watched[name] = t
				} else {
					topicErrors[name] = t.Err.Error()
				}
			}
		}
		md = watched
		if len(md) == 0 {
			return
		}
		var sizes map[partKey]int64
		var disk sync.WaitGroup
		disk.Go(func() { sizes, sizeError = b.sizes(ctx, md) })
		topics, _ = b.topicOffsets(ctx, md)
		disk.Wait()
		for _, topic := range topics {
			for i, p := range topic.Partitions {
				if size, ok := sizes[p.partKey]; ok {
					topic.Partitions[i].Bytes = ptr(size)
				}
			}
		}
	})
	pending.Go(func() {
		out.Groups, out.GroupsError = b.groupNames(ctx)
		names := out.Groups
		if out.GroupsError != nil {
			names = sortedKeys(b.groupDetails)
		}
		out.GroupDetails = make(map[string]webui.Detail, len(names))
		var due []string
		now := time.Now()
		for _, name := range names {
			previous, cached := b.groupDetails[name]
			poll := !cached || !now.Before(previous.At.Add(webGroupBackgroundInterval)) || slices.Contains(watchGroups, name)
			groupPoll[name] = poll
			if poll {
				due = append(due, name)
			} else {
				out.GroupDetails[name] = previous
			}
		}
		if out.GroupsError == nil {
			groups = b.groupSnapshots(ctx, due)
		}
	})
	pending.Wait()

	next := make(map[observationKey]*measurement)
	out.TopicDetails = make(map[string]webui.Detail, len(topics))
	for name, sample := range topics {
		detail := webui.Detail{Name: name, At: sample.At, Error: sample.Error, Partitions: []webui.Partition{}}
		if sizeError != nil && detail.Error == "" {
			detail.Error = "Some replica sizes are unavailable."
		}
		for _, p := range sample.Partitions {
			key := observationKey{partKey: p.partKey}
			m := b.measurements[key]
			if m == nil || m.identity != sample.ID {
				m = &measurement{identity: sample.ID}
			}
			m.observeTopic(sample.At, p.End)
			next[key] = m
			detail.Partitions = append(detail.Partitions, monitoredPartition(p, m, false))
		}
		out.TopicDetails[name] = detail
	}
	for name, sample := range groups {
		detail := webui.Detail{Name: name, State: sample.State, At: sample.At, Error: sample.Error, Partitions: []webui.Partition{}}
		for _, p := range sample.Partitions {
			key := observationKey{group: name, partKey: p.partKey}
			m := b.measurements[key]
			if m == nil {
				m = &measurement{}
			}
			m.observe(sample.At, p)
			next[key] = m
			detail.Partitions = append(detail.Partitions, monitoredPartition(p, m, true))
		}
		out.GroupDetails[name] = detail
	}
	b.preserveWebGaps(&out, next, watchTopics, groupPoll, topicErrors, time.Now())
	b.measurements = next
	b.groupDetails = out.GroupDetails
	return out
}

func (b *webBroker) preserveWebGaps(out *webui.Observation, next map[observationKey]*measurement, topics []string, groupPoll map[string]bool, topicErrors map[string]string, at time.Time) {
	touchedTopics, touchedGroups := map[string]bool{}, map[string]bool{}
	for key, m := range b.measurements {
		if next[key] != nil {
			continue
		}
		name, details, touched := key.Topic, out.TopicDetails, touchedTopics
		sampleErr := out.TopicsError
		if key.group != "" {
			poll, listed := groupPoll[key.group]
			if !listed {
				continue
			}
			if !poll {
				next[key] = m
				continue
			}
			name, details, touched = key.group, out.GroupDetails, touchedGroups
			sampleErr = out.GroupsError
		} else if !slices.Contains(topics, name) {
			continue
		}
		detail := details[name]
		if detail.Error == "" && sampleErr != nil {
			detail.Error = sampleErr.Error()
		}
		if detail.Error == "" && key.group == "" {
			detail.Error = topicErrors[name]
		}
		if detail.Error == "" {
			// A successful catalog sample is authoritative for removals.
			continue
		}
		if key.group == "" {
			m.observeTopic(at, nil)
		} else {
			m.missGroupSample(at)
		}
		next[key] = m
		detail.Name, detail.At = name, at
		detail.Partitions = append(detail.Partitions, webui.Partition{
			Topic: key.Topic, ID: key.Partition, History: webRateHistory(m), Resets: m.discontinuities,
		})
		details[name] = detail
		touched[name] = true
	}
	for _, batch := range []struct {
		details map[string]webui.Detail
		touched map[string]bool
	}{{out.TopicDetails, touchedTopics}, {out.GroupDetails, touchedGroups}} {
		for name := range batch.touched {
			slices.SortFunc(batch.details[name].Partitions, func(a, b webui.Partition) int {
				if comparison := cmp.Compare(a.Topic, b.Topic); comparison != 0 {
					return comparison
				}
				return cmp.Compare(a.ID, b.ID)
			})
		}
	}
}

func webOffset(value *int64) string {
	if value == nil {
		return ""
	}
	return strconv.FormatInt(*value, 10)
}

func monitoredPartition(p partition, m *measurement, group bool) webui.Partition {
	row := webui.Partition{
		Topic: p.Topic, ID: p.Partition, Low: webOffset(p.Low), End: webOffset(p.End),
		Commit: webOffset(p.Commit), Lag: webOffset(p.lag()), Bytes: webOffset(p.Bytes),
		Leader: p.Leader, Replicas: p.Replicas, InSync: p.ISR, Owner: p.Owner, Client: p.Client, Error: p.Error,
		Resets: m.discontinuities,
	}
	offsets := &m.end
	if group {
		offsets = &m.commit
		row.ETA = m.eta(p.lag(), false)
	}
	if rate, ok := offsets.instant(); ok {
		row.Rate = ptr(rate)
	}
	row.History = webRateHistory(m)
	return row
}

func webRateHistory(m *measurement) []webui.RateSample {
	if m == nil {
		return nil
	}
	out := make([]webui.RateSample, len(m.history))
	for i, sample := range m.history {
		out[i].At = sample.at
		if sample.known {
			out[i].Value = ptr(sample.rate)
		}
	}
	return out
}
