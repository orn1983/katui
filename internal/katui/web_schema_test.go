package katui

import (
	"strings"
	"testing"

	"github.com/orn1983/katui/internal/webui"
	"google.golang.org/protobuf/proto"
)

func TestWebSchemaResolvesOnlyUploadedFilesAndDecodesUsingTypeHints(t *testing.T) {
	files := map[string][]byte{
		"app/event.proto": []byte(`syntax = "proto3"; package demo;
			import "common/parts.proto"; message Event { Part part = 1; }`),
		"app/common/parts.proto": []byte(`syntax = "proto3"; package demo; message Part { string id = 1; }`),
	}
	broker := &webBroker{}
	loaded, err := broker.LoadSchema(t.Context(), "app/event.proto", files)
	if err != nil {
		t.Fatal(err)
	}
	message, err := loaded.(webSchema).message("demo.Event", `{"part":{"id":"test-value"}}`)
	if err != nil {
		t.Fatal(err)
	}
	unframed, err := proto.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	framed := append([]byte{0, 0, 0, 0, 1, 0}, unframed...)
	result, err := loaded.Decode(t.Context(), framed, []string{"demo.Event"}, webui.InspectOptions{
		Mode: "proto", Fallback: "demo.Part", Framing: "confluent"})
	if err != nil || !strings.Contains(result.Text, "test-value") || result.Notice != "demo.Event" {
		t.Fatalf("decode = %+v, %v", result, err)
	}
	delete(files, "app/common/parts.proto")
	if _, err := broker.LoadSchema(t.Context(), "app/event.proto", files); err == nil {
		t.Fatal("missing dependency should require an uploaded file")
	}
	files["../common/parts.proto"] = []byte("not a valid path")
	if _, err := broker.LoadSchema(t.Context(), "app/event.proto", files); err == nil {
		t.Fatal("relative traversal should be rejected")
	}
}
