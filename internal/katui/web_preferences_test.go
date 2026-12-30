package katui

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/orn1983/katui/internal/webui"
)

func TestShareInspectorSettingsAcrossClients(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	opts, err := arguments([]string{"-b", "two:9092,one:9092"}, os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	web := &webBroker{broker: &broker{options: options{inspector: inspectorPath()}}}
	if err := web.setBrokers("one:9092,two:9092"); err != nil {
		t.Fatal(err)
	}
	const topic = "test.flows"
	u := ui{prefs: loadPreferences(opts.inspector, opts.cluster), sessionProfiles: map[string]profile{}}
	u.sessionProfiles[topic] = u.profile(topic)
	send := func(cmd webui.InspectorCommand, schema webui.Schema) webui.InspectorSettings {
		t.Helper()
		cmd.Topic = topic
		result, err := web.InspectorPreferences(t.Context(), cmd, schema)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	uploaded, err := web.LoadSchema(t.Context(), "flow.proto", map[string][]byte{
		"flow.proto": []byte(`syntax="proto3"; package demo; message Flow { bytes ip = 1; } message Extra {}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	schemaCmd := webui.InspectorCommand{Action: "schema", InspectOptions: webui.InspectOptions{
		Mode: "proto-tree", Fallback: "demo.Flow", Framing: "raw",
	}}
	send(schemaCmd, uploaded)
	send(webui.InspectorCommand{Action: "field", Key: "demo.Flow#1", ID: "ip", Suggested: "ip"}, nil)
	send(webui.InspectorCommand{Action: "colors", JSONColorsOff: true}, nil)
	send(webui.InspectorCommand{Action: "tree_wrap", TreeWrap: ptr(true)}, nil)
	send(webui.InspectorCommand{Action: "autoload_large", AutoloadLarge: true}, nil)
	u.reloadInspectorPreferences()
	if !u.profile(topic).AutoloadLarge || u.profile("other.topic").AutoloadLarge {
		t.Fatal("autoload should apply only to the saved topic")
	}
	updated := u.profile(topic)
	updated.AutoloadLarge = false
	u.updateProfile(topic, updated, "autoload_large")
	if send(webui.InspectorCommand{Action: "get"}, nil).AutoloadLarge {
		t.Fatal("web missed the terminal's autoload change")
	}
	if !u.treeWrap {
		t.Fatal("terminal missed the web wrap setting")
	}
	if err := u.prefs.saveTreeWrap(false); err != nil {
		t.Fatal(err)
	}
	if wrap := send(webui.InspectorCommand{Action: "get"}, nil).TreeWrap; wrap == nil || *wrap {
		t.Fatal("web missed the explicit wrap-off preference")
	}
	prof := u.profile(topic)
	if prof.Mode != "proto-tree" || prof.FieldFormats["demo.Flow#1"] != "ip" || !u.jsonColorsOff || prof.Protobuf == nil {
		t.Fatalf("TUI did not receive saved settings: %+v", prof)
	}
	compiled, err := u.getSchema(t.Context(), prof)
	if err != nil || !slices.Contains(compiled.names, "demo.Flow") {
		t.Fatalf("TUI could not open browser schema: %v", err)
	}
	for mode, terminal := range map[string]string{"auto": "auto", "json": "pretty", "xml": "xml", "xml-tree": "xml-tree"} {
		send(webui.InspectorCommand{Action: "mode", InspectOptions: webui.InspectOptions{Mode: mode}}, nil)
		u.reloadInspectorPreferences()
		got := send(webui.InspectorCommand{Action: "get"}, nil)
		if u.profile(topic).Mode != terminal || got.Mode != mode || got.Schema == nil {
			t.Fatalf("mode %s did not round-trip with schema: %s, %+v", mode, u.profile(topic).Mode, got)
		}
	}
	// Browser-only migration adds missing choices without overwriting an existing one.
	imported := send(webui.InspectorCommand{Action: "import", InspectOptions: webui.InspectOptions{
		FieldFormats: map[string]string{"demo.Flow#1": "hex", "@uuid": "uuid"},
	}}, nil)
	if !maps.Equal(imported.FieldFormats, map[string]string{"demo.Flow#1": "ip", "@uuid": "uuid"}) {
		t.Fatalf("migrated rules: %v", imported.FieldFormats)
	}
	prof.Mode = "proto-pretty"
	u.updateProfile(topic, prof, "mode")
	// A fallback edit from an older tab must not replace the selected view.
	schemaCmd.Action, schemaCmd.Fallback = "fallback", "demo.Extra"
	send(schemaCmd, uploaded)
	read := webui.InspectorCommand{Action: "get"}
	got := send(read, nil)
	if got.Mode != "proto" || !got.JSONColorsOff || !got.Remembered || got.Schema == nil ||
		got.Schema.Fallback != "demo.Extra" || !maps.Equal(got.FieldFormats, imported.FieldFormats) {
		t.Fatalf("web did not receive TUI settings: %+v", got)
	}

	// Preserve original local files and include directories. No absolute path
	// or schema contents belong in the HTTP response.
	source := filepath.Join(t.TempDir(), "local.proto")
	if err := os.WriteFile(source, []byte(`syntax="proto3"; message Local {} message Other {}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := &protoProfile{Path: source, Include: []string{t.TempDir()}, Message: "Local", Framing: "raw"}
	if err := u.prefs.edit(topic, func(v *profile) { v.Protobuf = cfg; v.Mode = "" }); err != nil {
		t.Fatal(err)
	}
	got = send(read, nil)
	raw, err := json.Marshal(got)
	if err != nil || got.Mode != "proto-tree" || got.Schema == nil || got.Schema.Root != "local.proto" ||
		strings.Contains(string(raw), filepath.Dir(source)) || strings.Contains(string(raw), cfg.Include[0]) {
		t.Fatalf("invalid response: %s, %v", raw, err)
	}
	schemaCmd.Fallback = "Other"
	send(schemaCmd, got.Schema.Compiled)
	v := loadPreferences(opts.inspector, opts.cluster).saved(topic)
	if v.Protobuf.Path != source || !slices.Equal(v.Protobuf.Include, cfg.Include) || v.Protobuf.Message != "Other" {
		t.Fatalf("lost source: %+v", v.Protobuf)
	}
	send(webui.InspectorCommand{Action: "forget"}, nil)
	got = send(read, nil)
	if got.Schema != nil || !got.SkipSchemaImport || got.Mode != "" || !maps.Equal(got.FieldFormats, imported.FieldFormats) {
		t.Fatalf("forget damaged unrelated preferences or allowed browser restore: %+v", got)
	}
	schemaCmd.Topic, schemaCmd.Action, schemaCmd.Migration, schemaCmd.Fallback = topic, "schema", true, "demo.Flow"
	if _, err := web.InspectorPreferences(t.Context(), schemaCmd, uploaded); err == nil {
		t.Fatal("stale migration restored a forgotten schema")
	}
}

func TestCSVSettingsAndTemporaryFormats(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inspectors.json")
	web := &webBroker{broker: &broker{options: options{cluster: "cluster", inspector: path}}}
	const topic = "orders"
	options := webui.InspectOptions{Mode: "pivot", Columns: []string{"Item", "Count"}, Delimiter: "^", Header: true}
	for _, action := range []string{"mode", "delimiter", "header", "columns"} {
		if _, err := web.InspectorPreferences(t.Context(), webui.InspectorCommand{Topic: topic, Action: action, InspectOptions: options}, nil); err != nil {
			t.Fatal(err)
		}
	}
	u := ui{prefs: loadPreferences(path, "cluster"), sessionProfiles: map[string]profile{}}
	v := u.profile(topic)
	if v.Mode != "csv-pivot" || !v.Header || v.Delimiter != "^" || !slices.Equal(v.Columns, options.Columns) {
		t.Fatalf("TUI CSV prefs: %+v", v)
	}
	v.formatOverrides = map[string]string{"demo.Flow#1": "ip", "@uuid": ""}
	u.sessionProfiles[topic] = v
	other := loadPreferences(path, "cluster")
	if err := other.edit(topic, func(v *profile) {
		v.Delimiter = ";"
		v.FieldFormats = map[string]string{"demo.Flow#1": "hex", "@uuid": "uuid", "demo.Other#1": "mac"}
	}); err != nil {
		t.Fatal(err)
	}
	u.reloadInspectorPreferences()
	if got := u.profile(topic); got.Delimiter != ";" || !maps.Equal(got.FieldFormats, map[string]string{"demo.Flow#1": "ip", "demo.Other#1": "mac"}) {
		t.Fatalf("temporary choices lost: %+v", got)
	}
	got, err := web.InspectorPreferences(t.Context(), webui.InspectorCommand{Action: "get", Topic: topic}, nil)
	if err != nil || got.Mode != "pivot" || got.FieldFormats["demo.Flow#1"] != "hex" {
		t.Fatalf("read %v %v", got, err)
	}
	result, err := web.Inspect(t.Context(), []byte("a;b\nfirst;2"), webui.InspectOptions{Mode: got.Mode, Header: got.Header, Delimiter: got.Delimiter, Columns: got.Columns})
	if err != nil || len(result.Rows) != 2 || !slices.Equal(result.Rows[0], []string{"Item", "first"}) {
		t.Fatalf("CSV %v %v", result, err)
	}
}

func TestInspectorEditsPreserveConcurrentChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inspectors.json")
	var wg sync.WaitGroup
	for i := 1; i <= 12; i++ {
		wg.Go(func() {
			web := webBroker{broker: &broker{options: options{cluster: "cluster", inspector: path}}}
			_, err := web.InspectorPreferences(t.Context(), webui.InspectorCommand{Action: "field", Topic: "records", Key: fmt.Sprintf("Event#%d", i), ID: "hex"}, nil)
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := len(loadPreferences(path, "cluster").saved("records").FieldFormats); n != 12 {
		t.Fatalf("got %d formats", n)
	}
	if len(loadPreferences(path, "other").saved("records").FieldFormats) > 0 {
		t.Fatal("other cluster inherited formats")
	}
}

func TestInvalidInspectorEditsDoNotAffectSavedConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inspectors.json")
	web := webBroker{broker: &broker{options: options{cluster: "cluster", inspector: path}}}
	for _, cmd := range []webui.InspectorCommand{
		{Action: "mode", InspectOptions: webui.InspectOptions{Mode: "invalid"}},
		{Action: "delimiter", InspectOptions: webui.InspectOptions{Delimiter: "many"}},
		{Action: "columns", InspectOptions: webui.InspectOptions{Columns: []string{"a\nb"}}},
		{Action: "field", Key: "demo.Flow#1", ID: "not-a-format"},
		{Action: "field", Key: "../../file", ID: "ip"},
		{Action: "field", Key: "demo.Flow#1", ID: "hex", Suggested: "ip", Matching: true},
		{Action: "schema"},
		{Action: "import", InspectOptions: webui.InspectOptions{FieldFormats: map[string]string{"@invalid": "invalid"}}},
	} {
		cmd.Topic = "records"
		if _, err := web.InspectorPreferences(t.Context(), cmd, nil); err == nil {
			t.Errorf("accepted %+v", cmd)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("created settings after invalid requests")
	}
}
