package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDocsCommandsPreferInstance(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" {
			t.Errorf("expected a public GET, got %s, authorization header present=%t", r.Method, r.Header.Get("Authorization") != "")
		}
		switch r.URL.Path {
		case "/docs/search":
			if r.URL.Query().Get("q") != "query & events" || r.Header.Get("Accept") != "application/json" {
				t.Errorf("unexpected search request %s", r.URL)
			}
			io.WriteString(w, `[{"page":"instance-only","section":"query","title":"Query","excerpt":"instance-only","operation_ids":[]}]`)
		case "/docs/reference/analytics":
			if r.URL.Query().Get("section") != "sql-request-and-result" || r.Header.Get("Accept") != "text/markdown" {
				t.Errorf("unexpected read request %s", r.URL)
			}
			io.WriteString(w, "# Instance-specific content\n")
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	output, err := invoke(t, server.URL, "docs", "search", "query", "&", "events")
	if err != nil || !strings.Contains(output, "instance-only") {
		t.Fatalf("search returned %q, %v", output, err)
	}
	output, err = invoke(t, server.URL, "docs", "read", "reference/analytics#sql-request-and-result")
	if err != nil || output != "# Instance-specific content\n" {
		t.Fatalf("read returned %q, %v", output, err)
	}
}

func TestDocsCommandsFallbackWhenUnreachable(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected request to closed test server")
	}))
	origin := server.URL
	server.Close()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"docs", "search", "query-events"}, `"operation_ids":`},
		{[]string{"docs", "read", "reference/analytics#sql-request-and-result"}, "parameters"},
	} {
		var output, diagnostic bytes.Buffer
		app := newApp()
		app.Writer = &output
		app.ErrWriter = &diagnostic
		args := append([]string{"porcupine", "--url", origin}, tc.args...)
		err := app.Run(t.Context(), args)
		if err != nil || !strings.Contains(output.String(), tc.want) {
			t.Fatalf("offline %v returned %q, %v", tc.args, output.String(), err)
		}
		if !strings.Contains(diagnostic.String(), "using embedded CLI documentation") {
			t.Fatalf("offline diagnostic not shown: %q", diagnostic.String())
		}
	}
}

func TestDocsCommandsDoNotFallbackOnHTTPError(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusBadRequest, http.StatusNotFound, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
		}))
		output, err := invoke(t, server.URL, "docs", "read", "reference/analytics")
		server.Close()
		if err == nil || output != "" || !strings.Contains(err.Error(), http.StatusText(status)) {
			t.Fatalf("expected explicit HTTP %d error, got %q, %v", status, output, err)
		}
	}
}

func TestDocsCommandsDoNotFallbackOnTLSOrCancellation(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected request to untrusted instance")
	}))
	defer server.Close()
	output, err := invoke(t, server.URL, "docs", "read", "reference/analytics")
	if err == nil || output != "" {
		t.Fatalf("expected TLS validation failure, got %q, %v", output, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var stdout, stderr bytes.Buffer
	app := newApp()
	app.Writer = &stdout
	app.ErrWriter = &stderr
	err = app.Run(ctx, []string{"porcupine", "--url", server.URL, "docs", "read", "reference/analytics"})
	if err == nil || stdout.Len() != 0 || strings.Contains(stderr.String(), "embedded CLI documentation") {
		t.Fatalf("expected cancellation, got %q, %v", stdout.String(), err)
	}
}

func TestDocsCommandsDoNotFallbackAfterReceivingHTTPResponse(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, "partial response")
	}))
	defer server.Close()
	output, err := invoke(t, server.URL, "docs", "read", "reference/analytics")
	if err == nil || output != "partial response" {
		t.Fatalf("expected truncated HTTP response, got %q, %v", output, err)
	}
}

func TestOperationHelpIncludesReference(t *testing.T) {
	t.Parallel()
	op := operation{ID: "test-operation", Method: "GET", Path: "/test", Summary: "Summary", Description: "Example request\nGET /test\n\nRelated guides: reference/analytics"}
	if got := apiCommand(op).Description; !strings.Contains(got, op.Description) {
		t.Fatalf("reference missing from help: %q", got)
	}
	output, err := invokeCommand(t, "help", "query-events")
	if err != nil || !strings.Contains(output, "POST /api/v1/projects/{id}/query") || !strings.Contains(output, "reference/analytics") {
		t.Fatalf("operation help incomplete: %q, %v", output, err)
	}
}
