package katui

import (
	"context"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"golang.org/x/term"
)

// tview clears and repaints the screen for each key. Compose that repaint in
// memory so temporary blanks never dirty otherwise unchanged terminal cells.
// The UI event loop owns the frame. Input, cursor and terminal modes are
// handled by the underlying screen.
type frameScreen struct {
	tcell.Screen
	frame     tcell.CellBuffer
	initErr   error
	finish    sync.Once
	interrupt context.CancelFunc
}

func (u *ui) runOnScreen(terminal tcell.Screen, tty *os.File) error {
	s := &frameScreen{Screen: terminal}
	ctx := u.ctx
	var saved *term.State
	var finished chan struct{}
	if tty != nil {
		var err error
		saved, err = term.GetState(int(tty.Fd()))
		if err != nil {
			return fmt.Errorf("save terminal state: %w", err)
		}
		ctx, s.interrupt = context.WithCancel(ctx)
		u.ctx = ctx
		defer s.interrupt()
		finished = make(chan struct{})
		defer close(finished)
	}
	// SetScreen initializes the screen immediately but discards the error.
	u.app.SetScreen(s)
	if s.initErr != nil {
		return s.initErr
	}
	defer s.Fini() // Also restore the terminal if setup fails before app.Run.
	if tty != nil {
		fd := int(tty.Fd())
		if err := enableTerminalInterrupt(fd); err != nil {
			return fmt.Errorf("enable terminal interrupt: %w", err)
		}
		go watchTerminalInterrupt(ctx, finished, s.Fini, func() { _ = term.Restore(fd, saved) }, os.Exit)
	}
	err := u.run()
	if tty != nil && ctx.Err() != nil {
		return errInterrupted
	}
	return err
}

// Let the event loop close normally first. If the UI is stuck, restore the
// terminal without calling Application.Stop, which can wait for the UI lock.
func watchTerminalInterrupt(ctx context.Context, finished <-chan struct{}, finalizeScreen, restoreTTY func(), exit func(int)) {
	select {
	case <-finished:
		return
	case <-ctx.Done():
	}
	select {
	case <-finished:
		return
	case <-time.After(750 * time.Millisecond):
	}
	restored := make(chan struct{})
	go func() {
		finalizeScreen()
		close(restored)
	}()
	select {
	case <-finished:
		return
	case <-restored:
	case <-time.After(250 * time.Millisecond):
		restoreTTY()
	}
	exit(130)
}

func (s *frameScreen) PollEvent() tcell.Event {
	event := s.Screen.PollEvent()
	if key, ok := event.(*tcell.EventKey); ok && key.Key() == tcell.KeyCtrlC && s.interrupt != nil {
		s.interrupt()
	}
	return event
}

func (s *frameScreen) Init() error {
	s.initErr = s.Screen.Init()
	if s.initErr == nil {
		s.frame.Resize(s.Screen.Size())
	}
	return s.initErr
}

func (s *frameScreen) Fini() { s.finish.Do(s.Screen.Fini) }

func (s *frameScreen) Clear() { s.Fill(' ', tcell.StyleDefault) }

func (s *frameScreen) Fill(ch rune, style tcell.Style) {
	s.frame.Resize(s.Screen.Size())
	s.frame.Fill(ch, style)
}

func (s *frameScreen) SetSize(w, h int) {
	s.Screen.SetSize(w, h)
	s.frame.Resize(s.Screen.Size())
}

func (s *frameScreen) SetCell(x, y int, style tcell.Style, ch ...rune) {
	if len(ch) == 0 {
		s.SetContent(x, y, ' ', nil, style)
	} else {
		s.SetContent(x, y, ch[0], ch[1:], style)
	}
}

func (s *frameScreen) SetContent(x, y int, ch rune, combining []rune, style tcell.Style) {
	s.frame.SetContent(x, y, ch, combining, style)
}

func (s *frameScreen) GetContent(x, y int) (rune, []rune, tcell.Style, int) {
	return s.frame.GetContent(x, y)
}

func (s *frameScreen) flush() {
	w, h := s.frame.Size()
	for y := range h {
		for x := range w {
			ch, combining, style, _ := s.frame.GetContent(x, y)
			prev, prevCombining, prevStyle, _ := s.Screen.GetContent(x, y)
			if ch != prev || style != prevStyle || !slices.Equal(combining, prevCombining) {
				s.Screen.SetContent(x, y, ch, combining, style)
			}
		}
	}
}

func (s *frameScreen) Show() {
	s.flush()
	s.Screen.Show()
}

func (s *frameScreen) Sync() {
	s.flush()
	s.Screen.Sync()
}
