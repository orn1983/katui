package katui

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kfake"
)

func TestTopicVisibilityWithRestrictedPrincipal(t *testing.T) {
	const topic = "restricted-orders"
	cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.EnableACLs(), kfake.SeedTopics(1, topic))
	t.Cleanup(cluster.Close)
	brokers := cluster.ListenAddrs()[0]
	t.Run("topic list", func(t *testing.T) {
		u, _, _ := startClusterUI(t, nil, "-b", brokers)
		waitKeyboardState(t, u, "anonymous topic list did not explain the empty result", func() bool {
			return len(u.rows) == 0 && u.errors["metadata"] == "" &&
				strings.HasPrefix(u.status.GetText(true), "No topics visible. Check Topic Describe ACLs")
		})
	})
	t.Run("direct topic view", func(t *testing.T) {
		u, _, _ := startClusterUI(t, nil, "-b", brokers, "-t", topic)
		waitKeyboardState(t, u, "missing topic metadata was still shown as loading", func() bool {
			return u.current().kind == "topic" &&
				strings.HasPrefix(u.status.GetText(true), "Topic not visible. Check its name and Topic Describe ACL.")
		})
	})

	opts, err := arguments([]string{"-b", brokers, "--once", "-t", topic}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	b := &broker{options: opts}
	if err := b.open(); err != nil {
		t.Fatal(err)
	}
	defer b.close()
	_, err = b.once(t.Context())
	if !errors.Is(err, kerr.TopicAuthorizationFailed) || !strings.Contains(err.Error(), "Check the Topic Describe ACL") {
		t.Fatalf("expected a topic Describe ACL hint with the original Kafka error, got %v", err)
	}
}

func TestTopicVisibilityWithHiddenAndFilteredTopics(t *testing.T) {
	const topic = "__internal-orders"
	cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, topic))
	t.Cleanup(cluster.Close)
	u, screen, _ := startClusterUI(t, nil, "-b", cluster.ListenAddrs()[0])
	waitKeyboardState(t, u, "hidden topics did not explain the empty result", func() bool {
		return len(u.rows) == 0 && strings.HasPrefix(u.status.GetText(true), "Only internal topics are visible.")
	})
	clusterKey(t, screen, tcell.KeyRune, 'h', 0)
	waitKeyboardState(t, u, "show internal did not reveal the topic", func() bool {
		return len(u.rows) == 1 && u.rows[0].topic == topic
	})
	clusterKey(t, screen, tcell.KeyRune, '/', 0)
	clusterKey(t, screen, tcell.KeyRune, 'z', 0)
	waitKeyboardState(t, u, "unmatched search did not explain the empty result", func() bool {
		return len(u.rows) == 0 && strings.HasPrefix(u.status.GetText(true), "No visible topics match the filter.")
	})
}
