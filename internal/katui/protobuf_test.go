package katui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestSourceSchemaImportFolderGuidance(t *testing.T) {
	schemaDir, imports := t.TempDir(), t.TempDir()
	file := filepath.Join(schemaDir, "event.proto")
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(file, `syntax = "proto3";
		import "wrapper.proto";
		import "google/protobuf/timestamp.proto";
		message Event { Wrapper data = 1; google.protobuf.Timestamp time = 2; }`)
	write(filepath.Join(schemaDir, "wrapper.proto"), `syntax = "proto3";
		import "shared/detail.proto"; message Wrapper { Detail detail = 1; }`)
	shared := filepath.Join(imports, "shared")
	if err := os.Mkdir(shared, 0700); err != nil {
		t.Fatal(err)
	}
	dep := filepath.Join(shared, "detail.proto")
	write(dep, `syntax = "proto3"; message Detail {}`)
	p := protoProfile{Path: file, Include: []string{shared}}
	_, err := loadSchema(t.Context(), p)
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), `import folder with "shared/detail.proto" beneath it`) ||
		!strings.Contains(err.Error(), "wrapper.proto:") {
		t.Fatalf("missing transitive import diagnostic = %v", err)
	}
	p.Include = []string{imports}
	if _, err := loadSchema(t.Context(), p); err != nil {
		t.Fatalf("correct import root: %v", err)
	}
	write(dep, `syntax = "proto3"; invalid!`)
	if _, err := loadSchema(t.Context(), p); err == nil || !strings.Contains(err.Error(), "detail.proto:") || strings.Contains(err.Error(), "choose an import folder") {
		t.Fatalf("import syntax error = %v", err)
	}
}

func TestDescriptorSetMissingDependencyGuidance(t *testing.T) {
	path := filepath.Join(t.TempDir(), "event.protoset")
	set := &descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{{
		Name:        proto.String("event.proto"),
		Dependency:  []string{"shared/detail.proto"},
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("Event")}},
	}}}
	load := func() error {
		t.Helper()
		data, err := proto.Marshal(set)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		_, err = loadSchema(t.Context(), protoProfile{Path: path})
		return err
	}
	if err := load(); err == nil || !strings.Contains(err.Error(), `--include_imports to bundle "shared/detail.proto"`) {
		t.Fatalf("missing dependency diagnostic = %v", err)
	}
	set.File = append(set.File, &descriptorpb.FileDescriptorProto{Name: proto.String("shared/detail.proto")})
	if err := load(); err != nil {
		t.Fatalf("self-contained descriptor set: %v", err)
	}
	set.File = append(set.File, set.File[0])
	if err := load(); err == nil || strings.Contains(err.Error(), "--include_imports") {
		t.Fatalf("invalid descriptor set diagnostic = %v", err)
	}
}
