package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"
)

type TerminalInput struct {
	Kind    string `json:"kind"`
	Key     string `json:"key"`
	Text    string `json:"text"`
	Alt     bool   `json:"alt"`
	Ctrl    bool   `json:"ctrl"`
	Shift   bool   `json:"shift"`
	X       int    `json:"x"`
	Y       int    `json:"y"`
	Mouse   int    `json:"mouse"`
	Enabled bool   `json:"enabled"`
}

type TerminalRun struct {
	X         int    `json:"x"`
	Width     int    `json:"width"`
	Text      string `json:"text"`
	Fore      string `json:"fore,omitempty"`
	Back      string `json:"back,omitempty"`
	Bold      bool   `json:"bold,omitempty"`
	Underline bool   `json:"underline,omitempty"`
	Reverse   bool   `json:"reverse,omitempty"`
}

type TerminalChart struct {
	Topic     string       `json:"topic"`
	Group     string       `json:"group,omitempty"`
	Partition int32        `json:"partition"`
	History   []RateSample `json:"history,omitempty"`
}

type TerminalFrame struct {
	Chart     *TerminalChart  `json:"chart,omitempty"`
	Columns   int             `json:"columns"`
	Lines     [][]TerminalRun `json:"lines"`
	Cursor    *[2]int         `json:"cursor,omitempty"`
	Clipboard string          `json:"clipboard,omitempty"`
}

type terminalSession struct {
	input chan TerminalInput
	done  <-chan struct{}
}

func LoopbackAddress(address string) bool {
	host, _, err := net.SplitHostPort(address)
	return err == nil && loopbackHost(host)
}

func loopbackHost(host string) bool {
	return host == "localhost" || net.ParseIP(host).IsLoopback()
}

func localTerminal(w http.ResponseWriter, r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	if !LoopbackAddress(r.RemoteAddr) || !loopbackHost(requestHost(r.Host)) || (site != "" && site != "same-origin") ||
		r.Header.Get("Forwarded") != "" || r.Header.Get("X-Forwarded-For") != "" ||
		r.Header.Get("X-Forwarded-Host") != "" {
		http.Error(w, "the terminal client is available only via direct localhost connections", http.StatusForbidden)
		return false
	}
	return true
}

func terminalSize(columns, lines int) (int, int) {
	return min(max(columns, 38), 250), min(max(lines, 16), 80)
}

func (s *server) terminalEvents(w http.ResponseWriter, r *http.Request) {
	if !localTerminal(w, r) {
		return
	}
	query := r.URL.Query()
	id := query.Get("session")
	columns, colErr := strconv.Atoi(query.Get("columns"))
	lines, lineErr := strconv.Atoi(query.Get("lines"))
	if !validSession(id) || colErr != nil || lineErr != nil {
		http.Error(w, "invalid terminal session", http.StatusBadRequest)
		return
	}
	select {
	case s.streams <- struct{}{}:
		defer func() { <-s.streams }()
	default:
		http.Error(w, "too many open streams", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	session := &terminalSession{input: make(chan TerminalInput, 64), done: ctx.Done()}
	s.mu.Lock()
	if s.terminals[id] != nil {
		s.mu.Unlock()
		http.Error(w, "a terminal session is already open", http.StatusConflict)
		return
	}
	s.terminals[id] = session
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.terminals, id)
		s.mu.Unlock()
	}()
	columns, lines = terminalSize(columns, lines)
	frames := make(chan TerminalFrame, 1)
	result := make(chan error, 1)
	go func() {
		result <- s.backend.RunTerminal(ctx, s.features, columns, lines, session.input, func(frame TerminalFrame) {
			// Every frame is complete, so a slow tab can skip older frames.
			select {
			case <-frames:
			default:
			}
			frames <- frame
		})
	}()
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("X-Accel-Buffering", "no")
	control := http.NewResponseController(w)
	write := func(frame string) bool {
		_ = control.SetWriteDeadline(time.Now().Add(8 * time.Second))
		defer control.SetWriteDeadline(time.Time{})
		_, err := fmt.Fprint(w, frame)
		return err == nil && control.Flush() == nil
	}
	if !write(": terminal ready\n\n") {
		return
	}
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case frame := <-frames:
			encoded, err := json.Marshal(frame)
			if err != nil || !write("event: frame\ndata: "+string(encoded)+"\n\n") {
				return
			}
		case err := <-result:
			message := "Terminal closed"
			if err != nil {
				message = err.Error()
			}
			encoded, _ := json.Marshal(message)
			write("event: terminal-closed\ndata: " + string(encoded) + "\n\n")
			return
		case <-tick.C:
			if !write(": heartbeat\n\n") {
				return
			}
		}
	}
}

const maxTerminalTextBytes = 16 << 10

func (s *server) terminalInput(w http.ResponseWriter, r *http.Request) {
	if !localTerminal(w, r) {
		return
	}
	var req struct {
		Session string        `json:"session"`
		Event   TerminalInput `json:"event"`
	}
	// An escaped control character can take six bytes in the JSON envelope.
	if !decodeCommand(w, r, &req, 6*maxTerminalTextBytes+1024) {
		return
	}
	if len(req.Event.Text) > maxTerminalTextBytes {
		http.Error(w, "Paste rejected. The limit is 16 KiB of UTF-8 text.", http.StatusRequestEntityTooLarge)
		return
	}
	if !validSession(req.Session) || len(req.Event.Key) > 32 {
		http.Error(w, "invalid terminal input", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	active := s.terminals[req.Session]
	s.mu.Unlock()
	if active == nil {
		http.Error(w, "terminal is not running", http.StatusConflict)
		return
	}
	if req.Event.Kind == "resize" {
		req.Event.X, req.Event.Y = terminalSize(req.Event.X, req.Event.Y)
	}
	select {
	case active.input <- req.Event:
		w.WriteHeader(http.StatusNoContent)
	case <-active.done:
		http.Error(w, "terminal is not running", http.StatusConflict)
	default:
		http.Error(w, "terminal input queue is full", http.StatusTooManyRequests)
	}
}
