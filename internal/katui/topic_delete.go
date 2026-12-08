package katui

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kmsg"
)

const deleteCheckInterval = 2 * time.Second

func (b *broker) topicDeleted(ctx context.Context, name, clusterID string, topicID kadm.TopicID) (bool, error) {
	req := kmsg.NewPtrMetadataRequest()
	req.Topics = []kmsg.MetadataRequestTopic{{Topic: &name}}
	// A confirmation query must bypass the cache and never auto-create a topic.
	req.AllowAutoTopicCreation = false
	md, err := req.RequestWith(ctx, b.client)
	if err != nil {
		return false, err
	}
	if md.ClusterID == nil || *md.ClusterID != clusterID {
		return false, errors.New("cluster identity changed")
	}
	for _, topic := range md.Topics {
		if topic.Topic == nil || *topic.Topic != name {
			continue
		}
		switch err := kerr.ErrorForCode(topic.ErrorCode); err {
		case kerr.UnknownTopicOrPartition, kerr.UnknownTopicID:
			return true, nil
		case nil:
			if topic.TopicID == ([16]byte{}) {
				return false, errors.New("Kafka did not provide a topic ID")
			}
			return topic.TopicID != [16]byte(topicID), nil
		default:
			return false, err
		}
	}
	return false, errors.New("Kafka omitted the topic from its response")
}

func (u *ui) trackTopicDeletion(plan adminPlan, review *dialog) {
	name, id := plan.target, plan.topics[plan.target].id
	u.pendingTopicDeletes[name] = id
	go func() {
		started := time.Now()
		showProgress := true
		var retry time.Duration
		for {
			ctx, cancel := context.WithTimeout(u.ctx, u.b.timeout)
			gone, err := u.b.topicDeleted(ctx, name, plan.cluster, id)
			cancel()
			if gone {
				u.post(func() {
					u.confirmTopicDeletion(name, id)
					outcome := "Deleted topic " + name + "."
					review.say(outcome)
					u.say(outcome)
				})
				return
			}
			delay := deleteCheckInterval
			if err == nil {
				retry = 0
			} else {
				retry = retryDelay(deleteCheckInterval, retry)
				delay = retry
			}
			if showProgress && !u.post(func() {
				showProgress = !review.closed
				elapsed := time.Since(started).Round(time.Second)
				status := fmt.Sprintf("Waiting for Kafka to remove %s (%s). Esc to go back while Katui checks.", name, elapsed)
				if err != nil {
					status = fmt.Sprintf("Could not confirm deletion of %s (%s). Katui will retry. %s", name, elapsed, err)
				}
				review.say(status)
			}) {
				return
			}
			select {
			case <-u.shuttingDown:
				return
			case <-u.ctx.Done():
				return
			case <-time.After(delay):
			}
		}
	}()
}

func (u *ui) confirmTopicDeletion(name string, id kadm.TopicID) {
	delete(u.pendingTopicDeletes, name)
	// Brokers may briefly disagree. Remember the confirmed ID so older replies
	// cannot bring it back, while allowing a different topic with the same name.
	u.deletedTopicIDs[id] = struct{}{}
	if current, exists := u.metadata[name]; !exists || current.ID == id {
		u.eraseTopic(name)
	}
	u.invalidateMonitor()
	if u.modalDepth == 0 && u.workspace == 0 {
		u.refreshView()
		u.poll()
	}
}

func (u *ui) reconcileTopicDeletions(topics kadm.TopicDetails) {
	for name, topic := range topics {
		_, gone := u.deletedTopicIDs[topic.ID]
		// The client can retain an error-only entry for a topic previously
		// requested by name. It has no topic to display or identify.
		missing := topic.ID == (kadm.TopicID{}) &&
			(errors.Is(topic.Err, kerr.UnknownTopicOrPartition) || errors.Is(topic.Err, kerr.UnknownTopicID))
		if gone || missing {
			delete(topics, name)
		}
	}
	for name, id := range u.pendingTopicDeletes {
		// The explicit check establishes whether the original topic is gone.
		// Keep its last row if this broker omits it from a catalog response.
		if _, listed := topics[name]; !listed {
			if old, known := u.metadata[name]; known && old.ID == id {
				topics[name] = old
			}
		}
	}
}
