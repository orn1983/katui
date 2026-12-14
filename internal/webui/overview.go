package webui

import (
	"math/big"
	"strconv"
	"time"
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

type topicConsumers struct {
	Groups   int  `json:"groups"`
	Assigned int  `json:"assigned"`
	Stored   bool `json:"stored"`
}

// Count each active group once per topic and each assigned partition once
// across groups. Stored offsets also identify topics with no current owners.
func summarizeConsumers(groups []string, details map[string]Detail) (map[string]topicConsumers, bool) {
	result := make(map[string]topicConsumers)
	assigned := make(map[string]map[int32]bool)
	var incomplete bool
	for _, name := range groups {
		detail := details[name]
		if groupUnavailable(detail) {
			incomplete = true
		}
		seen := make(map[string]bool)
		for _, p := range detail.Partitions {
			if p.Owner == "" && p.Commit == "" {
				incomplete = true
				continue
			}
			counts := result[p.Topic]
			counts.Stored = counts.Stored || p.Commit != ""
			if p.Owner != "" {
				if !seen[p.Topic] {
					counts.Groups++
					seen[p.Topic] = true
				}
				if assigned[p.Topic] == nil {
					assigned[p.Topic] = make(map[int32]bool)
				}
				assigned[p.Topic][p.ID] = true
				counts.Assigned = len(assigned[p.Topic])
			}
			result[p.Topic] = counts
		}
	}
	return result, incomplete
}
