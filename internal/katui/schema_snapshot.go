package katui

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"sort"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/types/descriptorpb"
)

// Store the compiled schema and its imports as a single file that either UI
// can load. Uploaded filenames are descriptor metadata, never filesystem paths.
func saveSchemaSnapshot(inspectorPath string, schema *loadedSchema) (string, error) {
	path, data, err := schemaSnapshot(inspectorPath, schema)
	if err != nil {
		return "", err
	}
	if err := atomicFile(path, data); err != nil {
		return "", err
	}
	return path, nil
}

func schemaSnapshot(inspectorPath string, schema *loadedSchema) (string, []byte, error) {
	set := &descriptorpb.FileDescriptorSet{}
	for _, file := range schema.files {
		set.File = append(set.File, protodesc.ToFileDescriptorProto(file))
	}
	// Registries return files in arbitrary order. The same schema should
	// produce the same filename even when several topics share it.
	sort.Slice(set.File, func(i, j int) bool { return set.File[i].GetName() < set.File[j].GetName() })
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(set)
	if err != nil {
		return "", nil, err
	}
	if len(data) > maxSchemaBytes {
		return "", nil, errors.New("compiled Protobuf schema exceeds the 8 MiB file limit")
	}
	name := fmt.Sprintf("%x.protoset", sha256.Sum256(data))
	path, err := filepath.Abs(filepath.Join(filepath.Dir(inspectorPath), "schemas", name))
	return path, data, err
}
