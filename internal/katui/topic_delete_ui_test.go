package katui

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
)

func TestTopicDeletionTracksKafkaConfirmation(t *testing.T) {
	for _, goBack := range []bool{false, true} {
		name := "wait in review"
		if goBack {
			name = "go back to Topics"
		}
		t.Run(name, func(t *testing.T) {
			const target, other = "delete-me", "keep-me"
			cluster := kfake.MustCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, target, other))
			t.Cleanup(cluster.Close)
			id := cluster.TopicInfo(target).TopicID
			var accepted atomic.Bool
			// Acknowledge the UI's request and leave the topic visible in metadata.
			// The test removes it later to simulate the broker completing deletion.
			cluster.ControlKey(int16(kmsg.DeleteTopics), func(req kmsg.Request) (kmsg.Response, error, bool) {
				request := req.(*kmsg.DeleteTopicsRequest)
				if len(request.Topics) != 1 || request.Topics[0].TopicID != id {
					t.Error("delete request did not target exactly the reviewed topic ID")
				}
				resp := req.ResponseKind().(*kmsg.DeleteTopicsResponse)
				resp.Topics = []kmsg.DeleteTopicsResponseTopic{{TopicID: id, Topic: kmsg.StringPtr(target)}}
				accepted.Store(true)
				return resp, nil, true
			})
			checked := make(chan struct{}, 1)
			cluster.ControlKey(int16(kmsg.Metadata), func(req kmsg.Request) (kmsg.Response, error, bool) {
				cluster.KeepControl()
				request := req.(*kmsg.MetadataRequest)
				if accepted.Load() && len(request.Topics) == 1 && request.Topics[0].Topic != nil && *request.Topics[0].Topic == target {
					if request.AllowAutoTopicCreation {
						t.Error("deletion confirmation allowed auto topic creation")
					}
					select {
					case checked <- struct{}{}:
					default:
					}
				}
				return nil, nil, false
			})
			u, screen, _ := startClusterUI(t, nil, "-b", cluster.ListenAddrs()[0])
			waitKeyboardState(t, u, "topics list did not load", func() bool {
				return len(u.rows) == 2 && u.selected().topic == target
			})
			key := func(k tcell.Key, r rune, mod tcell.ModMask) { clusterKey(t, screen, k, r, mod) }
			key(tcell.KeyRune, 'd', 0)
			key(tcell.KeyRune, 'r', tcell.ModAlt)
			waitKeyboardState(t, u, "delete review did not prompt for the topic name", func() bool {
				field, ok := u.app.GetFocus().(*tview.InputField)
				if !ok || strings.TrimSpace(field.GetLabel()) != "Topic name" {
					return false
				}
				field.SetText(target)
				return true
			})
			key(tcell.KeyRune, 'a', tcell.ModAlt)
			waitKeyboardState(t, u, "accepted topic deletion is not pending", func() bool {
				return u.modalDepth == 1 && u.pendingTopicDeletes[target] == kadm.TopicID(id) &&
					strings.Contains(u.message, "Kafka accepted deletion")
			})
			select {
			case <-checked:
			case <-time.After(3 * time.Second):
				t.Fatal("deletion confirmation did not poll Kafka while the dialog was open")
			}
			if goBack {
				key(tcell.KeyEscape, 0, 0)
				waitKeyboardState(t, u, "pending delete did not retain a red row", func() bool {
					return u.modalDepth == 0 && len(u.rows) == 2 &&
						u.rows[0].topic == target && u.rows[0].alertColor == tcell.ColorRed &&
						strings.Contains(strings.Join(u.rows[0].cells, " "), "Deleting")
				})
			}
			client, err := kgo.NewClient(kgo.SeedBrokers(cluster.ListenAddrs()...))
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			if _, err := kadm.NewClient(client).DeleteTopic(t.Context(), target); err != nil {
				t.Fatal(err)
			}
			waitKeyboardState(t, u, "confirmed deletion did not clear the pending marker and remove the topic", func() bool {
				_, pending := u.pendingTopicDeletes[target]
				_, exists := u.metadata[target]
				return !pending && !exists && u.metadata[other].Topic == other && u.message == "Deleted topic "+target+"."
			})
			if !goBack {
				waitKeyboardState(t, u, "open review did not show deletion completion", func() bool {
					cells, _, _ := screen.GetContents()
					var text strings.Builder
					for _, cell := range cells {
						text.WriteString(string(cell.Runes))
					}
					return u.modalDepth == 1 && strings.Count(text.String(), "Deleted topic "+target+".") >= 2
				})
				key(tcell.KeyEscape, 0, 0)
			}
			var browserState string
			defer func() {
				if t.Failed() && browserState != "" {
					t.Log(browserState)
				}
			}()
			waitKeyboardState(t, u, "Topics did not reflect the confirmed deletion", func() bool {
				var rows []string
				for _, r := range u.rows {
					md := u.metadata[r.topic]
					rows = append(rows, fmt.Sprintf("%s (%s, %v)", r.topic, md.ID, md.Err))
				}
				browserState = fmt.Sprintf("dialogs=%d view=%s rows=%v", u.modalDepth, u.current().kind, rows)
				return u.modalDepth == 0 && len(u.rows) == 1 && u.rows[0].topic == other
			})
		})
	}
}

func TestTopicDeletionReconcilesByID(t *testing.T) {
	u := newUI(t.Context(), &broker{options: options{noCache: true}})
	old := kadm.TopicDetail{Topic: "events", ID: kadm.TopicID{1}}
	recreated := kadm.TopicDetail{Topic: old.Topic, ID: kadm.TopicID{2}}
	u.metadata = kadm.TopicDetails{old.Topic: old}
	u.pendingTopicDeletes[old.Topic] = old.ID

	unknown := kadm.TopicDetail{Topic: old.Topic, Err: kerr.UnknownTopicOrPartition}
	missing := kadm.TopicDetails{old.Topic: unknown}
	u.reconcileTopicDeletions(missing)
	if missing[old.Topic].ID != old.ID {
		t.Fatal("a catalog response hid the topic before confirmation")
	}
	u.metadata[old.Topic] = recreated
	u.confirmTopicDeletion(old.Topic, old.ID)
	if u.metadata[old.Topic].ID != recreated.ID {
		t.Fatal("confirming deletion removed the recreated topic")
	}
	stale := kadm.TopicDetails{old.Topic: old}
	u.reconcileTopicDeletions(stale)
	if _, exists := stale[old.Topic]; exists {
		t.Fatal("stale catalog data resurrected the confirmed topic")
	}
	stale[old.Topic] = unknown
	u.reconcileTopicDeletions(stale)
	if _, exists := stale[old.Topic]; exists {
		t.Fatal("an error-only cached entry resurrected the confirmed topic")
	}
	current := kadm.TopicDetails{recreated.Topic: recreated}
	u.reconcileTopicDeletions(current)
	if current[recreated.Topic].ID != recreated.ID {
		t.Fatal("a newly created topic inherited the old deletion marker")
	}
}
