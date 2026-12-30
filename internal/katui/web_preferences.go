package katui

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/orn1983/katui/internal/fieldformat"
	"github.com/orn1983/katui/internal/webui"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Both clients store the TUI's existing mode names in inspectors.json.
var inspectorModes = map[string]string{
	"auto": "auto", "json": "pretty", "raw": "raw", "tree": "tree", "csv": "csv-table", "pivot": "csv-pivot",
	"xml": "xml", "xml-tree": "xml-tree",
	"proto": "proto-pretty", "proto-tree": "proto-tree",
}

func (b *webBroker) InspectorPreferences(ctx context.Context, cmd webui.InspectorCommand, schema webui.Schema) (webui.InspectorSettings, error) {
	var out webui.InspectorSettings
	if b.inspector == "" || b.cluster == "" {
		return out, errors.New("shared inspector settings are unavailable")
	}
	topic := cmd.Topic
	if cmd.Action != "colors" && cmd.Action != "tree_wrap" && (!topicName.MatchString(topic) || topic == "." || topic == "..") {
		return out, errors.New("invalid topic")
	}
	p := preferences{path: b.inspector, cluster: b.cluster}
	mode := inspectorModes[cmd.Mode]
	switch cmd.Action {
	case "get":
		return loadPreferences(p.path, p.cluster).webSettings(ctx, topic)
	case "colors":
		return out, p.saveJSONColors(cmd.JSONColorsOff)
	case "tree_wrap":
		if cmd.TreeWrap == nil {
			return out, errors.New("missing tree wrap preference")
		}
		return out, p.saveTreeWrap(*cmd.TreeWrap)
	case "autoload_large":
		return out, p.save(topic, profile{AutoloadLarge: cmd.AutoloadLarge}, cmd.Action)
	case "header", "delimiter", "columns":
		return out, p.save(topic, profile{Header: cmd.Header, Delimiter: cmd.Delimiter, Columns: cmd.Columns}, cmd.Action)
	case "mode":
		if mode == "" {
			return out, errors.New("invalid payload view")
		}
		return out, p.save(topic, profile{Mode: mode}, "mode")
	case "forget":
		return out, p.forgetSchema(topic)
	case "schema", "fallback", "framing":
		active, ok := schema.(webSchema)
		if !ok || !slices.Contains(active.names, cmd.Fallback) || (cmd.Framing != "raw" && cmd.Framing != "confluent") || mode == "" {
			return out, errors.New("choose a schema, fallback message, framing and view")
		}
		// Keep a terminal user's original source path and import directories
		// when just changing the fallback or framing from the browser.
		var cfg protoProfile
		if active.source != nil {
			cfg = *active.source
		} else if cmd.Action != "schema" {
			path, _, err := schemaSnapshot(p.path, active.loadedSchema)
			if err != nil {
				return out, errors.New("could not identify the saved schema")
			}
			cfg.Path = path
		} else {
			path, err := saveSchemaSnapshot(p.path, active.loadedSchema)
			if err != nil {
				return out, errors.New("could not save a local copy of the compiled schema")
			}
			cfg.Path = path
		}
		cfg.Message, cfg.Framing = cmd.Fallback, cmd.Framing
		return out, p.editChecked(topic, func(v *profile) error {
			if cmd.Action == "schema" {
				if cmd.Migration {
					if v.Protobuf != nil || v.ProtobufForgotten {
						return errors.New("saved schema changed, reopen the topic to refresh")
					}
					if v.Mode != "" {
						mode = v.Mode
					}
				}
				v.Protobuf, v.Mode = &cfg, mode
			} else if v.Protobuf == nil || v.Protobuf.Path != cfg.Path || !slices.Equal(v.Protobuf.Include, cfg.Include) {
				return errors.New("saved schema changed, reopen the topic to refresh")
			} else if cmd.Action == "fallback" {
				v.Protobuf.Message = cfg.Message
			} else {
				v.Protobuf.Framing = cfg.Framing
			}
			return nil
		})
	case "field":
		if !validFieldKey(cmd.Key) || !fieldformat.ValidID(cmd.ID) ||
			(cmd.Suggested != "" && !validGroup(cmd.Suggested)) ||
			(cmd.Matching && (cmd.Suggested == "" || cmd.ID != "base64" && cmd.ID != cmd.Suggested)) {
			return out, errors.New("invalid field format")
		}
		field := &fieldformat.Choices{Key: cmd.Key, Suggested: cmd.Suggested}
		return out, p.edit(topic, func(v *profile) {
			v.FieldFormats = setFieldFormat(v.FieldFormats, field, cmd.ID, cmd.Matching)
		})
	case "import":
		// Bring across prior browser-only choices once. A shared choice
		// already made in either client takes precedence.
		for key, id := range cmd.FieldFormats {
			if !(key == "@"+id && validGroup(id)) && !(validFieldKey(key) && fieldformat.ValidID(id)) {
				return out, errors.New("invalid saved field format")
			}
		}
		err := p.edit(topic, func(v *profile) {
			if v.FieldFormats == nil {
				v.FieldFormats = make(map[string]string)
			}
			for key, id := range cmd.FieldFormats {
				if _, exists := v.FieldFormats[key]; !exists {
					v.FieldFormats[key] = id
				}
			}
			out.FieldFormats = v.FieldFormats
		})
		return out, err
	default:
		return out, errors.New("unknown inspector setting")
	}
}

func (p preferences) webSettings(ctx context.Context, topic string) (webui.InspectorSettings, error) {
	if p.err != nil {
		return webui.InspectorSettings{}, errors.New("cannot read shared inspector settings, check the inspector config file")
	}
	v := p.saved(topic)
	out := webui.InspectorSettings{
		AutoloadLarge: v.AutoloadLarge,
		Columns:       v.Columns, Header: v.Header, Delimiter: v.Delimiter, FieldFormats: v.FieldFormats,
		HasPreferences: p.exists, JSONColorsOff: p.file.JSONColorsOff, TreeWrap: p.file.TreeWrap, Remembered: v.Protobuf != nil,
		SkipSchemaImport: v.ProtobufForgotten,
	}
	if out.Delimiter == "Auto" {
		out.Delimiter = ""
	} else if out.Delimiter == "\\t" {
		out.Delimiter = "Tab"
	}
	for name, mode := range inspectorModes {
		if v.Mode == mode {
			out.Mode = name
		}
	}
	if cfg := v.Protobuf; cfg != nil {
		if out.Mode == "" {
			out.Mode = "proto-tree"
		}
		loaded, err := loadSchema(ctx, *cfg)
		if err != nil || !slices.Contains(loaded.names, cfg.Message) {
			out.Warning = "Cannot load the saved Protobuf schema or fallback type. Open Schema to replace or forget it."
			return out, nil
		}
		out.Schema = &webui.RememberedSchema{
			Compiled: webSchema{loadedSchema: loaded, source: cfg}, Root: filepath.Base(cfg.Path),
			Types: loaded.names, Fallback: cfg.Message, Framing: cfg.Framing,
		}
	}
	return out, nil
}

func validFieldKey(key string) bool {
	name, number, ok := strings.Cut(key, "#")
	n, err := strconv.ParseInt(number, 10, 32)
	return ok && err == nil && protoreflect.FullName(name).IsValid() && protoreflect.FieldNumber(n).IsValid() && strconv.Itoa(int(n)) == number
}

func validGroup(id string) bool {
	return id == "ip" || id == "mac" || id == "uuid"
}
