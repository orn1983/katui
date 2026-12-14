package katui

import (
	"cmp"
	"context"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/orn1983/katui/internal/webui"
	"github.com/twmb/franz-go/pkg/kadm"
)

type webBroker struct {
	*broker
	store *payloadStore
	// The server calls Monitor serially. Published detail snapshots are immutable.
	measurements map[observationKey]*measurement
	last         webui.Observation
	catalog      kadm.TopicDetails
	topicEnds    map[string]topicEndHistory
	diskSizes    map[partKey]int64
	sizeError    error
}

// The overview already reads every partition. Keep just those log ends and
// one timestamp per topic per poll until a browser opens a partition chart.
type topicEndSample struct {
	at   time.Time
	ends []int64 // In metadata order. A nil slice records a missing sample.
}

type topicEndHistory []topicEndSample

func (h topicEndHistory) add(at time.Time, ends []int64) topicEndHistory {
	// The first visible rate needs one additional offset as its baseline.
	if len(h) == chartSamples+1 {
		h[0] = topicEndSample{}
		h = h[1:]
	}
	return append(h, topicEndSample{at: at, ends: ends})
}

func (h topicEndHistory) warm(m *measurement, index int) {
	// The caller observes the current poll separately, including partial data.
	if len(h) < 2 {
		return
	}
	for _, sample := range h[:len(h)-1] {
		var end *int64
		if index < len(sample.ends) {
			end = &sample.ends[index]
		}
		m.observeTopic(sample.at, end)
	}
}

func (b *webBroker) refreshTopics(ctx context.Context, out *webui.Observation) {
	md, err := b.metadata(ctx)
	out.TopicsError = err
	if err != nil {
		return
	}
	previous := b.catalog
	b.catalog = md
	cached := out.TopicMetrics
	if cached != nil {
		out.TopicMetrics = make(map[string]webui.TopicSummary, len(md))
	}
	out.Topics = nil
	for _, name := range md.Names() {
		detail := md[name]
		if detail.Err != nil {
			continue
		}
		// A recreated topic can reuse the name and partition numbers. Never
		// carry its predecessor's rate, size, or activity timestamp across.
		old := previous[name]
		parts := detail.Partitions.Numbers()
		if old.ID != detail.ID || old.Err != nil || !slices.Equal(old.Partitions.Numbers(), parts) {
			b.diskSizes = nil
			delete(b.topicEnds, name)
		} else if metric, ok := cached[name]; ok {
			out.TopicMetrics[name] = metric
		}
		summary := summarizeTopicISR(detail)
		out.Topics = append(out.Topics, webui.Topic{
			Name: name, Partitions: parts,
			Internal: detail.IsInternal || strings.HasPrefix(name, "__"),
			InSync:   summary.inSync, Replicas: summary.assigned, Affected: summary.degraded,
			Complete: summary.complete, Critical: summary.critical,
		})
	}
}

func (b *webBroker) Monitor(ctx context.Context, req webui.MonitorRequest) webui.Observation {
	ctx, cancel := context.WithTimeout(ctx, b.timeout)
	defer cancel()
	out := b.last
	if req.Idle {
		// Keep metadata for /readyz, but never calculate rates across sessions.
		out = webui.Observation{Topics: out.Topics, TopicsError: out.TopicsError}
		if req.RefreshMetadata {
			b.refreshTopics(ctx, &out)
		}
		b.measurements, b.diskSizes, b.sizeError, b.topicEnds = nil, nil, nil, nil
		b.last = out
		return out
	}
	var (
		topics map[string]topicSample
		groups map[string]groupSample
	)
	topicErrors := make(map[string]string)
	groupPoll := make(map[string]bool)
	var pending sync.WaitGroup
	pending.Go(func() {
		if req.RefreshMetadata {
			b.refreshTopics(ctx, &out)
		}
		if !req.TopicsVisible || out.TopicsError != nil {
			// Stop the rate series, but keep the last disk sample until it is due.
			b.topicEnds = nil
			return
		}
		md := make(kadm.TopicDetails, len(b.catalog))
		for name, t := range b.catalog {
			if t.Err != nil {
				topicErrors[name] = t.Err.Error()
				continue
			}
			md[name] = t
		}
		if len(md) == 0 {
			b.diskSizes, b.sizeError, b.topicEnds = nil, nil, nil
			out.TopicMetrics = nil
			return
		}
		var disk sync.WaitGroup
		if req.RefreshSizes || b.diskSizes == nil {
			disk.Go(func() { b.diskSizes, b.sizeError = b.sizes(ctx, md) })
		}
		topics, _ = b.topicOffsets(ctx, md)
		disk.Wait()
		metrics := make(map[string]webui.TopicSummary, len(topics))
		histories := make(map[string]topicEndHistory, len(topics))
		for name, topic := range topics {
			for i, p := range topic.Partitions {
				if size, ok := b.diskSizes[p.partKey]; ok {
					topic.Partitions[i].Bytes = ptr(size)
				}
			}
			history := b.topicEnds[name]
			var previous []int64
			if len(history) > 0 {
				previous = history[len(history)-1].ends
			}
			metric, ends := summarizeWebTopic(topic, out.TopicMetrics[name], previous)
			metrics[name] = metric
			histories[name] = history.add(topic.At, ends)
		}
		out.TopicMetrics, b.topicEnds = metrics, histories
	})
	pending.Go(func() {
		if req.RefreshGroups {
			names, err := b.groupNames(ctx)
			out.GroupsError = err
			out.Groups = groupCatalogNames(out.Groups, names, err)
		}
		out.GroupDetails = make(map[string]webui.Detail, len(out.Groups))
		var due []string
		for _, name := range out.Groups {
			poll := req.RefreshGroups || req.Groups[name]
			groupPoll[name] = poll
			if poll {
				due = append(due, name)
			} else {
				out.GroupDetails[name] = b.last.GroupDetails[name]
			}
		}
		// A failed listing does not prevent fetching offsets for known groups.
		groups = b.groupSnapshots(ctx, due)
	})
	pending.Wait()

	next := make(map[observationKey]*measurement)
	out.TopicDetails = make(map[string]webui.Detail, len(req.Topics))
	for _, name := range req.Topics {
		sample, ok := topics[name]
		if !ok {
			continue
		}
		detail := webui.Detail{Name: name, At: sample.At, Error: sample.Error, Partitions: []webui.Partition{}}
		for index, p := range sample.Partitions {
			if p.Bytes == nil && b.sizeError != nil && detail.Error == "" {
				detail.Error = "Some replica sizes are unavailable."
			}
			key := observationKey{partKey: p.partKey}
			m := b.measurements[key]
			if m == nil || m.identity != sample.ID {
				m = &measurement{identity: sample.ID}
				b.topicEnds[name].warm(m, index)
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
	b.preserveWebGaps(&out, next, req.Topics, groupPoll, topicErrors, time.Now())
	b.measurements = next
	b.last = out
	return out
}

// Compare consecutive log ends, independent of changes in the retention window.
func summarizeWebTopic(sample topicSample, old webui.TopicSummary, previous []int64) (webui.TopicSummary, []int64) {
	n := len(sample.Partitions)
	summary := webui.TopicSummary{At: sample.At, LastAdvance: old.LastAdvance, Incomplete: sample.Error != "" || n == 0}
	diskKnown := n > 0
	elapsed := sample.At.Sub(old.At).Seconds()
	rateKnown := len(previous) == n && elapsed > 0
	ends := make([]int64, n)
	var count, disk big.Int
	var delta float64
	for i, p := range sample.Partitions {
		if p.Bytes == nil {
			diskKnown = false
		} else {
			disk.Add(&disk, big.NewInt(*p.Bytes))
		}
		if p.Error != "" || p.End == nil || p.Low == nil || *p.Low > *p.End {
			summary.Incomplete = true
			continue
		}
		count.Add(&count, big.NewInt(*p.End-*p.Low))
		ends[i] = *p.End
		if rateKnown {
			if ends[i] < previous[i] {
				rateKnown = false
				summary.LastAdvance = nil
			} else {
				delta += float64(ends[i] - previous[i])
			}
		}
	}
	if diskKnown {
		summary.Bytes = disk.String()
	}
	if summary.Incomplete {
		summary.At, summary.Messages = old.At, old.Messages
		return summary, nil
	}
	summary.Messages = count.String()
	if rateKnown {
		summary.Rate = ptr(delta / elapsed)
		if delta > 0 {
			summary.LastAdvance = ptr(sample.At)
		}
	}
	return summary, ends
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
	lag := p.lag()
	row := webui.Partition{
		Topic: p.Topic, ID: p.Partition, Low: webOffset(p.Low), End: webOffset(p.End),
		Commit: webOffset(p.Commit), Lag: webOffset(lag), Bytes: webOffset(p.Bytes),
		Leader: p.Leader, Replicas: p.Replicas, InSync: p.ISR, Owner: p.Owner, Client: p.Client, Error: p.Error,
		Resets: m.discontinuities,
	}
	offsets := &m.end
	if group {
		offsets = &m.commit
		row.Host = p.Host
		row.OwnerChanges = m.ownerChangeCount
		row.InitialLag = webOffset(m.initialLag)
		if rate, ok := m.end.instant(); ok {
			row.IncomingRate = ptr(rate)
		}
		if progress, ok := m.progress(lag); ok {
			row.Progress = ptr(progress)
		}
		row.ETA = m.eta(lag, false)
		row.ETACompact = m.eta(lag, true)
	} else if len(p.Replicas) > 0 {
		row.Critical = criticalISR(len(p.ISR), len(p.Replicas), p.Leader != nil)
	}
	if rate, ok := offsets.instant(); ok {
		row.Rate = ptr(rate)
	}
	if rate, _, ok := offsets.average(); ok {
		row.AverageRate = ptr(rate)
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
