package webui

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTopicSettingHelpers(t *testing.T) {
	// Only the UI needs these endpoints. No connected Kafka backend is required.
	h := (&server{features: Features{Admin: true}}).routes()
	request := httptest.NewRequest("GET", "/admin/fields/catalog", nil)
	res := checkResponse(t, h, request, 200)
	var fields AdminFields
	if err := json.Unmarshal(res.Body.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range fields.Settings {
		if row.Name == "retention.ms" && row.Help != "" && len(row.Examples) > 0 {
			found = true
		}
	}
	if !found {
		t.Fatal("missing retention setting help")
	}
	for _, tc := range []struct {
		body   string
		status int
		want   string
	}{
		{`{"name":"retention.ms","value":"1h30m"}`, 200, "1.5h (5400000 ms)"},
		{`{"name":"retention.bytes","value":"1.5GiB"}`, 200, "1.5 GiB (1610612736 bytes)"},
		{`{"name":"local.retention.ms","value":"-2"}`, 200, "Use retention.ms (-2)"},
		{`{"name":"segment.bytes","value":"0.1KiB"}`, 400, ""},
		{`{"name":"retention.ms","value":"1month"}`, 400, ""},
		{`{"name":"cleanup.policy","value":"compact"}`, 400, ""},
	} {
		req := httptest.NewRequest("POST", "/admin/fields/preview", strings.NewReader(tc.body))
		w := checkResponse(t, h, req, tc.status)
		if tc.status == 200 {
			var result struct{ Display string }
			if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Display != tc.want {
				t.Errorf("%s: expected %q, got %s", tc.body, tc.want, w.Body)
			}
		}
		req = httptest.NewRequest("POST", "/admin/fields/preview", strings.NewReader(tc.body))
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		checkResponse(t, h, req, 403)
	}
}
