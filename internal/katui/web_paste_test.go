package katui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/orn1983/katui/internal/webui"
	"github.com/rivo/tview"
)

func TestBrowserTerminalPasteIsAtomicAndCancelable(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	u := newUI(ctx, &broker{})
	u.webPasteEvent = tcell.NewEventKey(tcell.KeyF63, 0, tcell.ModNone)
	u.webPastes = make(chan string, 1)
	field := tview.NewTextArea()
	u.pages.AddPage("editor", field, true, true)
	u.app.SetRoot(u.pages, true).SetFocus(field)
	s := &terminalScreen{SimulationScreen: tcell.NewSimulationScreen("UTF-8"), columns: 100, lines: 25, ready: make(chan struct{})}
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	defer s.Fini()
	input := make(chan webui.TerminalInput)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.accept(ctx, input, u)
	}()
	text := strings.Repeat("á", 6000) + "\n\t🙂"
	paste := func() {
		t.Helper()
		select {
		case input <- webui.TerminalInput{Kind: "text", Text: text}:
		case <-ctx.Done():
			t.Fatal("terminal input did not accept a paste")
		}
	}
	paste()
	if event := s.PollEvent(); event != u.webPasteEvent {
		t.Fatalf("expected a single paste event, got %T", event)
	}
	u.keys(u.webPasteEvent)
	if field.GetText() != text {
		t.Fatal("paste changed the original multiline UTF-8 text")
	}
	// Disconnect while a second paste is waiting for the UI to drain the first.
	paste()
	paste()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("terminal input stayed blocked after disconnect")
	}
	if field.GetText() != text {
		t.Fatal("a pending paste partially changed the draft")
	}
}
