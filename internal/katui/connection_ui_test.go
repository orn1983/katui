package katui

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/twmb/franz-go/pkg/kfake"
)

func startClusterUI(t *testing.T, profiles map[string]connectionProfile, args ...string) (*ui, tcell.SimulationScreen, <-chan struct{}) {
	t.Helper()
	screen := tcell.NewSimulationScreen("UTF-8")
	u, done := startClusterUIWithScreen(t, profiles, screen, args...)
	return u, screen, done
}

func startClusterUIWithScreen(t *testing.T, profiles map[string]connectionProfile, screen tcell.Screen, args ...string) (*ui, <-chan struct{}) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := saveConnectionProfiles(profiles); err != nil {
		t.Fatal(err)
	}
	return startConfiguredClusterUI(t, screen, args...)
}

func startConfiguredClusterUI(t *testing.T, screen tcell.Screen, args ...string) (*ui, <-chan struct{}) {
	t.Helper()
	opts, err := arguments(append([]string{"--no-cache"}, args...), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	b, err := startupBroker(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.close)
	ctx, cancel := context.WithCancel(t.Context())
	u := newUI(ctx, b)
	done := make(chan struct{})
	var runErr error
	go func() {
		runErr = u.runOnScreen(screen, nil)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
			if runErr != nil {
				t.Error(runErr)
			}
			if u.nextBroker != nil {
				u.nextBroker.close()
			}
		case <-time.After(5 * time.Second):
			t.Error("cluster UI did not stop")
		}
	})
	select {
	case <-u.screenReady:
	case <-done:
		t.Fatalf("cluster UI exited before drawing: %v", runErr)
	case <-time.After(5 * time.Second):
		t.Fatal("cluster UI did not start")
	}
	return u, done
}

func clusterKey(t *testing.T, screen tcell.Screen, key tcell.Key, char rune, modifiers tcell.ModMask) {
	t.Helper()
	if err := screen.PostEvent(tcell.NewEventKey(key, char, modifiers)); err != nil {
		t.Fatal(err)
	}
}

func expectWorkspaceBar(t *testing.T, u *ui, screen tcell.Screen, text, selected string) {
	t.Helper()
	waitKeyboardState(t, u, "workspace bar moved or lost its highlight on "+selected, func() bool {
		for x, want := range text {
			r, _, _, _ := screen.GetContent(x, 1)
			if r != want {
				return false
			}
		}
		_, _, style, _ := screen.GetContent(strings.Index(text, selected), 1)
		_, bg, _ := style.Decompose()
		return bg == u.accent
	})
}

func waitClusterSelection(t *testing.T, u *ui, done <-chan struct{}, name, address string) {
	t.Helper()
	select {
	case <-done:
		if u.nextBroker == nil {
			t.Fatal("the app exited without choosing a cluster")
		}
		if u.nextBroker.profileName != name || u.nextBroker.cluster != address {
			t.Fatalf("selected %q at %q, want %q at %q", u.nextBroker.profileName, u.nextBroker.cluster, name, address)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shortcut did not connect")
	}
}

func TestClustersWorkspaceKeepsNavigationVisible(t *testing.T) {
	cluster := kfake.MustCluster(kfake.NumBrokers(1))
	t.Cleanup(cluster.Close)
	address := cluster.ListenAddrs()[0]
	u, screen, _ := startClusterUI(t, map[string]connectionProfile{
		"Saved cluster": {Brokers: []string{address}},
	}, "-b", address)

	check := func(verify func()) {
		t.Helper()
		if !u.post(verify) {
			t.Fatal("UI stopped during navigation")
		}
	}
	waitFor := func(workspace, modalDepth int) {
		t.Helper()
		var gotWorkspace, gotDepth int
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			check(func() { gotWorkspace, gotDepth = u.workspace, u.modalDepth })
			if gotWorkspace == workspace && gotDepth == modalDepth {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("got workspace %d with %d dialogs, want workspace %d with %d dialogs", gotWorkspace, gotDepth, workspace, modalDepth)
	}
	const tabs = "1 Topics  2 Consumer Groups  3 Messages  4 Clusters  5 ACLs  6 SCRAM Users"
	waitFor(0, 0)
	expectWorkspaceBar(t, u, screen, tabs, "Topics")
	for i, key := range "123" {
		clusterKey(t, screen, tcell.KeyRune, '4', 0)
		waitFor(clustersWorkspace, 0)
		check(func() {
			_, tabsY, _, tabsHeight := u.tabs.GetRect()
			_, pickerY, _, _ := u.clusters.root.GetRect()
			if pickerY < tabsY+tabsHeight {
				t.Error("cluster list overlaps the workspace bar")
			}
		})
		expectWorkspaceBar(t, u, screen, tabs, "Clusters")
		clusterKey(t, screen, tcell.KeyRune, key, 0)
		waitFor(i, 0)
		expectWorkspaceBar(t, u, screen, tabs, []string{"Topics", "Consumer Groups", "Messages"}[i])
		check(func() {
			if u.clusters != nil {
				t.Errorf("%c left the cluster list open", key)
			}
		})
	}
	clusterKey(t, screen, tcell.KeyRune, '4', 0)
	clusterKey(t, screen, tcell.KeyRune, 'e', 0)
	waitFor(clustersWorkspace, 1)
	expectWorkspaceBar(t, u, screen, tabs, "Clusters")
	clusterKey(t, screen, tcell.KeyEscape, 0, 0)
	waitFor(clustersWorkspace, 0)
	clusterKey(t, screen, tcell.KeyRune, '5', 0)
	waitFor(aclsWorkspace, 0)
	expectWorkspaceBar(t, u, screen, tabs, "ACLs")
	clusterKey(t, screen, tcell.KeyRune, '/', 0)
	clusterKey(t, screen, tcell.KeyRune, '6', 0)
	waitKeyboardState(t, u, "6 switched tabs while typing in the ACL filter", func() bool {
		filter, ok := u.app.GetFocus().(*tview.InputField)
		return u.workspace == aclsWorkspace && ok && filter.GetText() == "6"
	})
	clusterKey(t, screen, tcell.KeyEscape, 0, 0)
	clusterKey(t, screen, tcell.KeyRune, '6', 0)
	waitFor(scramWorkspace, 0)
	expectWorkspaceBar(t, u, screen, tabs, "SCRAM Users")
	clusterKey(t, screen, tcell.KeyRune, '4', 0)
	waitFor(clustersWorkspace, 0)
	clusterKey(t, screen, tcell.KeyEscape, 0, 0)
	waitFor(scramWorkspace, 0)
	expectWorkspaceBar(t, u, screen, tabs, "SCRAM Users")
	clusterKey(t, screen, tcell.KeyRune, '3', 0)
	waitFor(2, 0)
	expectWorkspaceBar(t, u, screen, tabs, "Messages")
}

func TestStartupOpensSoleSavedCluster(t *testing.T) {
	cluster := kfake.MustCluster(kfake.NumBrokers(2))
	t.Cleanup(cluster.Close)
	addresses := cluster.ListenAddrs()
	u, screen, _ := startClusterUI(t, map[string]connectionProfile{
		"Lab": {Brokers: addresses},
	})
	waitKeyboardState(t, u, "startup did not reach the saved cluster without a picker", func() bool {
		return u.b.profileName == "Lab" && u.modalDepth == 0 && u.workspace == 0 && !u.metadataAt.IsZero()
	})
	clusterKey(t, screen, tcell.KeyRune, '4', 0)
	waitKeyboardState(t, u, "4 did not open Clusters for a single saved profile", func() bool {
		list, ok := u.app.GetFocus().(*tview.List)
		return u.workspace == clustersWorkspace && ok && list.GetItemCount() == 1
	})
}

func TestLastClusterPicker(t *testing.T) {
	cluster := kfake.MustCluster(kfake.NumBrokers(1))
	t.Cleanup(cluster.Close)
	address := cluster.ListenAddrs()[0]
	u, _, _ := startClusterUI(t, map[string]connectionProfile{
		"Alpha": {Brokers: []string{"127.0.0.1:1"}},
		"Zeta":  {Brokers: []string{address}},
	}, "--cluster", "Zeta")
	waitKeyboardState(t, u, "successful connection was not remembered", func() bool {
		return !u.metadataAt.IsZero() && lastCluster().Last() == "Zeta"
	})
	original, err := os.ReadFile(connectionProfilesPath())
	if err != nil {
		t.Fatal(err)
	}
	// A new process should preselect the saved choice without dialing.
	screen := tcell.NewSimulationScreen("UTF-8")
	picker, done := startConfiguredClusterUI(t, screen)
	waitKeyboardState(t, picker, "last successful profile was not selected", func() bool {
		list, ok := picker.app.GetFocus().(*tview.List)
		return ok && picker.b.client == nil && list.GetCurrentItem() == 1
	})
	clusterKey(t, screen, tcell.KeyEnter, 0, 0)
	waitClusterSelection(t, picker, done, "Zeta", address)

	broken, _ := startConfiguredClusterUI(t, tcell.NewSimulationScreen("UTF-8"), "--cluster", "Alpha", "--timeout", "0.25")
	waitKeyboardState(t, broken, "explicit connection was not attempted", func() bool {
		return broken.b.profileName == "Alpha" && broken.errors["metadata"] != ""
	})
	if lastCluster().Last() != "Zeta" {
		t.Fatal("a failed connection replaced the default")
	}
	lastCluster().Remember("Removed")
	u.profileConnected()
	if lastCluster().Last() != "Removed" {
		t.Fatal("background polling reclaimed a newer choice")
	}
	fallback, _ := startConfiguredClusterUI(t, tcell.NewSimulationScreen("UTF-8"))
	waitKeyboardState(t, fallback, "missing preference should fall back to the first profile", func() bool {
		list, ok := fallback.app.GetFocus().(*tview.List)
		return ok && list.GetCurrentItem() == 0
	})
	if after, err := os.ReadFile(connectionProfilesPath()); err != nil || string(original) != string(after) {
		t.Fatal("remembering the last cluster modified the profile catalog")
	}
}

func TestSavedClusterQuickConnect(t *testing.T) {
	cluster := kfake.MustCluster(kfake.NumBrokers(1))
	defer cluster.Close()
	second := cluster.ListenAddrs()[0]
	const longName = "Zeta with an unusually long saved cluster profile"
	for _, cc := range []struct {
		name string
		key  tcell.Key
		char rune
	}{
		{"Enter", tcell.KeyEnter, 0},
		{"c", tcell.KeyRune, 'c'},
	} {
		t.Run(cc.name, func(t *testing.T) {
			u, screen, done := startClusterUI(t, map[string]connectionProfile{
				"Alpha":  {Brokers: []string{"first.example:9092", "backup.example:9092"}},
				"Beta":   {Brokers: []string{second}},
				longName: {Brokers: []string{"long.example:9092"}},
			})
			if !u.post(func() {
				if _, ok := u.app.GetFocus().(*tview.List); !ok {
					t.Error("startup did not focus the saved cluster list")
				}
				cells, width, height := screen.GetContents()
				headerRow, alphaRow, betaRow := -1, -1, -1
				for row := range height {
					var line strings.Builder
					for _, cell := range cells[row*width : (row+1)*width] {
						if len(cell.Runes) > 0 {
							line.WriteRune(cell.Runes[0])
						} else {
							line.WriteByte(' ')
						}
					}
					text := line.String()
					if strings.Contains(text, "Cluster  │  Brokers") {
						headerRow = row
					}
					if strings.Contains(text, "Alpha    │  first.example:9092, backup.example:9092") {
						alphaRow = row
					}
					if strings.Contains(text, "Beta     │  "+second) {
						betaRow = row
						nameX := utf8.RuneCountInString(text[:strings.Index(text, "Beta")])
						brokerX := utf8.RuneCountInString(text[:strings.Index(text, second)])
						nameColor, _, _ := cells[row*width+nameX].Style.Decompose()
						brokerColor, _, _ := cells[row*width+brokerX].Style.Decompose()
						if nameColor == brokerColor || brokerColor != tview.Styles.TertiaryTextColor {
							t.Error("the cluster name and its broker did not have distinct colors")
						}
					}
					x := strings.Index(text, "Connect Enter")
					if x >= 0 {
						if headerRow < 0 || alphaRow != headerRow+1 || betaRow != alphaRow+1 {
							t.Error("saved clusters did not show aligned brokers below the headers")
						}
						x = utf8.RuneCountInString(text[:x])
						labelColor, _, _ := cells[row*width+x].Style.Decompose()
						keyColor, keyBackground, _ := cells[row*width+x+len("Connect ")].Style.Decompose()
						if labelColor == keyColor || keyColor != tcell.GetColor(shortcutForeground) || keyBackground != tcell.GetColor(shortcutBackground) {
							t.Errorf("Connect text color %s and key colors %s on %s did not match the shortcut style", labelColor, keyColor, keyBackground)
						}
						return
					}
				}
				t.Error("the 80-column terminal did not show the Connect shortcut")
			}) {
				t.Fatal("startup did not render")
			}
			u.post(func() { screen.SetSize(140, 24) })
			waitKeyboardState(t, u, "brokers did not realign after widening the terminal", func() bool {
				list := u.app.GetFocus().(*tview.List)
				short, _ := list.GetItemText(0)
				long, _ := list.GetItemText(2)
				return strings.Index(short, "│") == len(longName)+2 && strings.Index(short, "│") == strings.Index(long, "│")
			})
			clusterKey(t, screen, tcell.KeyRune, 'e', 0)
			clusterKey(t, screen, tcell.KeyRune, 'n', tcell.ModAlt)
			waitKeyboardState(t, u, "e and Alt+N did not focus the saved profile name", func() bool {
				input, ok := u.app.GetFocus().(*tview.InputField)
				return ok && input.GetLabel() == buttonLabel("Profile name", "Alt+N") && input.GetText() == "Alpha"
			})
			clusterKey(t, screen, tcell.KeyEscape, 0, 0)
			clusterKey(t, screen, tcell.KeyDown, 0, 0)
			clusterKey(t, screen, cc.key, cc.char, 0)
			waitClusterSelection(t, u, done, "Beta", second)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			if err := u.nextBroker.client.Ping(ctx); err != nil {
				t.Fatalf("the selected profile did not reach its broker: %v", err)
			}
		})
	}
}

func TestConnectionEditorAltShortcutsWhileTyping(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const addr = "broker.example.test:9093"
	u, screen, done := startClusterUI(t, map[string]connectionProfile{
		"Public": {Brokers: []string{addr}, Security: &securityConfig{TLS: true}},
	})
	screenHas := func(labels ...string) bool {
		cells, _, _ := screen.GetContents()
		var line strings.Builder
		for _, cell := range cells {
			line.WriteString(string(cell.Runes))
		}
		for _, label := range labels {
			if !strings.Contains(line.String(), label) {
				return false
			}
		}
		return true
	}
	editingName := func() bool {
		input, ok := u.app.GetFocus().(*tview.InputField)
		return ok && input.GetLabel() == buttonLabel("Profile name", "Alt+N") && input.GetText() == "Publicc"
	}
	clusterKey(t, screen, tcell.KeyRune, '4', 0)
	clusterKey(t, screen, tcell.KeyRune, 'e', 0)
	clusterKey(t, screen, tcell.KeyRune, 'n', tcell.ModAlt)
	clusterKey(t, screen, tcell.KeyEnd, 0, 0)
	clusterKey(t, screen, tcell.KeyRune, 'c', 0)
	waitKeyboardState(t, u, "connection editor did not show Alt shortcuts while typing", func() bool {
		return editingName() && screenHas("Connect Alt+C", "Browse file Alt+B", "CA certificate Alt+T", "Client certificate Alt+E", "Client private key Alt+K")
	})
	for _, picker := range []struct {
		key   rune
		label string
		title string
	}{{'t', "CA certificate", "Choose CA certificate"}, {'e', "Client certificate", "Choose client certificate"}, {'k', "Client private key", "Choose client private key"}} {
		editingPath := func() bool {
			input, ok := u.app.GetFocus().(*tview.InputField)
			return ok && u.modalDepth == 1 && strings.HasPrefix(input.GetLabel(), picker.label)
		}
		clusterKey(t, screen, tcell.KeyRune, picker.key, tcell.ModAlt)
		waitKeyboardState(t, u, "could not focus "+picker.label, editingPath)
		clusterKey(t, screen, tcell.KeyRune, 'b', tcell.ModAlt)
		waitKeyboardState(t, u, "could not open "+picker.title+" with Alt+B", func() bool {
			_, ok := u.app.GetFocus().(*tview.Table)
			return ok && u.modalDepth == 2 && screenHas(picker.title)
		})
		clusterKey(t, screen, tcell.KeyEscape, 0, 0)
		waitKeyboardState(t, u, "picker did not return to the file field", editingPath)
	}
	clusterKey(t, screen, tcell.KeyRune, 'n', tcell.ModAlt)
	waitKeyboardState(t, u, "file browsing changed the edited profile name", editingName)
	clusterKey(t, screen, tcell.KeyRune, 'c', tcell.ModAlt)
	waitClusterSelection(t, u, done, "Publicc", addr)
}

func TestConnectionEditorSavesTLSVerificationOverrideForOneProfile(t *testing.T) {
	cluster, config, _ := scramTLSTestCluster(t)
	security, err := loadSecurityConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	security.CAFile, security.CAFileOnly = "", false
	addr := cluster.ListenAddrs()[0]
	u, screen, done := startClusterUI(t, map[string]connectionProfile{
		"Lab":   {Brokers: []string{addr}, Security: security},
		"Other": {Brokers: []string{addr}, Security: security},
	})
	clusterKey(t, screen, tcell.KeyRune, 'e', 0)
	clusterKey(t, screen, tcell.KeyRune, 'f', tcell.ModAlt)
	clusterKey(t, screen, tcell.KeyRune, 'c', tcell.ModAlt)
	waitClusterSelection(t, u, done, "Lab", addr)
	if !u.nextBroker.skipsTLSVerification() {
		t.Fatal("Alt+F did not enable skip verification while editing the broker")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := u.nextBroker.client.Ping(ctx); err != nil {
		t.Fatalf("the selected SASL + TLS profile could not reach the self-signed broker: %v", err)
	}
	profiles, err := loadConnectionProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if !profiles["Lab"].Security.InsecureSkipVerify || profiles["Other"].Security.InsecureSkipVerify {
		t.Fatal("skip verification was not saved exclusively for the edited profile")
	}
	reopened, pickerScreen, selected := startClusterUI(t, profiles)
	waitKeyboardState(t, reopened, "saved override did not show its indicator in the cluster picker", func() bool {
		list, ok := reopened.app.GetFocus().(*tview.List)
		if !ok {
			return false
		}
		label, _ := list.GetItemText(0)
		return strings.Contains(label, "TLS verification off")
	})
	clusterKey(t, pickerScreen, tcell.KeyEnter, 0, 0)
	waitClusterSelection(t, reopened, selected, "Lab", addr)
	if !reopened.nextBroker.skipsTLSVerification() {
		t.Fatal("quick connect did not reuse the saved override")
	}
}

func TestSavedClusterPromptsOnlyForSessionPassword(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		manual bool
	}{
		{name: "sole profile at startup"},
		{name: "named at startup", args: []string{"--cluster", "Ask"}},
		{name: "choose with c", manual: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			security := &securityConfig{}
			security.SASL.Mechanism = "SCRAM-SHA-256"
			security.SASL.Username = "editor"
			const addr = "example.net:9093"
			profiles := map[string]connectionProfile{
				"Ask": {Brokers: []string{addr}, Security: security, PromptPassword: true},
			}
			depth := 1
			if tc.manual {
				profiles["Other"] = connectionProfile{Brokers: []string{"other.example.test:9093"}}
				depth = 2
			}
			u, screen, done := startClusterUI(t, profiles, tc.args...)
			path := connectionProfilesPath()
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if tc.manual {
				clusterKey(t, screen, tcell.KeyRune, 'c', 0)
			}
			waitKeyboardState(t, u, "quick connect did not show just the missing password prompt", func() bool {
				focus, ok := u.app.GetFocus().(*tview.InputField)
				return ok && focus.GetLabel() == "Password " && focus.GetText() == "" && u.modalDepth == depth
			})
			const password = "acme"
			for _, char := range password {
				clusterKey(t, screen, tcell.KeyRune, char, 0)
			}
			if len(tc.args) != 0 {
				clusterKey(t, screen, tcell.KeyEnter, 0, 0)
			} else {
				clusterKey(t, screen, tcell.KeyRune, 'c', tcell.ModAlt)
			}
			waitClusterSelection(t, u, done, "Ask", addr)
			if u.nextBroker.security == nil || u.nextBroker.security.SASL.Password != password {
				t.Fatal("session password did not reach the Kafka client")
			}
			after, err := os.ReadFile(path)
			if err != nil || string(before) != string(after) {
				t.Fatal("quick connect changed the saved profile")
			}
		})
	}
}

func TestImportPropertiesIntoConnectionForm(t *testing.T) {
	const secret = "fixture-import-password"
	const addr = "review.example.test:9093"
	for _, tc := range []struct {
		name, properties string
		secure           bool
	}{
		{"secure", "bootstrap.servers=" + addr + "\nsecurity.protocol=SASL_SSL\nsasl.mechanism=PLAIN\nsasl.jaas.config=org.apache.kafka.common.security.plain.PlainLoginModule required username=\"parcel\" password=\"" + secret + "\";\n", true},
		{"plain", "security.protocol=PLAINTEXT\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("HOME", dir)
			properties := tc.properties
			var ca string
			if tc.secure {
				ca, _ = writePropertiesTestCA(t, dir)
				properties += "ssl.truststore.type=PEM\nssl.truststore.location=" + ca + "\n"
			}
			if err := os.WriteFile(filepath.Join(dir, "client.properties"), []byte(properties), 0600); err != nil {
				t.Fatal(err)
			}
			old := &securityConfig{TLS: true}
			old.SASL.Mechanism, old.SASL.Username, old.SASL.Password = "SCRAM-SHA-256", "before", "prior-fixture"
			u, screen, done := startClusterUI(t, map[string]connectionProfile{
				"Edit": {Brokers: []string{"old.example.test:9092"}, ClientConfig: "outdated.json", Security: old},
			})
			original, err := os.ReadFile(connectionProfilesPath())
			if err != nil {
				t.Fatal(err)
			}
			clusterKey(t, screen, tcell.KeyRune, 'e', 0)
			clusterKey(t, screen, tcell.KeyRune, 'j', tcell.ModAlt)
			waitKeyboardState(t, u, "Alt+J did not focus the client config field", func() bool {
				input, ok := u.app.GetFocus().(*tview.InputField)
				return ok && input.GetLabel() == buttonLabel("Client config JSON", "Alt+J")
			})
			clusterKey(t, screen, tcell.KeyRune, 'b', tcell.ModAlt)
			waitKeyboardState(t, u, "Alt+B did not open the client config file picker", func() bool {
				_, ok := u.app.GetFocus().(*tview.Table)
				return ok && u.modalDepth == 3
			})
			clusterKey(t, screen, tcell.KeyEscape, 0, 0)
			clusterKey(t, screen, tcell.KeyRune, 'i', tcell.ModAlt)
			waitKeyboardState(t, u, "Import file picker did not list client.properties", func() bool {
				table, ok := u.app.GetFocus().(*tview.Table)
				if !ok {
					return false
				}
				for row := 1; row < table.GetRowCount(); row++ {
					if strings.Contains(table.GetCell(row, 0).Text, "client.properties") {
						table.Select(row, 0)
						return true
					}
				}
				return false
			})
			clusterKey(t, screen, tcell.KeyEnter, 0, 0)
			expectedBrokers := "old.example.test:9092"
			if tc.secure {
				expectedBrokers = addr
			}
			waitKeyboardState(t, u, "import did not return to the broker field for review", func() bool {
				input, ok := u.app.GetFocus().(*tview.InputField)
				return ok && input.GetLabel() == buttonLabel("Brokers", "Alt+A") && input.GetText() == expectedBrokers
			})
			afterImport, err := os.ReadFile(connectionProfilesPath())
			if err != nil || string(afterImport) != string(original) {
				t.Fatal("import changed saved profiles before Connect")
			}
			clusterKey(t, screen, tcell.KeyRune, 'c', tcell.ModAlt)
			waitClusterSelection(t, u, done, "Edit", expectedBrokers)
			conn := u.nextBroker
			saved, err := loadConnectionProfiles()
			if err != nil {
				t.Fatal(err)
			}
			profile := saved["Edit"]
			if conn.config != "" || profile.ClientConfig != "" {
				t.Fatal("import retained the previous config path")
			}
			if tc.secure {
				if conn.security == nil {
					t.Fatal("imported security settings are missing")
				}
				auth := conn.security.SASL
				if !conn.security.TLS || auth.Mechanism != "PLAIN" || auth.Username != "parcel" || auth.Password != secret {
					t.Fatalf("TLS=%t mechanism=%s username matches=%t password matches=%t", conn.security.TLS, auth.Mechanism, auth.Username == "parcel", auth.Password == secret)
				}
				if profile.Security == nil || profile.Security.SASL.Password != "" || !profile.PromptPassword {
					t.Fatal("saved credentials did not revert to a session-only password")
				}
				if conn.security.CAFile != ca || !conn.security.CAFileOnly || profile.Security.CAFile != ca || !profile.Security.CAFileOnly {
					t.Fatal("imported PEM-only trust was lost when connecting or saving")
				}
			} else if conn.security != nil || profile.Security != nil || profile.PromptPassword {
				t.Fatal("plaintext import retained previous credentials")
			}
		})
	}
}
