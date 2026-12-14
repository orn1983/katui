package sampling

// TopicConsumers counts active groups and distinct assigned partitions.
// Stored also covers committed offsets with no current assignment.
type TopicConsumers struct {
	Groups   int  `json:"groups"`
	Assigned int  `json:"assigned"`
	Stored   bool `json:"stored"`
}

// ConsumerCounter aggregates one snapshot, one group at a time.
type ConsumerCounter struct {
	Topics   map[string]TopicConsumers
	seen     map[string]bool
	assigned map[string]map[int32]bool
}

func NewConsumerCounter() *ConsumerCounter {
	return &ConsumerCounter{
		Topics:   make(map[string]TopicConsumers),
		seen:     make(map[string]bool),
		assigned: make(map[string]map[int32]bool),
	}
}

// StartGroup resets the topics seen in this group. Partition assignments
// stay deduplicated across the entire snapshot.
func (c *ConsumerCounter) StartGroup() {
	clear(c.seen)
}

func (c *ConsumerCounter) Add(topic string, partition int32, owner string, stored bool) {
	counts := c.Topics[topic]
	counts.Stored = counts.Stored || stored
	if owner != "" {
		if !c.seen[topic] {
			counts.Groups++
			c.seen[topic] = true
		}
		if c.assigned[topic] == nil {
			c.assigned[topic] = make(map[int32]bool)
		}
		c.assigned[topic][partition] = true
		counts.Assigned = len(c.assigned[topic])
	}
	c.Topics[topic] = counts
}
