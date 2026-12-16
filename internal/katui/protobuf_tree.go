package katui

import (
	"context"
	"strconv"
	"strings"

	"github.com/orn1983/katui/internal/fieldformat"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// ProtoJSON represents several different Protobuf kinds as strings. Keep
// the original scalar for the JSON preview and copy actions, and use the
// descriptor only to change how its tree row is displayed.
type protoTreeScalar struct {
	kind string
	raw  any
}

type protoTreeDecoder struct {
	*loadedSchema
	topic string
}

// Comparisons need complete, searchable text. Use the same schema annotations
// as the tree without building widgets or imposing the tree preview limits.
func (s *loadedSchema) comparisonJSON(ctx context.Context, data []byte, message string, formats map[string]string, limit int) (string, error) {
	value, err := decodeTreeValue(ctx, data, s, message, "")
	if err != nil {
		return "", err
	}
	raw, err := marshalJSONFields(ctx, value, limit, formats)
	if err != nil {
		return "", err
	}
	return prettyJSON(ctx, raw, limit)
}

func decodeTreeValue(ctx context.Context, data []byte, schema *loadedSchema, message, topic string) (any, error) {
	value, err := jsonValueContext(ctx, data)
	if err != nil || schema == nil {
		return value, err
	}
	decoder := protoTreeDecoder{schema, topic}
	value = decoder.treeMessage(ctx, schema.messages[message], value)
	return value, ctx.Err()
}

func (s protoTreeDecoder) treeMessage(ctx context.Context, msg protoreflect.MessageDescriptor, value any) any {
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
				entries[k] = s.treeScalar(ctx, field, v)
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

func (s protoTreeDecoder) treeScalar(ctx context.Context, field protoreflect.FieldDescriptor, value any) any {
	if value == nil || field == nil {
		return value
	}
	// A rule belongs to the declared field, including for map values and
	// wrapped bytes. Synthetic entry descriptors and map keys are unstable.
	elem := field
	if field.IsMap() {
		elem = field.MapValue()
	}
	if elem.Kind() == protoreflect.BytesKind || elem.Message() != nil && elem.Message().FullName() == "google.protobuf.BytesValue" {
		if raw, ok := value.(string); ok {
			key := string(field.ContainingMessage().FullName()) + "#" + strconv.Itoa(int(field.Number()))
			return protoBytes{key: key, name: field.JSONName(), topic: s.topic, raw: raw, suggested: fieldformat.Suggest(field.JSONName(), raw)}
		}
	}
	switch elem.Kind() {
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return s.treeMessage(ctx, elem.Message(), value)
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind,
		protoreflect.Uint64Kind, protoreflect.Fixed64Kind, protoreflect.FloatKind, protoreflect.DoubleKind:
		// Finite floats are already numbers. NaN and infinities are quoted.
		if _, quoted := value.(string); quoted {
			return protoTreeScalar{"number", value}
		}
	case protoreflect.EnumKind:
		return protoTreeScalar{"enum", value}
	}
	return value
}
