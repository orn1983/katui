package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type writeAuditBackend struct{ fixture }

func (*writeAuditBackend) PrepareProduce(_ context.Context, d Draft, _ Schema) (ProduceReview, error) {
	return ProduceReview{Summary: "secret-preview", Send: func(context.Context) ProduceResult {
		if d.Partition != nil {
			return ProduceResult{Uncertain: *d.Partition == 1, Message: "secret-broker-error"}
		}
		return ProduceResult{Acknowledged: true, Delivered: &PartitionRef{Topic: d.Topic, ID: 2}, Offset: 0}
	}}, nil
}

func (*writeAuditBackend) PrepareAdmin(_ context.Context, d AdminDraft) (AdminReview, error) {
	return AdminReview{Summary: "secret-plan", Confirm: "secret-phrase", Apply: func(context.Context, string) AdminResult {
		return AdminResult{Accepted: d.Action != "group-reset" && d.Action != "topic-delete", Uncertain: d.Action == "topic-delete", Message: "secret-result"}
	}}, nil
}

func TestWriteAuditUsesReviewedTargetsAndKafkaOutcomes(t *testing.T) {
	s := newServer(t.Context(), &writeAuditBackend{}, time.Minute, Features{Admin: true, Produce: true})
	const tab = "01234567890123456789012345678901"
	_, leave := s.register(t.Context(), tab)
	defer leave()
	var log bytes.Buffer
	handler := auditRequests(slog.New(slog.NewJSONHandler(&log, nil)), s.routes())
	var token string
	request := func(method, path, body string, status int, want ...string) string {
		t.Helper()
		log.Reset()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		res := checkResponse(t, handler, r, status)
		line := log.String()
		if strings.Contains(line, "secret") || strings.Contains(line, tab) || token != "" && strings.Contains(line, token) {
			t.Fatalf("%s leaked confidential data: %s", path, line)
		}
		events := decodeAudit(t, line)
		action := events[len(events)-1]
		expected := 1
		if status == 200 && !strings.HasSuffix(path, "/review") {
			expected = 2
		}
		if len(events) != expected || action["msg"] != "katui-web action" {
			t.Fatalf("unexpected events for %s: %q", path, line)
		}
		if expected == 2 {
			operation := events[0]
			if operation["msg"] != "katui-web kafka operation" || operation["request_id"] != action["request_id"] || operation["outcome"] != action["outcome"] {
				t.Fatalf("Kafka and HTTP outcomes are not correlated for %s: %s", path, line)
			}
			for _, target := range []string{"topic", "group", "username", "requested_partition", "partition", "offset"} {
				if operation[target] != action[target] {
					t.Fatalf("Kafka operation missing %s: %s", target, line)
				}
			}
		}
		for _, part := range want {
			if !strings.Contains(line, part) {
				t.Fatalf("%s missing %q: %s", path, part, line)
			}
		}
		return res.Body.String()
	}
	request("GET", "/admin/fields/offsets?target=shipping", "", 200, `"group":"shipping"`)
	request("GET", "/admin/fields/topic-info?target=orders", "", 200, `"topic":"orders"`)
	for _, tc := range []struct {
		path, draft, outcome string
		fields               []string
	}{
		{"/produce/send", `{"topic":"orders","key":"secret-key","value":"secret-value","headers":[{"key":"secret-header","value":"secret-content"}]}`,
			"acknowledged", []string{`"topic":"orders"`}},
		{"/produce/send", `{"topic":"delayed","partition":1}`, "uncertain", []string{`"topic":"delayed"`}},
		{"/admin/apply", `{"action":"topic-delete","target":"old"}`, "uncertain", []string{`"topic":"old"`}},
		{"/produce/send", `{"topic":"receipts","partition":0}`, "not_acknowledged", []string{`"topic":"receipts"`, `"requested_partition":0`}},
		{"/admin/apply", `{"action":"topic-configure","target":"orders","settings":{"secret-setting":"secret-value"}}`,
			"accepted", []string{`"operation":"topic-configure"`, `"topic":"orders"`}},
		{"/admin/apply", `{"action":"scram-rotate","target":"staff","mechanism":"SCRAM-SHA-512"}`,
			"accepted", []string{`"username":"staff"`, `"mechanism":"SCRAM-SHA-512"`}},
		{"/admin/apply", `{"action":"group-reset","target":"shipping","mode":"relative","value":"-10","selected":[{"topic":"orders","id":1}]}`,
			"not_accepted", []string{`"group":"shipping"`, `"reset_mode":"relative"`, `"reset_offset":-10`, `"partition_sample":"orders:1"`}},
		{"/admin/apply", `{"action":"acl-edit","before":{"principal":"User:old","resource":"orders"},"after":{"principal":"User:new","resource":"receipts"}}`,
			"accepted", []string{`"acl_before"`, `"acl_after"`, `"principal":"User:old"`, `"principal":"User:new"`, `"resource":"receipts"`}},
	} {
		path := tc.path[:strings.LastIndex(tc.path, "/")] + "/review"
		res := request("POST", path, `{"session":"`+tab+`","draft":`+tc.draft+`}`, 200, tc.fields...)
		var review struct{ Token string }
		if err := json.Unmarshal([]byte(res), &review); err != nil || review.Token == "" || strings.Contains(log.String(), review.Token) {
			t.Fatalf("missing or leaked token for %s", path)
		}
		token = review.Token
		// The commit request cannot override the identity of the reviewed target.
		body := `{"session":"` + tab + `","token":"` + token + `","confirm":"secret-phrase","password":"secret-password","draft":{"topic":"secret-fake"}}`
		if tc.path == "/admin/apply" {
			request("POST", tc.path, strings.Replace(body, "secret-phrase", "secret-wrong", 1), 400, tc.fields...)
		}
		want := append(tc.fields, `"outcome":"`+tc.outcome+`"`)
		if tc.outcome == "acknowledged" {
			want = append(want, `"partition":2`, `"offset":0`)
		}
		request(http.MethodPost, tc.path, body, 200, want...)
		request(http.MethodPost, tc.path, body, 409)
		if strings.Contains(log.String(), `"operation":`) {
			t.Errorf("replayed token attributed to reviewed operation: %s", log.String())
		}
	}
}

func TestDisabledWriteRoutesAuditDenialWithoutReadingTargets(t *testing.T) {
	s := newServer(t.Context(), &fixture{}, time.Minute, Features{})
	var log bytes.Buffer
	handler := auditRequests(slog.New(slog.NewJSONHandler(&log, nil)), s.routes())
	for _, path := range []string{"/admin/fields/settings", "/admin/fields/offsets", "/admin/review", "/admin/apply", "/produce/review", "/produce/send"} {
		log.Reset()
		method := "POST"
		if strings.HasPrefix(path, "/admin/fields/") {
			method = "GET"
		}
		r := httptest.NewRequest(method, path+"?target=private", strings.NewReader(`{"draft":{"topic":"private"}}`))
		checkResponse(t, handler, r, http.StatusNotFound)
		line := log.String()
		if !strings.Contains(line, `"outcome":"denied"`) || !strings.Contains(line, `"route":"`+path+`"`) || strings.Contains(line, "private") {
			t.Errorf("missing or unsafe denial for %s: %s", path, line)
		}
	}
}
