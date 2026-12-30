package katui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/bufbuild/protocompile"
	"github.com/orn1983/katui/internal/webui"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/dynamicpb"
)

type webSchema struct {
	*loadedSchema
	source *protoProfile // Set only for a schema opened from local preferences.
}

func (b *webBroker) LoadSchema(ctx context.Context, root string, files map[string][]byte) (webui.Schema, error) {
	valid := func(name string) bool {
		return name != "." && fs.ValidPath(name) && !strings.ContainsAny(name, "\\:\x00")
	}
	if !valid(root) || !schemaExtension(root) {
		return nil, errors.New("choose a .proto or descriptor set as the root")
	}
	data, ok := files[root]
	if !ok {
		return nil, errors.New("the root file was not uploaded")
	}
	for name := range files {
		if !valid(name) || !schemaExtension(name) {
			return nil, fmt.Errorf("invalid uploaded schema name %q", name)
		}
	}
	schema := &loadedSchema{messages: map[string]protoreflect.MessageDescriptor{}, types: &protoregistry.Types{}}
	var err error
	if strings.EqualFold(path.Ext(root), ".proto") {
		resolver := protocompile.ResolverFunc(func(name string) (protocompile.SearchResult, error) {
			if !valid(name) || !strings.EqualFold(path.Ext(name), ".proto") {
				return protocompile.SearchResult{}, fmt.Errorf("invalid schema import %q", name)
			}
			exact, exists := files[name]
			relative, nearby := files[path.Join(path.Dir(root), name)]
			if exists && nearby && !bytes.Equal(exact, relative) {
				return protocompile.SearchResult{}, fmt.Errorf("conflicting copies of %q", name)
			}
			if !exists && nearby {
				exact, exists = relative, true
			}
			if !exists {
				return protocompile.SearchResult{}, fmt.Errorf("upload dependency %q: %w", name, fs.ErrNotExist)
			}
			return protocompile.SearchResult{Source: bytes.NewReader(exact)}, nil
		})
		err = schema.compileSource(ctx, resolver, root)
	} else {
		err = schema.loadDescriptor(data)
	}
	if err != nil {
		return nil, err
	}
	loaded, err := schema.finish(ctx)
	if err != nil {
		return nil, err
	}
	return webSchema{loadedSchema: loaded}, nil
}

func (s webSchema) MessageTypes() []string { return s.names }

func (s webSchema) Decode(ctx context.Context, data []byte, hints []string, opts webui.InspectOptions) (webui.Inspection, error) {
	if opts.Framing != "" && opts.Framing != "raw" && opts.Framing != "confluent" {
		return webui.Inspection{}, errors.New("choose raw or Confluent framing")
	}
	config := protoProfile{Message: opts.Fallback, Framing: opts.Framing}
	var value []byte
	var warning string
	var conflict bool
	var err error
	if opts.Mode == "auto" || opts.Mode == "auto-compare" {
		detected, err := inspectAuto(ctx, data, hints, s.loadedSchema, &config, webFormattedLimit)
		if err != nil || detected.format != "proto" {
			return webui.Inspection{Format: detected.format, Text: detected.text}, err
		}
		config.Message, value = detected.message, detected.protoJSON
		if opts.Mode == "auto" {
			opts.Mode = "proto-tree"
		} else {
			opts.Mode = "proto-compare"
		}
	} else {
		config.Message, conflict = s.recordType(profile{Protobuf: &config, protoOverride: opts.Type}, hints)
		if config.Message == "" {
			return webui.Inspection{}, errors.New("choose a fallback or explicit message type")
		}
		value, warning, err = s.decode(&config, data)
		if err != nil {
			return webui.Inspection{}, err
		}
	}
	selected := config.Message
	if len(value) > webDisplayLimit {
		return webui.Inspection{}, errors.New("decoded Protobuf exceeded the 1 MiB display limit")
	}
	notices := []string{selected, warning}
	if conflict {
		notices = append(notices, "Conflicting type headers; showing the fallback type.")
	}
	out := webui.Inspection{Format: "proto"}
	if opts.Mode == "proto-tree" {
		out, err = inspectWebTree(ctx, selected, value, s.loadedSchema)
		out.Format = "proto-tree"
		if err != nil {
			return out, err
		}
		notices = append(notices, out.Notice)
	} else if opts.Mode == "proto-compare" && len(opts.FieldFormats) > 0 {
		out.Text, err = s.comparisonJSON(ctx, value, selected, opts.FieldFormats, webDisplayLimit)
		if err != nil {
			return out, err
		}
	} else {
		out.Text = string(value)
	}
	var notice []string
	for _, message := range notices {
		if message != "" {
			notice = append(notice, message)
		}
	}
	out.Notice = strings.Join(notice, " · ")
	return out, ctx.Err()
}

func (s webSchema) message(name, value string) (*dynamicpb.Message, error) {
	descriptor := s.messages[name]
	if descriptor == nil {
		return nil, fmt.Errorf("message %q is unavailable in the selected schema", name)
	}
	message := dynamicpb.NewMessage(descriptor)
	if err := (protojson.UnmarshalOptions{Resolver: s.types}).Unmarshal([]byte(value), message); err != nil {
		return nil, err
	}
	return message, nil
}
