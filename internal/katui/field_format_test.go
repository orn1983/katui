package katui

import (
	"encoding/base64"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orn1983/katui/internal/fieldformat"
	"github.com/orn1983/katui/internal/webui"
)

func TestWebFieldIdentityAndOriginalValues(t *testing.T) {
	schema, wire := protoTreeFixture(t, `syntax = "proto3"; package demo;
		import "google/protobuf/wrappers.proto";
		message Peer { bytes src_ip = 1; }
		message Event {
			bytes src_ip = 1; string tag = 2; repeated bytes addresses = 3;
			map<string,bytes> entries = 4; Peer peer = 5;
			google.protobuf.BytesValue wrapped_ip = 6;
		}`, `{"srcIp":"wAACBw==","tag":"wAACBw==","addresses":["wAACBw==","/w=="],
			"entries":{"odd = key":"wAACBw=="},"peer":{"srcIp":"wAACBw=="},"wrappedIp":"wAACBw=="}`)
	result, err := schema.Decode(t.Context(), wire, nil, webui.InspectOptions{Mode: "proto-tree", Fallback: "demo.Event"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Tree == nil {
		t.Fatal("missing proto tree")
	}
	seen := map[string]int{}
	var visit func(webui.TreeNode)
	visit = func(n webui.TreeNode) {
		if n.Kind == "bytes" {
			if n.Format == nil || !strings.Contains(n.Label, "base64") || n.Format.Options[0].Text != n.Label {
				t.Fatalf("invalid default or missing format for %q", n.Label)
			}
			f := n.Format
			seen[f.Key]++
			id := selectedFieldFormat(map[string]string{f.Key: "ip"}, f)
			if f.Options[0].Value == "/w==" {
				if id != "base64" {
					t.Error("incompatible list element did not fall back")
				}
			} else if id != "ip" || f.Options[1].Text != strings.TrimSuffix(n.Label, `base64 "wAACBw=="`)+"192.0.2.7" {
				t.Errorf("IP preview differed from row %q: %+v", n.Label, f)
			}
		} else if n.Format != nil {
			t.Fatalf("non-binary node got a formatter: %q", n.Label)
		}
		for _, child := range n.Children {
			visit(child)
		}
	}
	visit(*result.Tree)
	want := map[string]int{"demo.Event#1": 1, "demo.Event#3": 2, "demo.Event#4": 1, "demo.Peer#1": 1, "demo.Event#6": 1}
	if !maps.Equal(seen, want) {
		t.Fatalf("field identities: %v, want %v", seen, want)
	}
}

func TestWebProtobufComparisonUsesFullTypedValues(t *testing.T) {
	text := strings.Repeat("Vík \"a\"\n", 100)
	encoded := base64.StdEncoding.EncodeToString([]byte(text))
	schema, wire := protoTreeFixture(t, `syntax = "proto3"; package demo;
		message Other { string label = 1; }
		message Peer { bytes src_ip = 1; }
		message Event {
			bytes src_ip = 1; string tag = 2; repeated bytes hops = 3;
			map<string, bytes> attributes = 4; Peer peer = 5; uint64 count = 6;
		}`, `{"srcIp":"wAACBw==","tag":"wAACBw==","hops":["wAACBw==","/w=="],
			"attributes":{"note":"`+encoded+`"},"peer":{"srcIp":"wAACBw=="},"count":"18446744073709551615"}`)
	opts := webui.InspectOptions{
		Mode: "proto-compare", Fallback: "demo.Other",
		FieldFormats: map[string]string{
			"@ip": "ip", "demo.Event#3": "ip", "demo.Event#4": "utf8", "demo.Peer#1": "base64",
		},
	}
	decode := func() string {
		t.Helper()
		view, err := schema.Decode(t.Context(), wire, []string{"demo.Event"}, opts)
		if err != nil {
			t.Fatal(err)
		}
		return view.Text
	}
	var got struct {
		SrcIP, Tag, Count string
		Hops              []string
		Attributes        map[string]string
		Peer              struct{ SrcIP string }
	}
	if err := json.Unmarshal([]byte(decode()), &got); err != nil {
		t.Fatal(err)
	}
	if got.SrcIP != "192.0.2.7" || got.Tag != "wAACBw==" || got.Peer.SrcIP != "wAACBw==" ||
		len(got.Hops) != 2 || got.Hops[0] != "192.0.2.7" || got.Hops[1] != "/w==" ||
		got.Attributes["note"] != text || got.Count != "18446744073709551615" {
		t.Fatalf("incorrect comparison values: %+v", got)
	}
	opts.Mode = "proto"
	if standard := decode(); !strings.Contains(standard, encoded) || strings.Contains(standard, "192.0.2.7") {
		t.Fatal("field formats leaked into the regular Protobuf JSON view")
	}
}

func TestFieldRulesPreserveOverridesAndTopicScope(t *testing.T) {
	src := &fieldformat.Choices{Key: "demo.Event#1", Name: "srcIp", Suggested: "ip", Options: fieldformat.Bytes("wAACBw==")}
	dst := &fieldformat.Choices{Key: "demo.Event#2", Name: "dstIp", Suggested: "ip", Options: src.Options}
	group := setFieldFormat(nil, src, "ip", true)
	override := setFieldFormat(group, dst, "base64", false)
	if selectedFieldFormat(group, dst) != "ip" || selectedFieldFormat(override, dst) != "base64" || selectedFieldFormat(override, src) != "ip" {
		t.Fatal("per-field opt-out changed the group or mutated an earlier snapshot")
	}
	explicit := setFieldFormat(group, dst, "hex", false)
	stopped := setFieldFormat(explicit, dst, "base64", true)
	if selectedFieldFormat(stopped, dst) != "hex" || selectedFieldFormat(stopped, src) != "base64" {
		t.Fatalf("disabling matching fields lost the explicit override: %v", stopped)
	}

	path := filepath.Join(t.TempDir(), "inspectors.json")
	prefs := loadPreferences(path, "first")
	if err := prefs.save("events", profile{FieldFormats: explicit}, "field_formats"); err != nil {
		t.Fatal(err)
	}
	if err := prefs.save("events", profile{Mode: "proto-tree"}, "mode"); err != nil {
		t.Fatal(err)
	}
	u := ui{prefs: loadPreferences(path, "first")}
	if !maps.Equal(u.profile("events").FieldFormats, explicit) || len(u.profile("other").FieldFormats) != 0 {
		t.Fatal("field choices were lost or applied to a different topic")
	}
	u.prefs = loadPreferences(path, "second")
	if len(u.profile("events").FieldFormats) != 0 {
		t.Fatal("rules leaked between clusters")
	}
	raw, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(raw), "wAACBw==") || strings.Contains(string(raw), "192.0.2.7") {
		t.Fatalf("unexpected saved field data %q (%v)", raw, err)
	}
}
