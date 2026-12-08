package katui

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kmsg"
)

func TestCreateTopicWithBrokerDefaults(t *testing.T) {
	const topic = "create-with-defaults"
	cluster := kfake.MustCluster(kfake.NumBrokers(1))
	t.Cleanup(cluster.Close)
	var writes atomic.Int32
	cluster.ControlKey(int16(kmsg.CreateTopics), func(req kmsg.Request) (kmsg.Response, error, bool) {
		cluster.KeepControl()
		if request := req.(*kmsg.CreateTopicsRequest); !request.ValidateOnly {
			writes.Add(1)
		}
		return nil, nil, false
	})
	u, screen, _ := startClusterUI(t, nil, "-b", cluster.ListenAddrs()[0])
	key := func(k tcell.Key, r rune, mod tcell.ModMask) { clusterKey(t, screen, k, r, mod) }
	key(tcell.KeyRune, 'n', 0)
	waitKeyboardState(t, u, "new topic did not focus its name", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		if !ok || !strings.HasPrefix(field.GetLabel(), "Name") {
			return false
		}
		field.SetText(topic)
		return true
	})
	key(tcell.KeyRune, 'r', tcell.ModAlt)
	waitKeyboardState(t, u, "review did not show the defaults", func() bool {
		view, ok := u.app.GetFocus().(*tview.TextView)
		return ok && u.modalDepth == 2 && strings.Contains(view.GetText(false), "Settings use broker defaults.")
	})
	if writes.Load() != 0 || cluster.TopicInfo(topic) != nil {
		t.Fatal("review wrote to Kafka")
	}
	key(tcell.KeyRune, 'a', tcell.ModAlt)
	key(tcell.KeyRune, 'a', tcell.ModAlt)
	waitKeyboardState(t, u, "acknowledged create did not return to Topics", func() bool {
		return u.modalDepth == 0 && u.current().kind == "topics" && strings.Contains(u.message, "Created topic "+topic)
	})
	info := cluster.TopicInfo(topic)
	if info == nil || writes.Load() != 1 || info.NumReplicas != 1 || len(info.Configs) != 0 ||
		cluster.PartitionInfo(topic, 0) == nil || cluster.PartitionInfo(topic, 1) != nil {
		t.Fatalf("expected one create with one partition, one replica and no overrides, got %+v", info)
	}
}

func TestTopicOperationSelectionAndReview(t *testing.T) {
	const topic = "audit-events"
	cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, topic))
	t.Cleanup(cluster.Close)
	u, screen, _ := startClusterUI(t, nil, "-b", cluster.ListenAddrs()[0])
	u.post(func() { u.topicForm(topic, opConfig) })
	key := func(k tcell.Key) { clusterKey(t, screen, k, 0, 0) }
	hasLine := func(words ...string) bool {
		cells, width, height := screen.GetContents()
		for y := range height {
			var line strings.Builder
			for _, cell := range cells[y*width : (y+1)*width] {
				if len(cell.Runes) == 0 {
					line.WriteByte(' ')
				} else {
					line.WriteRune(cell.Runes[0])
				}
			}
			found := true
			for _, word := range words {
				found = found && strings.Contains(line.String(), word)
			}
			if found {
				return true
			}
		}
		return false
	}
	lineWith := func(words ...string) {
		t.Helper()
		waitKeyboardState(t, u, "screen missing line with "+strings.Join(words, ", "), func() bool {
			return hasLine(words...)
		})
	}
	cursor := func(want int) {
		t.Helper()
		waitKeyboardState(t, u, "wrong operation highlighted", func() bool {
			list, ok := u.app.GetFocus().(*tview.List)
			if !ok || list.GetCurrentItem() != want {
				return false
			}
			x, y, _, _ := list.GetInnerRect()
			_, _, selected, _ := screen.GetContent(x, y+want)
			_, _, other, _ := screen.GetContent(x, y+1-want)
			_, _, selectedAttrs := selected.Decompose()
			_, _, otherAttrs := other.Decompose()
			return selectedAttrs&^otherAttrs != 0 // Still distinguishable without colors.
		})
	}

	lineWith(opConfig, topic)
	lineWith("Stage", "Alt+S", "Unstage", "Alt+U")
	key(tcell.KeyEnter)
	key(tcell.KeyDown)
	cursor(1)
	lineWith(opConfig, topic) // Navigating the list hasn't changed the active operation.
	lineWith(opDeleteTopic, "permanent")
	key(tcell.KeyEscape)
	key(tcell.KeyEnter)
	cursor(0) // Canceling a deletion must discard the pending highlight.
	key(tcell.KeyDown)
	key(tcell.KeyEnter)
	lineWith(opDeleteTopic, topic)
	lineWith("permanently removes its records")
	waitKeyboardState(t, u, "delete form shows configuration inputs or staging controls", func() bool {
		return !hasLine("Setting key") && !hasLine("Setting value") &&
			!hasLine("Stage") && !hasLine("Alt+S") && !hasLine("Alt+D") && !hasLine("Alt+U")
	})
	lineWith("Review", "Alt+R", "Cancel", "Esc")

	// Hold the delete validation while the user switches back to Configure.
	validating, proceed := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(proceed) })
	defer resume()
	cluster.ControlKey(int16(kmsg.ApiVersions), func(req kmsg.Request) (kmsg.Response, error, bool) {
		if req.(*kmsg.ApiVersionsRequest).ClientSoftwareName == "katui" {
			cluster.DropControl()
			close(validating)
			<-proceed
		}
		return nil, nil, false
	})
	clusterKey(t, screen, tcell.KeyRune, 'r', tcell.ModAlt)
	select {
	case <-validating:
	case <-time.After(3 * time.Second):
		t.Fatal("delete review did not reach broker validation")
	}
	key(tcell.KeyEnter)
	key(tcell.KeyUp)
	key(tcell.KeyEnter)
	lineWith(opConfig, topic)
	lineWith("Stage", "Alt+S", "Unstage", "Alt+U")
	resume()
	lineWith("Choose Review again") // A stale response must not open a deletion review.

	key(tcell.KeyEnter)
	key(tcell.KeyDown)
	key(tcell.KeyEnter)
	clusterKey(t, screen, tcell.KeyRune, 'r', tcell.ModAlt)
	lineWith("Review · ", opDeleteTopic)
	lineWith(opDeleteTopic, "Alt+A")
	clusterKey(t, screen, tcell.KeyRune, 'a', tcell.ModAlt)
	waitKeyboardState(t, u, "empty confirmation should keep the review open", func() bool {
		field, ok := u.app.GetFocus().(*tview.InputField)
		return ok && strings.TrimSpace(field.GetLabel()) == "Topic name" && field.GetText() == ""
	})
	key(tcell.KeyEscape)
	waitKeyboardState(t, u, "review did not close", func() bool { return u.modalDepth == 0 })
	if cluster.TopicInfo(topic) == nil {
		t.Fatal("reviewing or canceling an operation deleted the topic")
	}
}
