package katui

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/orn1983/katui/internal/webui"
	"github.com/rivo/tview"
	"google.golang.org/protobuf/proto"
)

func protoTreeFixture(t *testing.T, source, input string) (webSchema, []byte) {
	t.Helper()
	loaded, err := (&webBroker{}).LoadSchema(t.Context(), "event.proto", map[string][]byte{"event.proto": []byte(source)})
	if err != nil {
		t.Fatal(err)
	}
	s := loaded.(webSchema)
	msg, err := s.message("demo.Event", input)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	return s, wire
}

func webTreeKinds(t *testing.T, root *webui.TreeNode) map[string]string {
	t.Helper()
	if root == nil {
		t.Fatal("missing web tree")
	}
	kinds := map[string]string{}
	var visit func(webui.TreeNode)
	visit = func(n webui.TreeNode) {
		kinds[n.Label] = n.Kind
		for _, child := range n.Children {
			visit(child)
		}
	}
	visit(*root)
	return kinds
}

func TestProtoTreeUsesSelectedSchemaWithoutChangingJSON(t *testing.T) {
	const source = `syntax = "proto3"; package demo;
		enum State { UNKNOWN = 0; SENT = 1; }
		message Detail { sfixed64 delta = 1; bytes token = 2; }
		message Other { string total = 1; }
		message Event {
			uint64 total = 1; string code = 2; repeated State states = 3;
			map<string, Detail> details = 4; repeated fixed64 counts = 5;
			oneof key { sint64 key_id = 6 [json_name = "keyID"]; }
			uint32 port = 7; bool active = 8;
		}`
	const input = `{"total":"18446744073709551615","code":"4600","states":["SENT",77],
		"details":{"x":{"delta":"-9223372036854775808","token":"AP8="}},
		"counts":["0","4600"],"keyID":"-12","port":443,"active":true}`
	s, wire := protoTreeFixture(t, source, input)
	ctx := t.Context()
	record := retainedRecord(t, nil, wire)
	record.protoTypeHints = []string{"demo.Event"}
	profiles := map[string]profile{"events": {Protobuf: &protoProfile{Message: "demo.Other"}, schema: s.loadedSchema}}
	u := newUI(ctx, &broker{})
	checkJSON := func(text string) {
		t.Helper()
		var got, want any
		if json.Unmarshal([]byte(text), &got) != nil || json.Unmarshal([]byte(input), &want) != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("ProtoJSON changed: %s", text)
		}
	}
	for _, full := range []bool{false, true} {
		render := func(mode string) payloadResult {
			return u.preparePayload(ctx, []*storedRecord{record}, profiles, mode, full, false, u.b.inspectionLimits(full, false))
		}
		result := render("proto-tree")
		if result.tree == nil || result.warning != "" {
			t.Fatalf("full=%v: missing tree: %s", full, result.warning)
		}
		checkJSON(result.text)
		checkJSON(render("proto-pretty").text)
		preview, err := marshalJSONNode(ctx, result.tree.value, 4096)
		if err != nil {
			t.Fatal(err)
		}
		checkJSON(string(preview))
		rows := map[string]*payloadNode{}
		var visit func(*payloadNode)
		visit = func(n *payloadNode) {
			rows[n.label] = n
			for _, child := range n.childNodes() {
				visit(child)
			}
		}
		visit(result.tree)
		for label, color := range map[string]tcell.Color{
			"total = 18446744073709551615": jsonNumberColor,
			"delta = -9223372036854775808": jsonNumberColor,
			"keyID = -12":                  jsonNumberColor,
			"port = 443":                   jsonNumberColor,
			"active = true":                jsonBoolColor,
			`code = "4600"`:                jsonStringColor,
			`token = base64 "AP8="`:        tcell.ColorTurquoise,
			"[0] = SENT":                   tcell.ColorGold,
			"[1] = 77":                     tcell.ColorGold,
			"[0] = 0":                      jsonNumberColor,
			"[1] = 4600":                   jsonNumberColor,
		} {
			n := rows[label]
			if n == nil || n.treeColor(false) != color || n.treeColor(true) != tview.Styles.PrimaryTextColor {
				t.Errorf("full=%v: missing or incorrectly colored %q", full, label)
			}
		}
		if !treeContains(result.tree, "18446744073709551615") || !treeContains(result.tree, "AP8=") {
			t.Fatal("tree search lost scalar values")
		}
	}
	for _, mode := range []string{"proto", "proto-tree"} {
		view, err := s.Decode(ctx, wire, record.protoTypeHints, webui.InspectOptions{Mode: mode, Fallback: "demo.Other"})
		if err != nil {
			t.Fatal(err)
		}
		if mode == "proto" {
			checkJSON(view.Text)
			continue
		}
		kinds := webTreeKinds(t, view.Tree)
		if kinds["total = 18446744073709551615"] != "number" || kinds[`code = "4600"`] != "string" ||
			kinds["[0] = SENT"] != "enum" || kinds[`token = base64 "AP8="`] != "bytes" {
			t.Errorf("incorrect web tree: %v", kinds)
		}
	}
}

func TestProtoTreeWellKnownValues(t *testing.T) {
	s, wire := protoTreeFixture(t, `syntax = "proto3"; package demo;
		import "google/protobuf/any.proto";
		import "google/protobuf/struct.proto";
		import "google/protobuf/wrappers.proto";
		message Nested { int64 id = 1; }
		message Event {
			google.protobuf.Any payload = 1; google.protobuf.Any wrapped = 2;
			google.protobuf.Struct meta = 3; google.protobuf.UInt64Value counter = 4;
			double ratio = 5;
		}`, `{"payload":{"@type":"type.googleapis.com/demo.Nested","id":"123"},
			"wrapped":{"@type":"type.googleapis.com/google.protobuf.BytesValue","value":"QQ=="},
			"meta":{"id":"123","value":"QQ=="},"counter":"4","ratio":"Infinity"}`)
	view, err := s.Decode(t.Context(), wire, nil, webui.InspectOptions{Mode: "proto-tree", Fallback: "demo.Event"})
	if err != nil {
		t.Fatal(err)
	}
	kinds := webTreeKinds(t, view.Tree)
	for label, want := range map[string]string{
		"id = 123": "number", `id = "123"`: "string", "counter = 4": "number",
		"ratio = Infinity": "number", `value = base64 "QQ=="`: "bytes", `value = "QQ=="`: "string",
	} {
		if kinds[label] != want {
			t.Errorf("expected %s for %s in %v", want, label, kinds)
		}
	}
}
