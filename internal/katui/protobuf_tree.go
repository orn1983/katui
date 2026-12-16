package katui

import (
	"context"
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"
)

// ProtoJSON represents several different Protobuf kinds as strings. Keep
// the original scalar for the JSON preview and copy actions, and use the
// descriptor only to change how its tree row is displayed.
type protoTreeScalar struct {
	kind string
	raw  any
}

func decodeTreeValue(ctx context.Context, data []byte, schema *loadedSchema, message string) (any, error) {
	value, err := jsonValueContext(ctx, data)
	if err != nil || schema == nil {
		return value, err
	}
	value = schema.treeMessage(ctx, schema.messages[message], value)
	return value, ctx.Err()
}

func (s *loadedSchema) treeMessage(ctx context.Context, msg protoreflect.MessageDescriptor, value any) any {
	if msg == nil || ctx.Err() != nil {
		return value
	}
	object, _ := value.(map[string]any)
	if msg.FullName() == "google.protobuf.Any" {
		// Any inlines ordinary fields next to @type. Another Any is
		// nested under value and has its own type URL.
		url, _ := object["@type"].(string)
		embedded, err := s.types.FindMessageByURL(url)
		if err != nil {
			return value
		}
		msg = embedded.Descriptor()
		if msg.FullName() == "google.protobuf.Any" {
			object["value"] = s.treeMessage(ctx, msg, object["value"])
			return value
		}
	}
	switch msg.FullName() {
	case "google.protobuf.Struct", "google.protobuf.Value", "google.protobuf.ListValue":
		// These contain arbitrary user JSON, including keys named like fields.
		return value
	case "google.protobuf.Int64Value", "google.protobuf.UInt64Value",
		"google.protobuf.FloatValue", "google.protobuf.DoubleValue", "google.protobuf.BytesValue":
		// Inside Any the wrapper's value field is explicit, so the
		// ordinary field lookup below already handles it.
		if object == nil {
			return s.treeScalar(ctx, msg.Fields().ByNumber(1), value)
		}
	}
	for key, item := range object {
		if ctx.Err() != nil {
			break
		}
		field := msg.Fields().ByJSONName(key)
		if field == nil && strings.HasPrefix(key, "[") && strings.HasSuffix(key, "]") {
			if ext, err := s.types.FindExtensionByName(protoreflect.FullName(key[1 : len(key)-1])); err == nil {
				field = ext.TypeDescriptor()
			}
		}
		if field == nil {
			continue
		}
		switch {
		case field.IsMap():
			entries, _ := item.(map[string]any)
			for k, v := range entries {
				if ctx.Err() != nil {
					break
				}
				entries[k] = s.treeScalar(ctx, field.MapValue(), v)
			}
		case field.IsList():
			items, _ := item.([]any)
			for i, v := range items {
				if ctx.Err() != nil {
					break
				}
				items[i] = s.treeScalar(ctx, field, v)
			}
		default:
			object[key] = s.treeScalar(ctx, field, item)
		}
	}
	return value
}

func (s *loadedSchema) treeScalar(ctx context.Context, field protoreflect.FieldDescriptor, value any) any {
	if value == nil || field == nil {
		return value
	}
	switch field.Kind() {
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return s.treeMessage(ctx, field.Message(), value)
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind,
		protoreflect.Uint64Kind, protoreflect.Fixed64Kind, protoreflect.FloatKind, protoreflect.DoubleKind:
		// Finite floats are already numbers. NaN and infinities are quoted.
		if _, quoted := value.(string); quoted {
			return protoTreeScalar{"number", value}
		}
	case protoreflect.EnumKind:
		return protoTreeScalar{"enum", value}
	case protoreflect.BytesKind:
		return protoTreeScalar{"bytes", value}
	}
	return value
}
