package katui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestProtobufHeaderTypeResolution(t *testing.T) {
	path := filepath.Join(t.TempDir(), "types.proto")
	if err := os.WriteFile(path, []byte(`syntax = "proto3"; package parcel;
message Audit { string summary = 1; }
message Dispatch { string destination = 1; }`), 0600); err != nil {
		t.Fatal(err)
	}
	config := &protoProfile{Path: path, Message: "parcel.Audit", Framing: "raw"}
	schema, err := loadSchema(t.Context(), *config)
	if err != nil {
		t.Fatal(err)
	}
	profiles := map[string]profile{"events": {Protobuf: config, schema: schema}}
	u := newUI(t.Context(), &broker{})
	record := func(offset int64, headers ...string) *storedRecord {
		t.Helper()
		r := &kgo.Record{Topic: "events", Offset: offset, Value: []byte("\x0a\x06Harbor")}
		for _, value := range headers {
			r.Headers = append(r.Headers, kgo.RecordHeader{Key: "hint", Value: []byte(value)})
		}
		stored, err := saveRecord(r, nil)
		if err != nil {
			t.Fatal(err)
		}
		return stored
	}
	limits := u.b.inspectionLimits(false, false)
	for _, tc := range []struct {
		name        string
		headers     []string
		field       string
		conflicting bool
	}{
		{"absent", nil, "summary", false},
		{"exact", []string{"parcel.Dispatch"}, "destination", false},
		{"repeated", []string{"parcel.Dispatch", "parcel.Dispatch"}, "destination", false},
		{"unrelated", []string{"Dispatch", "parcel.dispatch", "parcel.Dispatch.extra", "parcel.Dispatch "}, "summary", false},
		{"conflicting", []string{"parcel.Dispatch", "parcel.Audit"}, "summary", true},
		{"after preview limit", append(make([]string, 64), "parcel.Dispatch"), "destination", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := record(0, tc.headers...)
			result := u.preparePayload(t.Context(), []*storedRecord{r}, profiles, "proto-pretty", false, false, limits)
			if !strings.Contains(result.text, `"`+tc.field+`": "Harbor"`) ||
				strings.Contains(result.warning, "Conflicting Protobuf type headers") != tc.conflicting {
				t.Fatalf("decoded %s with warning %q", result.text, result.warning)
			}
		})
	}
	records := []*storedRecord{record(0, "parcel.Audit"), record(1, "parcel.Dispatch")}
	both := u.preparePayload(t.Context(), records, profiles, "proto-pretty", false, true, limits)
	if !strings.Contains(both.text, `"summary": "Harbor"`) || !strings.Contains(both.text, `"destination": "Harbor"`) {
		t.Fatalf("mixed record types were not decoded separately: %s", both.text)
	}
}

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
