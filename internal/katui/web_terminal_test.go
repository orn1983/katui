package katui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/orn1983/katui/internal/webui"
	"github.com/twmb/franz-go/pkg/kfake"
)

func TestBrowserTerminalUsesNativeSearchAndHelp(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	cluster := kfake.MustCluster(kfake.SeedTopics(1, "orders", "shipments"))
	defer cluster.Close()
	b := &webBroker{broker: &broker{options: options{brokers: cluster.ListenAddrs(), timeout: 2 * time.Second}}}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	input := make(chan webui.TerminalInput, 8)
	frames := make(chan webui.TerminalFrame, 1)
	done := make(chan error, 1)
	go func() {
		done <- b.RunTerminal(ctx, webui.Features{}, 118, 27, input, func(frame webui.TerminalFrame) {
			select {
			case <-frames:
			default:
			}
			frames <- frame
		})
	}()
	see := func(predicate func(string, webui.TerminalFrame) bool) {
		t.Helper()
		for {
			select {
			case <-ctx.Done():
				t.Fatalf("native terminal did not reach requested state: %v", ctx.Err())
			case err := <-done:
				t.Fatalf("native terminal closed early: %v", err)
			case frame := <-frames:
				var text strings.Builder
				for _, line := range frame.Lines {
					for _, run := range line {
						text.WriteString(run.Text)
					}
					text.WriteByte('\n')
				}
				if predicate(text.String(), frame) {
					return
				}
			}
		}
	}
	see(func(text string, _ webui.TerminalFrame) bool {
		return strings.Contains(text, "orders") && strings.Contains(text, "shipments")
	})
	input <- webui.TerminalInput{Kind: "key", Key: "p"}
	see(func(text string, _ webui.TerminalFrame) bool {
		return strings.Contains(text, "Producing is disabled") && !strings.Contains(text, "Produce message")
	})
	input <- webui.TerminalInput{Kind: "key", Key: "n"}
	see(func(text string, _ webui.TerminalFrame) bool {
		return strings.Contains(text, "Administration is disabled") && !strings.Contains(text, "Create topic")
	})
	click := func(x, y int) {
		input <- webui.TerminalInput{Kind: "mouse", Mouse: 1, X: x, Y: y}
		input <- webui.TerminalInput{Kind: "mouse", X: x, Y: y}
	}
	click(12, 1)
	see(func(text string, _ webui.TerminalFrame) bool {
		return strings.Contains(text, " groups ") && strings.Contains(text, "Open group")
	})
	click(3, 1)
	see(func(text string, _ webui.TerminalFrame) bool {
		return strings.Contains(text, " topics ") && strings.Contains(text, "orders")
	})
	input <- webui.TerminalInput{Kind: "key", Key: "/"}
	see(func(_ string, frame webui.TerminalFrame) bool { return frame.Cursor != nil })
	input <- webui.TerminalInput{Kind: "text", Text: "or"}
	input <- webui.TerminalInput{Kind: "key", Key: "d"}
	input <- webui.TerminalInput{Kind: "key", Key: "Escape"}
	see(func(text string, frame webui.TerminalFrame) bool {
		return frame.Cursor == nil && strings.Contains(text, "ord") && !strings.Contains(text, "shipments")
	})
	input <- webui.TerminalInput{Kind: "key", Key: "p", Ctrl: true}
	see(func(text string, _ webui.TerminalFrame) bool {
		return strings.Contains(text, "Commands") && strings.Contains(text, "Keyboard shortcuts")
	})
	input <- webui.TerminalInput{Kind: "key", Key: "Escape"}
	see(func(text string, _ webui.TerminalFrame) bool {
		return !strings.Contains(text, "Keyboard shortcuts")
	})
	input <- webui.TerminalInput{Kind: "shortcuts"}
	input <- webui.TerminalInput{Kind: "key", Key: "2"}
	input <- webui.TerminalInput{Kind: "key", Key: "p", Ctrl: true}
	see(func(text string, _ webui.TerminalFrame) bool {
		return strings.Contains(text, "Keyboard shortcuts")
	})
	input <- webui.TerminalInput{Kind: "key", Key: "Escape"}
	see(func(text string, _ webui.TerminalFrame) bool {
		return strings.Contains(text, " topics ") && !strings.Contains(text, "Keyboard shortcuts")
	})
	input <- webui.TerminalInput{Kind: "key", Key: "Enter"}
	see(func(text string, _ webui.TerminalFrame) bool {
		return strings.Contains(text, " topic · orders ")
	})
	input <- webui.TerminalInput{Kind: "key", Key: "Enter"}
	see(func(_ string, frame webui.TerminalFrame) bool {
		return frame.Chart != nil && frame.Chart.Topic == "orders" && frame.Chart.Partition == 0 &&
			len(frame.Chart.History) > 0 && !frame.Chart.History[0].At.IsZero()
	})
	// Closing a browser tab must still stop the terminal with pastes queued.
	for range 3 {
		input <- webui.TerminalInput{Kind: "text", Text: strings.Repeat("ð", 6000)}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("closing the stream did not stop the terminal")
	}
}
