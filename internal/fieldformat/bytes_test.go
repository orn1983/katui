package fieldformat

import (
	"encoding/base64"
	"encoding/hex"
	"maps"
	"strings"
	"testing"
)

func TestByteChoicesAndSavedValuesAgree(t *testing.T) {
	for _, tc := range []struct {
		data  string
		extra map[string]string
	}{
		{"c0000207", map[string]string{"ip": "192.0.2.7"}},
		{"20010db8000000000000000000000001", map[string]string{
			"ip": "2001:db8::1", "uuid": "20010db8-0000-0000-0000-000000000001",
		}},
		{"001122aabbcc", map[string]string{"mac": "00:11:22:aa:bb:cc"}},
		{"56c3ad6b", map[string]string{"utf8": "Vík", "ip": "86.195.173.107"}},
		{"00ff", nil},
		{"", map[string]string{"utf8": ""}},
	} {
		data, err := hex.DecodeString(tc.data)
		if err != nil {
			t.Fatal(err)
		}
		raw := base64.StdEncoding.EncodeToString(data)
		want := map[string]string{"base64": raw, "hex": tc.data}
		maps.Copy(want, tc.extra)
		got := map[string]string{}
		for _, option := range Bytes(raw) {
			got[option.ID] = option.Value
			if id, text := Value(raw, option.ID); id != option.ID || text != option.Value {
				t.Errorf("%s: saved %s gave %q, want %q", tc.data, id, text, option.Value)
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: choices %v, want %v", tc.data, got, want)
		}
	}
	for _, id := range []string{"ip", "uuid", "mac", "utf8", "unknown"} {
		if got, value := Value("/w==", id); got != "base64" || value != "/w==" {
			t.Errorf("incompatible %s: %s %q", id, got, value)
		}
	}
}

func TestByteSuggestionsRequireBothNameAndLength(t *testing.T) {
	for _, tc := range []struct {
		name string
		size int
		want string
	}{
		{"srcIp", 4, "ip"}, {"postNaptDstIp", 16, "ip"}, {"ipAddress", 4, "ip"},
		{"IP", 4, "ip"}, {"remote_ipv6_addr", 16, "ip"}, {"ips", 4, "ip"},
		{"srcMAC", 6, "mac"}, {"macAddress", 6, "mac"}, {"device_uuid", 16, "uuid"},
		{"traceGuid", 16, "uuid"}, {"ip", 3, ""}, {"token", 4, ""}, {"ZIP", 4, ""},
		{"chip", 4, ""}, {"ipHash", 4, ""}, {"macAddress", 4, ""}, {"uuid", 6, ""},
	} {
		raw := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", tc.size)))
		if got := Suggest(tc.name, raw); got != tc.want {
			t.Errorf("%s (%d bytes): got %q, want %q", tc.name, tc.size, got, tc.want)
		}
	}
}
