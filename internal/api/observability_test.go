package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rootlyhq/rootly-tui/internal/config"
)

func observabilityClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := NewClient(&config.Config{APIKey: "test-key", Endpoint: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestListLogs(t *testing.T) {
	client := observabilityClient(t, func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		for key, want := range map[string]string{
			"filter[query]": "service:api", "filter[from]": "now-1h", "filter[to]": "now-5m",
			"page[size]": "10", "page[cursor]": "abc",
		} {
			if got := query.Get(key); got != want {
				t.Errorf("%s = %q, want %q", key, got, want)
			}
		}
		if r.URL.Path != "/v1/observability/logs" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"l1","type":"observability_logs","attributes":{"timestamp":"2026-12-30T10:00:00.123456789Z","service":"api","severity":"error","body":"boom","trace_id":null,"attributes":{"k":"v"}}}],
			"meta":{"truncated":true,"warnings":[],"page":{"next_cursor":"next"}}}`))
	})

	result, err := client.ListLogs(context.Background(), LogsQuery{Query: "service:api", From: "now-1h", To: "now-5m", PageSize: 10, Cursor: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Entries) != 1 || result.NextCursor != "next" {
		t.Fatalf("unexpected result: %+v", result)
	}
	entry := result.Entries[0]
	if entry.ID != "l1" || entry.Body != "boom" || entry.Attributes["k"] != "v" || entry.Timestamp.Nanosecond() != 123456789 {
		t.Errorf("unexpected entry: %+v", entry)
	}
}

func TestCountLogs(t *testing.T) {
	client := observabilityClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/observability/logs/counts" || r.URL.Query().Get("group_by") != "@code" {
			t.Errorf("unexpected request %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"x","attributes":{"value":"502","count":7,"logs_query":"@code:502"}}],"meta":{"total":9}}`))
	})
	result, err := client.CountLogs(context.Background(), LogCountsQuery{GroupBy: "@code"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Total != 9 || len(result.Counts) != 1 || result.Counts[0].Count != 7 {
		t.Errorf("unexpected result: %+v", result)
	}
}

func TestListLogPatterns(t *testing.T) {
	client := observabilityClient(t, func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if r.URL.Path != "/v1/observability/patterns" || query.Get("page[size]") != "25" {
			t.Errorf("unexpected request %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"api:h","attributes":{"service":"api","template":"t <*>","total":5,"previous_total":null,"change_percent":-20,"detectors":["new"]}}],"meta":{"ignored_filters":"index:x"}}`))
	})
	result, err := client.ListLogPatterns(context.Background(), LogPatternsQuery{PageSize: 25})
	if err != nil {
		t.Fatal(err)
	}
	pattern := result.Patterns[0]
	if pattern.ID != "api:h" || *pattern.ChangePercent != -20 || pattern.PreviousTotal != nil || result.IgnoredFilters != "index:x" {
		t.Errorf("unexpected result: %+v", result)
	}
}

func TestObservabilityErrors(t *testing.T) {
	tests := map[string]struct {
		status int
		body   string
		code   string
		text   string
	}{
		"team disabled": {403, `{"errors":[{"code":"observability_unavailable","title":"Not available for this team."}]}`, "observability_unavailable", "Not available for this team."},
		"old login":     {403, `{"errors":[{"code":"insufficient_scope","title":"Needs a scope."}]}`, "insufficient_scope", "setup screen"},
		"bad token":     {401, `nope`, "", "invalid API token"},
		"unknown":       {502, `<html>`, "", "status 502"},
		"rate limited":  {429, `{"errors":[{"code":"rate_limited","title":"Slow down."}]}`, "rate_limited", "Slow down."},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			client := observabilityClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "12")
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			})
			_, listErr := client.ListLogs(context.Background(), LogsQuery{})
			_, countErr := client.CountLogs(context.Background(), LogCountsQuery{})
			_, patternErr := client.ListLogPatterns(context.Background(), LogPatternsQuery{})
			for _, err := range []error{listErr, countErr, patternErr} {
				var apiErr *APIError
				if !errors.As(err, &apiErr) {
					t.Fatalf("got %v, want an APIError", err)
				}
				if apiErr.Status != tt.status || apiErr.Code != tt.code || !strings.Contains(err.Error(), tt.text) || apiErr.RetryAfter != 12*time.Second {
					t.Errorf("unexpected error: %+v", apiErr)
				}
			}
		})
	}
}

func TestObservabilityMalformedResponses(t *testing.T) {
	for _, body := range []string{`{`, `{"data":[{"id":"x","attributes":{"timestamp":1,"value":1,"service":1}}]}`} {
		client := observabilityClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) })
		_, listErr := client.ListLogs(context.Background(), LogsQuery{})
		_, countErr := client.CountLogs(context.Background(), LogCountsQuery{})
		_, patternErr := client.ListLogPatterns(context.Background(), LogPatternsQuery{})
		for _, err := range []error{listErr, countErr, patternErr} {
			if err == nil || !strings.Contains(err.Error(), "failed to parse response") {
				t.Errorf("body %s: got %v", body, err)
			}
		}
	}
}

func TestObservabilityCanceledRequest(t *testing.T) {
	client := observabilityClient(t, func(http.ResponseWriter, *http.Request) {})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.ListLogs(ctx, LogsQuery{}); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
}

func TestLogsAvailable(t *testing.T) {
	tests := map[string]struct {
		user       string
		logsStatus int
		want       bool
		unknown    bool
	}{
		"flag on":            {user: `{"data":{"attributes":{"feature_flags":{"observability-logs":true}}}}`, want: true},
		"flag off":           {user: `{"data":{"attributes":{"feature_flags":{"observability-logs":false}}}}`},
		"no flag, readable":  {user: `{"data":{}}`, logsStatus: 200, want: true},
		"no flag, forbidden": {user: `{"data":{}}`, logsStatus: 403},
		"no flag, no role":   {user: `{"data":{}}`, logsStatus: 404},
		"no flag, limited":   {user: `{"data":{}}`, logsStatus: 429, unknown: true},
		"malformed user":     {user: `{`, unknown: true},
		"failed user":        {unknown: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			client := observabilityClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/v1/users/me" && tt.user != "":
					_, _ = w.Write([]byte(tt.user))
				case r.URL.Path == "/v1/observability/logs" && tt.logsStatus != 0:
					w.WriteHeader(tt.logsStatus)
					_, _ = w.Write([]byte(`{}`))
				default:
					w.WriteHeader(http.StatusInternalServerError)
				}
			})
			got, err := client.LogsAvailable(context.Background())
			if got != tt.want || (err != nil) != tt.unknown {
				t.Errorf("got %v, %v", got, err)
			}
		})
	}
}
