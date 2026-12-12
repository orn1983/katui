package katui

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/orn1983/katui/internal/webui"
	"github.com/twmb/franz-go/pkg/kadm"
)

type webBroker struct {
	*broker
	store *payloadStore
	// The server calls Monitor serially. Histories are kept while a detail is watched.
	measurements map[observationKey]*measurement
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
			if t, ok := md[name]; ok && t.Err == nil {
				watched[name] = t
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
		if out.GroupsError != nil {
			return
		}
		near := make([]string, 0, len(watchGroups))
		for _, name := range watchGroups {
			if _, found := slices.BinarySearch(out.Groups, name); found {
				near = append(near, name)
			}
		}
		groups = b.groupSnapshots(ctx, near)
	})
	pending.Wait()

	next := make(map[observationKey]*measurement)
	out.TopicDetails = make(map[string]webui.Detail, len(topics))
	out.GroupDetails = make(map[string]webui.Detail, len(groups))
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
	b.measurements = next
	return out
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
