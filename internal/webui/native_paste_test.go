package webui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTerminalPasteLimitAppliesToDecodedUTF8(t *testing.T) {
	const id = "12345678901234567890123456789012"
	session := &terminalSession{input: make(chan TerminalInput, 2)}
	s := &server{terminals: map[string]*terminalSession{id: session}}
	post := func(value string) int {
		t.Helper()
		body, err := json.Marshal(map[string]any{"session": id, "event": TerminalInput{Kind: "text", Text: value}})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "http://localhost/native/input", bytes.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		w := httptest.NewRecorder()
		s.terminalInput(w, r)
		return w.Code
	}
	// Escaped characters can take more space in JSON than in the actual paste.
	text := strings.Repeat("<", maxTerminalTextBytes-3) + "\nð"
	if code := post(text); code != http.StatusNoContent || len(session.input) != 1 || (<-session.input).Text != text {
		t.Fatalf("valid paste did not arrive intact (HTTP %d)", code)
	}
	if code := post(text + "a"); code != http.StatusRequestEntityTooLarge || len(session.input) != 0 {
		t.Fatalf("oversize paste must be rejected before insertion (HTTP %d)", code)
	}
}
