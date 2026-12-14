package webui

import (
	"math/big"
	"strconv"
	"time"

	"github.com/orn1983/katui/internal/sampling"
)

type groupSummary struct {
	Lag           string    `json:"lag,omitempty"`
	LagPartial    bool      `json:"lag_partial,omitempty"`
	Rate          *float64  `json:"rate,omitempty"`
	RatePartial   bool      `json:"rate_partial,omitempty"`
	ActiveMin     string    `json:"active_min,omitempty"`
	ActiveMax     string    `json:"active_max,omitempty"`
	ActivePartial bool      `json:"active_partial,omitempty"`
	IdleMin       string    `json:"idle_min,omitempty"`
	IdleMax       string    `json:"idle_max,omitempty"`
	IdlePartial   bool      `json:"idle_partial,omitempty"`
	At            time.Time `json:"sampled_at,omitzero"`
	Incomplete    bool      `json:"incomplete,omitempty"`
}

type lagRange struct {
	low, high      int64
	known, partial bool
}

func (r lagRange) bounds() (string, string) {
	if !r.known {
		return "", ""
	}
	return strconv.FormatInt(r.low, 10), strconv.FormatInt(r.high, 10)
}

// A missing detail in the snapshot map is a zero value. An empty Kafka
// group still has a sample timestamp even when it owns no partitions.
func groupUnavailable(d Detail) bool {
	return d.Error != "" || (d.At.IsZero() && d.Partitions == nil)
}

func summarizeGroup(detail Detail) groupSummary {
	// Kafka offsets fit in int64, but the sum across partitions may not.
	var lag, value big.Int
	var active, idle lagRange
	var rate float64
	var knownRate int
	for _, p := range detail.Partitions {
		bucket := &idle
		if p.Owner != "" {
			bucket = &active
		}
		if detail.Error != "" || p.Error != "" {
			bucket.partial = true
		}
		n, err := strconv.ParseInt(p.Lag, 10, 64)
		if err != nil || n < 0 {
			bucket.partial = true
		} else {
			lag.Add(&lag, value.SetInt64(n))
			if !bucket.known || n < bucket.low {
				bucket.low = n
			}
			if !bucket.known || n > bucket.high {
				bucket.high = n
			}
			bucket.known = true
		}
		if p.Rate != nil {
			rate += *p.Rate
			knownRate++
		}
	}
	result := groupSummary{
		At: detail.At, Incomplete: groupUnavailable(detail) || active.partial || idle.partial,
		ActivePartial: active.partial, IdlePartial: idle.partial,
	}
	result.ActiveMin, result.ActiveMax = active.bounds()
	result.IdleMin, result.IdleMax = idle.bounds()
	if active.known || idle.known {
		result.Lag = lag.String()
		result.LagPartial = result.Incomplete
	}
	if knownRate != 0 {
		result.Rate = &rate
		result.RatePartial = detail.Error != "" || knownRate != len(detail.Partitions)
	}
	return result
}

func summarizeConsumers(groups []string, details map[string]Detail) (map[string]sampling.TopicConsumers, map[string][]string, bool) {
	counter := sampling.NewConsumerCounter()
	byTopic := make(map[string][]string)
	var incomplete bool
	for _, name := range groups {
		detail := details[name]
		if groupUnavailable(detail) {
			incomplete = true
		}
		counter.StartGroup()
		for _, p := range detail.Partitions {
			if p.Owner == "" && p.Commit == "" {
				incomplete = true
				continue
			}
			counter.Add(p.Topic, p.ID, p.Owner, p.Commit != "")
			// Process one group at a time, so only its first partition on
			// each topic needs to contribute a name.
			names := byTopic[p.Topic]
			if len(names) == 0 || names[len(names)-1] != name {
				byTopic[p.Topic] = append(names, name)
			}
		}
	}
	return counter.Topics, byTopic, incomplete
}
