package katui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl/scram"
)

func TestSCRAMUsersAddRotateAndRevoke(t *testing.T) {
	const user, otherPassword = "visitor-fixture", "existing-sha256-fixture"
	const firstPassword, nextPassword = "new-sha512-fixture", "rotated-sha512-fixture"
	cluster, config, clientTLS := scramTLSTestCluster(t, kfake.Superuser("SCRAM-SHA-256", user, otherPassword))
	u, screen, _ := startClusterUI(t, nil, "-b", cluster.ListenAddrs()[0], "--client-config", config)
	key := func(k tcell.Key, r rune, mod tcell.ModMask) { clusterKey(t, screen, k, r, mod) }
	waitInput := func(label string) {
		t.Helper()
		waitKeyboardState(t, u, "could not focus "+label, func() bool {
			input, ok := u.app.GetFocus().(*tview.InputField)
			return ok && strings.HasPrefix(input.GetLabel(), label)
		})
	}
	setInput := func(text string) { u.post(func() { u.app.GetFocus().(*tview.InputField).SetText(text) }) }
	waitTable := func(rows int) {
		t.Helper()
		waitKeyboardState(t, u, "SCRAM browser did not show expected rows", func() bool {
			table, ok := u.app.GetFocus().(*tview.Table)
			return ok && u.workspace == scramWorkspace && u.modalDepth == 0 &&
				table.GetRowCount() == rows+1 && strings.TrimSpace(table.GetCell(0, 0).Text) == "Username"
		})
	}
	setPassword := func(value string) {
		key(tcell.KeyRune, 'p', tcell.ModAlt)
		waitInput("Password")
		setInput(value)
		key(tcell.KeyRune, 'c', tcell.ModAlt)
		waitInput("Repeat password")
		setInput(value)
	}
	selectSHA512 := func() {
		key(tcell.KeyHome, 0, 0)
		key(tcell.KeyRune, 'j', 0)
		waitKeyboardState(t, u, "SHA-512 row was not selected", func() bool {
			table, ok := u.app.GetFocus().(*tview.Table)
			if !ok || table.GetRowCount() != 3 {
				return false
			}
			row, _ := table.GetSelection()
			return row == 2 && strings.TrimSpace(table.GetCell(row, 1).Text) == "SCRAM-SHA-512"
		})
	}
	login := func(password string, sha512, want bool) {
		t.Helper()
		auth := scram.Auth{User: user, Pass: password}
		mechanism := auth.AsSha256Mechanism()
		if sha512 {
			mechanism = auth.AsSha512Mechanism()
		}
		client, err := kgo.NewClient(kgo.SeedBrokers(cluster.ListenAddrs()...), kgo.DialTLSConfig(clientTLS), kgo.SASL(mechanism), kgo.RequestRetries(0))
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		if err := client.Ping(ctx); (err == nil) != want {
			t.Fatalf("login with SHA-512=%t, expected success=%t: %v", sha512, want, err)
		}
	}

	key(tcell.KeyRune, '/', 0)
	key(tcell.KeyRune, '6', 0)
	waitKeyboardState(t, u, "6 opened Users while typing", func() bool {
		return u.modalDepth == 0 && u.search.HasFocus() && u.search.GetText() == "6"
	})
	key(tcell.KeyEscape, 0, 0)
	key(tcell.KeyRune, '6', 0)
	waitTable(2)
	key(tcell.KeyRune, '/', 0)
	waitInput("Filter")
	setInput(strings.ToUpper(user))
	key(tcell.KeyEnter, 0, 0)
	waitTable(1)

	key(tcell.KeyRune, 'n', 0)
	waitInput("Username")
	setInput(user)
	setPassword(firstPassword)
	key(tcell.KeyRune, 'r', tcell.ModAlt)
	waitInput("Exact username")
	key(tcell.KeyRune, 'a', tcell.ModAlt)
	key(tcell.KeyTab, 0, 0)
	waitKeyboardState(t, u, "add review did not show the mechanism without the password", func() bool {
		preview, ok := u.app.GetFocus().(*tview.TextView)
		if !ok || u.modalDepth != 2 {
			return false
		}
		text := preview.GetText(true)
		return strings.Contains(text, "SCRAM-SHA-512") && strings.Contains(text, user) &&
			strings.Contains(text, "can replace an existing password") && !strings.Contains(text, firstPassword)
	})
	login(firstPassword, true, false)
	key(tcell.KeyBacktab, 0, 0)
	waitInput("Exact username")
	setInput(user)
	key(tcell.KeyRune, 'a', tcell.ModAlt)
	waitTable(2)
	login(firstPassword, true, true)

	selectSHA512()
	key(tcell.KeyRune, 'e', 0)
	waitInput("Password")
	setPassword(nextPassword)
	key(tcell.KeyRune, 'r', tcell.ModAlt)
	waitInput("Exact username")
	setInput("different-user")
	key(tcell.KeyRune, 'a', tcell.ModAlt)
	waitInput("Exact username")
	login(firstPassword, true, true)
	setInput(user)
	key(tcell.KeyRune, 'a', tcell.ModAlt)
	waitTable(2)
	login(firstPassword, true, false)
	login(nextPassword, true, true)

	selectSHA512()
	key(tcell.KeyRune, 'd', 0)
	waitInput("Exact username")
	key(tcell.KeyEscape, 0, 0)
	waitTable(2)
	login(nextPassword, true, true)
	key(tcell.KeyRune, 'd', 0)
	waitInput("Exact username")
	setInput(user)
	key(tcell.KeyRune, 'a', tcell.ModAlt)
	waitTable(1)
	login(nextPassword, true, false)
	login(otherPassword, false, true)
}

func TestSCRAMUsersIgnoresMonitoringErrorsButWaitsForClusterSwitch(t *testing.T) {
	cluster, config := aclTestCluster(t)
	u, screen, _ := startClusterUI(t, nil, "-b", cluster.ListenAddrs()[0], "--client-config", config)
	u.post(func() {
		u.focus(u.table)
		u.monitorPaused = false
		u.errors[u.monitorRequest()] = "fixture monitor error"
		u.keys(tcell.NewEventKey(tcell.KeyRune, '6', 0))
		if u.workspace != scramWorkspace || u.modalDepth != 0 {
			t.Error("monitor error blocked the SCRAM Users shortcut")
		}
	})
	waitKeyboardState(t, u, "plaintext SCRAM listing did not load", func() bool {
		table, ok := u.app.GetFocus().(*tview.Table)
		return ok && u.workspace == scramWorkspace && u.modalDepth == 0 && table.GetRowCount() == 2
	})
	for _, key := range "ned" {
		clusterKey(t, screen, tcell.KeyRune, key, 0)
	}
	waitKeyboardState(t, u, "plaintext must offer Revoke but keep Add and Rotate disabled", func() bool {
		input, ok := u.app.GetFocus().(*tview.InputField)
		return ok && u.modalDepth == 1 && strings.HasPrefix(input.GetLabel(), "Exact username")
	})
	clusterKey(t, screen, tcell.KeyEscape, 0, 0)
	waitKeyboardState(t, u, "could not return to SCRAM Users after canceling the review", func() bool {
		return u.workspace == scramWorkspace && u.modalDepth == 0
	})
	u.post(func() {
		u.showClusters()
		if u.clusters == nil {
			t.Error("could not open the cluster picker")
			return
		}
		u.clusters.cancelAttempt = func() {}
		u.keys(tcell.NewEventKey(tcell.KeyRune, '6', 0))
		if u.workspace != clustersWorkspace || u.modalDepth != 0 {
			t.Error("opened SCRAM Users while switching clusters")
		}
		if u.clusters != nil {
			u.clusters.cancelAttempt = nil
		}
	})
}
