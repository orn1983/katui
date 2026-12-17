package katui

import (
	"bytes"
	"context"
	"errors"
	"unicode/utf8"
)

// Auto chooses a format for one record, without changing the topic's
// preferences. An empty format means the original text or binary preview.
type autoPayload struct {
	format, text string
	message      string
	protoJSON    []byte
}

func inspectAuto(ctx context.Context, data []byte, hints []string, schema *loadedSchema, cfg *protoProfile, limit int) (autoPayload, error) {
	if err := ctx.Err(); err != nil {
		return autoPayload{}, err
	}
	// Never try every descriptor. Unrelated Protobuf messages can share
	// wire layouts, and unknown fields alone also unmarshal successfully.
	decode := func(name string, fromHeader bool) (autoPayload, bool) {
		decoded, err := schema.decodeWire(&protoProfile{Message: name, Framing: cfg.Framing}, data)
		if err != nil || !decoded.recognized && !(fromHeader && decoded.empty) {
			return autoPayload{}, false
		}
		return autoPayload{format: "proto", message: name, protoJSON: decoded.data}, true
	}
	var header string
	if schema != nil && cfg != nil {
		header, _ = schema.headerType(hints)
		if header != "" {
			if out, ok := decode(header, true); ok {
				return out, ctx.Err()
			}
		}
	}
	trimmed := bytes.TrimSpace(withoutUTF8BOM(data))
	if len(trimmed) > 0 && utf8.Valid(data) {
		switch trimmed[0] {
		case '<':
			text, _, _, err := inspectXML(ctx, data, limit, false, false)
			if err == nil || errors.Is(err, errRenderLimit) {
				return autoPayload{format: "xml", text: text}, err
			}
		case '{', '[', '"', '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9', 't', 'f', 'n':
			text, err := prettyJSON(ctx, data, limit)
			if err == nil || errors.Is(err, errRenderLimit) {
				return autoPayload{format: "json", text: text}, err
			}
		}
	}
	if schema != nil && cfg != nil && cfg.Message != "" && cfg.Message != header && ctx.Err() == nil {
		if out, ok := decode(cfg.Message, false); ok {
			return out, ctx.Err()
		}
	}
	return autoPayload{}, ctx.Err()
}
