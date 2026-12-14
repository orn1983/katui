package katui

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/orn1983/katui/internal/sampling"
	"github.com/orn1983/katui/internal/webui"
)

// A terminal session owns its broker and runs the same event loop as katui.
func (b *webBroker) RunTerminal(ctx context.Context, features webui.Features, columns, lines int, input <-chan webui.TerminalInput, publish func(webui.TerminalFrame)) error {
	o := b.options
	o.interval = sampling.Interval
	o.sizeInterval = sampling.Disk
	o.inspector = defaultPath("XDG_CONFIG_HOME", ".config", "inspectors.json")
	connection := &broker{options: o}
	if err := connection.open(); err != nil {
		return err
	}
	shortcutsOff := false
	for ctx.Err() == nil {
		connection.disableProduce = !features.Produce
		connection.disableAdmin = !features.Admin
		connection.requireProduceReview = true
		ui := newUI(ctx, connection)
		ui.store = b.store.session()
		ui.webShortcutsOff.Store(shortcutsOff)
		ui.webPasteEvent = tcell.NewEventKey(tcell.KeyF63, 0, tcell.ModNone)
		ui.webPastes = make(chan string, 1)
		ui.graphicalCharts = true
		screen := &terminalScreen{
			SimulationScreen: tcell.NewSimulationScreen("UTF-8"),
			columns:          columns, lines: lines, ready: make(chan struct{}), publish: publish,
			chart: ui.terminalChart,
		}
		inputCtx, stop := context.WithCancel(ctx)
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			screen.accept(inputCtx, input, ui)
		}()
		err := ui.runOnScreen(screen, nil)
		stop()
		<-finished
		connection.close()
		if errors.Is(err, errInterrupted) {
			err = nil
		}
		if err != nil || ui.nextBroker == nil {
			return err
		}
		shortcutsOff = ui.webShortcutsOff.Load()
		connection = ui.nextBroker
		columns, lines = screen.columns, screen.lines
	}
	connection.close()
	return nil
}

func (u *ui) terminalChart() *webui.TerminalChart {
	loc := u.current()
	if loc.kind != "topic-detail" && loc.kind != "group-detail" {
		return nil
	}
	m := u.metrics[observationKey{group: loc.group, partKey: partKey{loc.topic, loc.partition}}]
	return &webui.TerminalChart{Topic: loc.topic, Group: loc.group, Partition: loc.partition, History: webRateHistory(m)}
}

type terminalScreen struct {
	tcell.SimulationScreen
	columns, lines int
	ready          chan struct{}
	publish        func(webui.TerminalFrame)
	chart          func() *webui.TerminalChart
	last           webui.TerminalFrame
}

func (s *terminalScreen) Init() error {
	if err := s.SimulationScreen.Init(); err != nil {
		return err
	}
	s.SetSize(s.columns, s.lines)
	close(s.ready)
	return nil
}

func terminalColor(color tcell.Color) string {
	if !color.Valid() {
		return ""
	}
	r, g, b := color.RGB()
	if r < 0 {
		return ""
	}
	return fmt.Sprintf("#%02x%02x%02x", r, g, b)
}

func (s *terminalScreen) Show() {
	s.SimulationScreen.Show()
	frame := webui.TerminalFrame{Columns: s.columns, Lines: make([][]webui.TerminalRun, s.lines)}
	if s.chart != nil {
		frame.Chart = s.chart()
	}
	colors := make(map[tcell.Color]string)
	cssColor := func(color tcell.Color) string {
		if value, found := colors[color]; found {
			return value
		}
		value := terminalColor(color)
		colors[color] = value
		return value
	}
	for y := range s.lines {
		var line []webui.TerminalRun
		var group strings.Builder
		var lastStyle tcell.Style
		for x := 0; x < s.columns; {
			char, extra, style, width := s.GetContent(x, y)
			width = max(1, min(width, s.columns-x))
			// Keep wide characters in their own run. The browser uses the
			// position and width calculated by the terminal for the next run.
			ascii := width == 1 && len(extra) == 0 && char < 128
			if len(line) == 0 || lastStyle != style || !ascii || group.Len() != line[len(line)-1].Width {
				if group.Len() > 0 {
					line[len(line)-1].Text = group.String()
					group.Reset()
				}
				fore, back, attr := style.Decompose()
				line = append(line, webui.TerminalRun{X: x, Fore: cssColor(fore), Back: cssColor(back),
					Bold: attr&tcell.AttrBold != 0, Underline: attr&tcell.AttrUnderline != 0, Reverse: attr&tcell.AttrReverse != 0})
				lastStyle = style
			}
			if char == 0 {
				char = ' '
			}
			group.WriteRune(char)
			for _, r := range extra {
				group.WriteRune(r)
			}
			line[len(line)-1].Width += width
			x += width
		}
		if len(line) > 0 {
			line[len(line)-1].Text = group.String()
		}
		frame.Lines[y] = line
	}
	if x, y, visible := s.GetCursor(); visible {
		frame.Cursor = &[2]int{x, y}
	}
	if data := s.GetClipboardData(); len(data) <= 128<<10 {
		frame.Clipboard = string(data)
	}
	if !reflect.DeepEqual(frame, s.last) {
		s.last = frame
		s.publish(frame)
	}
}

func (s *terminalScreen) Sync() {
	s.SimulationScreen.Sync()
	s.Show()
}

var terminalKeys = map[string]tcell.Key{
	"ArrowUp": tcell.KeyUp, "ArrowDown": tcell.KeyDown, "ArrowLeft": tcell.KeyLeft, "ArrowRight": tcell.KeyRight,
	"PageUp": tcell.KeyPgUp, "PageDown": tcell.KeyPgDn, "Home": tcell.KeyHome, "End": tcell.KeyEnd,
	"Enter": tcell.KeyEnter, "Escape": tcell.KeyEscape, "Tab": tcell.KeyTab, "Backspace": tcell.KeyBackspace2,
	"Delete": tcell.KeyDelete, "Insert": tcell.KeyInsert,
}

func browserKey(input webui.TerminalInput) *tcell.EventKey {
	var mods tcell.ModMask
	if input.Alt {
		mods |= tcell.ModAlt
	}
	if input.Ctrl {
		mods |= tcell.ModCtrl
	}
	if input.Shift {
		mods |= tcell.ModShift
	}
	key, recognized := terminalKeys[input.Key]
	if !recognized && strings.HasPrefix(input.Key, "F") {
		index, err := strconv.Atoi(input.Key[1:])
		if err == nil && index >= 1 && index <= 64 {
			key, recognized = tcell.KeyF1+tcell.Key(index-1), true
		}
	}
	if key == tcell.KeyTab && input.Shift {
		key = tcell.KeyBacktab
	}
	r, size := utf8.DecodeRuneInString(input.Key)
	if !recognized {
		if size == 0 || size != len(input.Key) {
			return nil
		}
		key = tcell.KeyRune
		if input.Ctrl && !input.Alt {
			lower := r | 32
			if lower >= 'a' && lower <= 'z' {
				key = tcell.KeyCtrlA + tcell.Key(lower-'a')
				r = 0
			}
		}
	} else {
		r = 0
	}
	return tcell.NewEventKey(key, r, mods)
}

func (s *terminalScreen) accept(ctx context.Context, input <-chan webui.TerminalInput, ui *ui) {
	select {
	case <-ctx.Done():
		return
	case <-s.ready:
	}
	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-input:
			if !ok {
				return
			}
			switch event.Kind {
			case "shortcuts":
				ui.webShortcutsOff.Store(!event.Enabled)
			case "key":
				if key := browserKey(event); key != nil {
					s.PostEventWait(key)
				}
			case "text":
				// Queue a whole paste alongside regular key events. A disconnect
				// cannot strand tview in paste mode or swallow the shutdown event.
				if event.Text == "" {
					continue
				}
				select {
				case ui.webPastes <- event.Text:
					s.PostEventWait(ui.webPasteEvent)
				case <-ctx.Done():
					return
				}
			case "mouse":
				var button tcell.ButtonMask
				switch event.Mouse {
				case 1:
					button = tcell.Button1
				case 2:
					button = tcell.WheelUp
				case 3:
					button = tcell.WheelDown
				}
				if event.X >= 0 && event.Y >= 0 {
					var modifiers tcell.ModMask
					if event.Shift {
						modifiers = tcell.ModShift
					}
					s.PostEventWait(tcell.NewEventMouse(event.X, event.Y, button, modifiers))
				}
			case "resize":
				ui.post(func() {
					if s.columns == event.X && s.lines == event.Y {
						return
					}
					s.SetSize(event.X, event.Y)
					s.columns, s.lines = event.X, event.Y
					_ = s.PostEvent(tcell.NewEventResize(event.X, event.Y))
				})
			}
		}
	}
}
