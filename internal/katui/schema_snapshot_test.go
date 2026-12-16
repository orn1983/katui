package katui

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestSchemaSnapshotLoadsUploadedImportsInTerminal(t *testing.T) {
	upload, err := (&webBroker{}).LoadSchema(t.Context(), "events.proto", map[string][]byte{
		"events.proto": []byte(`syntax = "proto3"; package demo;
			import "shared/item.proto";
			import "google/protobuf/timestamp.proto";
			message Event { Item item = 1; google.protobuf.Timestamp at = 2; }`),
		"shared/item.proto": []byte(`syntax = "proto3"; package demo;
			import "shared/state.proto"; message Item { State state = 1; }`),
		"shared/state.proto": []byte(`syntax = "proto3"; package demo; enum State { UNKNOWN = 0; READY = 1; }`),
		"unrelated.proto":    []byte(`syntax = "proto3"; message Unrelated {}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	schema := upload.(webSchema).loadedSchema
	config := filepath.Join(t.TempDir(), "inspectors.json")
	path, err := saveSchemaSnapshot(config, schema)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(schema.files)
	if other, err := saveSchemaSnapshot(config, schema); err != nil || other != path {
		t.Fatalf("snapshot changed with file order: %q => %q, %v", path, other, err)
	}

	p := protoProfile{Path: path, Message: "demo.Event", Framing: "raw"}
	loaded, err := loadSchema(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(loaded.names, []string{"demo.Event", "demo.Item"}) {
		t.Fatalf("message types = %q", loaded.names)
	}
	if other, err := saveSchemaSnapshot(config, loaded); err != nil || other != path {
		t.Fatalf("reloaded snapshot changed: %q => %q, %v", path, other, err)
	}
	got, _, err := loaded.decode(&p, []byte("\x0a\x02\x08\x01\x12\x00"))
	if err != nil || !strings.Contains(string(got), `"READY"`) || !strings.Contains(string(got), "1970-01-01") {
		t.Fatalf("decoded snapshot = %s, %v", got, err)
	}
}

func TestSchemaSnapshotIgnoresEmbeddedPaths(t *testing.T) {
	data, err := proto.Marshal(&descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{{
		Name:        proto.String("../outside.proto"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("Event")}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	upload, err := (&webBroker{}).LoadSchema(t.Context(), "test.pb", map[string][]byte{"test.pb": data})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path, err := saveSchemaSnapshot(filepath.Join(dir, "inspectors.json"), upload.(webSchema).loadedSchema)
	if err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "schemas", fmt.Sprintf("%x.protoset", sha256.Sum256(contents)))
	if path != want {
		t.Fatalf("saved to %q, want %q", path, want)
	}
}
