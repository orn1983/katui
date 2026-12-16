// Package fieldformat provides display choices for schema-typed values.
// Neither client needs to infer the bytes from a rendered tree label.
package fieldformat

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Choices describes one scalar. Only its key and a chosen option ID
// belong in preferences.
type Choices struct {
	Key       string   `json:"key"`
	Name      string   `json:"name"`
	Suggested string   `json:"suggested,omitempty"`
	Options   []Option `json:"options"`
}

type Option struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Text  string `json:"text"`  // Complete tree row, with a shortened value.
	Value string `json:"value"` // Full value for copying.
}

var byteFormats = []struct{ id, label string }{
	{"ip", "IP address"},
	{"mac", "MAC address"},
	{"uuid", "UUID"},
	{"hex", "Hexadecimal"},
	{"utf8", "UTF-8"},
}

// ValidID checks a saved format independently of any particular payload.
func ValidID(id string) bool {
	if id == "base64" {
		return true
	}
	for _, format := range byteFormats {
		if format.id == id {
			return true
		}
	}
	return false
}

// Suggestions require both a compatible length and a word boundary, e.g.
// srcIp, export_ip or IPAddress. A four-byte "zip" is still opaque.
var byteFieldSuffix = regexp.MustCompile(`(?i)(ipv[46]|ip|mac|uuid|guid)(?:_?addr(?:ess)?)?(?:s|es)?$`)

func Suggest(name, raw string) string {
	size := base64.StdEncoding.DecodedLen(len(raw)) - (len(raw) - len(strings.TrimRight(raw, "=")))
	if size != 4 && size != 6 && size != 16 {
		return ""
	}
	m := byteFieldSuffix.FindStringSubmatchIndex(name)
	if m == nil {
		return ""
	}
	start := m[0]
	if start > 0 {
		prev, _ := utf8.DecodeLastRuneInString(name[:start])
		camelCase := unicode.IsUpper(rune(name[start])) && (unicode.IsLower(prev) || unicode.IsDigit(prev))
		if prev != '_' && prev != '-' && !camelCase {
			return ""
		}
	}
	switch strings.ToLower(name[m[2]:m[3]]) {
	case "ip", "ipv4", "ipv6":
		if size == 4 || size == 16 {
			return "ip"
		}
	case "mac":
		if size == 6 {
			return "mac"
		}
	case "uuid", "guid":
		if size == 16 {
			return "uuid"
		}
	}
	return ""
}

func format(id string, data []byte) (string, bool) {
	switch id {
	case "ip":
		if addr, ok := netip.AddrFromSlice(data); ok {
			return addr.String(), true
		}
	case "mac":
		if len(data) == 6 {
			return net.HardwareAddr(data).String(), true
		}
	case "uuid":
		if len(data) == 16 {
			return fmt.Sprintf("%x-%x-%x-%x-%x", data[:4], data[4:6], data[6:8], data[8:10], data[10:]), true
		}
	case "hex":
		return hex.EncodeToString(data), true
	case "utf8":
		if utf8.Valid(data) {
			return string(data), true
		}
	}
	return "", false
}

// Bytes computes all previews in one pass when a picker needs them.
func Bytes(raw string) []Option {
	options := []Option{{ID: "base64", Label: "Base64", Value: raw}}
	data, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return options
	}
	for _, f := range byteFormats {
		if value, ok := format(f.id, data); ok {
			options = append(options, Option{ID: f.id, Label: f.label, Value: value})
		}
	}
	return options
}

// Value renders only the requested representation during browsing and
// search. A field may carry different lengths or invalid UTF-8 over time.
func Value(raw, id string) (formatID, text string) {
	if id != "base64" {
		if data, err := base64.StdEncoding.DecodeString(raw); err == nil {
			if value, ok := format(id, data); ok {
				return id, value
			}
		}
	}
	return "base64", raw
}
