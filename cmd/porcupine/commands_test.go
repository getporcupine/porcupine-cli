package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func invoke(t *testing.T, origin string, args ...string) (string, error) {
	t.Helper()
	return invokeCommand(t, append([]string{"--url", origin}, args...)...)
}

func invokeCommand(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var output bytes.Buffer
	app := newApp()
	app.Writer = &output
	app.ErrWriter = io.Discard
	err := app.Run(t.Context(), append([]string{"porcupine"}, args...))
	return output.String(), err
}

func TestCommandOriginsAndPaths(t *testing.T) {
	t.Setenv("PORCUPINE_API_KEY", "example")
	t.Setenv("PORCUPINE_URL", "")
	if err := os.Unsetenv("PORCUPINE_URL"); err != nil {
		t.Fatal(err)
	}
	output, err := invokeCommand(t, "--help")
	if err != nil || !strings.Contains(output, "https://api.getporcupine.eu") {
		t.Fatalf("Cloud default is missing from help: %v", err)
	}
	for _, args := range [][]string{
		{"list-projects"},
		{"import", "--project", "example", "--format", "native", "events.jsonl"},
	} {
		if _, err := invokeCommand(t, args...); err == nil || !strings.Contains(err.Error(), "pass --url or set PORCUPINE_URL") {
			t.Fatalf("%s did not require an explicit origin for the service key: %v", args[0], err)
		}
	}
	for _, origin := range []string{"", "http://external.example", "https://key@example.org", "https://example.org/path", "https://example.org?test", "https://example.org#fragment", "http://192.0.2.1", "ftp://localhost"} {
		if _, err := parseInstanceOrigin(origin); err == nil || !strings.Contains(err.Error(), "--url") {
			t.Fatalf("expected --url error for %q, got %v", origin, err)
		}
	}
	for _, value := range []string{"", ".", "..", "a/b", "a\\b"} {
		if _, err := invoke(t, "https://example.org", "get-event-schema", "--id", value); err == nil || !strings.Contains(err.Error(), "path segment") {
			t.Fatalf("accepted invalid path segment: %v", err)
		}
	}
	t.Run("management requests", checkManagementRequests)
}

func checkManagementRequests(t *testing.T) {
	t.Parallel()
	const body = `{"name":"test"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.RequestURI {
		case "GET /api/v1/projects/p%3F1/error-groups/abc?limit=5":
			w.WriteHeader(http.StatusMultipleChoices)
		case "POST /api/v1/projects":
			raw, err := io.ReadAll(r.Body)
			if err != nil || string(raw) != body || r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("unexpected project payload: %q, %v", raw, err)
			}
			io.WriteString(w, "created")
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.RequestURI)
		}
	}))
	defer server.Close()
	if output, err := invoke(t, server.URL, "create-project", "--body", body); err != nil || output != "created" {
		t.Fatalf("create-project returned %q, %v", output, err)
	}
	for value, want := range map[string]string{"5": "HTTP 300", "1.5": "--limit requires an integer"} {
		_, err := invoke(t, server.URL, "get-error-group", "--id", "p?1", "--fingerprint", "abc", "--limit", value)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("limit %q: expected %q, got %v", value, want, err)
		}
	}
}

func TestRedirectDoesNotForwardKey(t *testing.T) {
	t.Setenv("PORCUPINE_API_KEY", "example")
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("followed a redirect")
	}))
	defer other.Close()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer example" {
			t.Error("service key missing")
		}
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer s.Close()
	t.Setenv("PORCUPINE_URL", s.URL)
	if _, err := invokeCommand(t, "list-projects"); err == nil || !strings.Contains(err.Error(), "307") {
		t.Fatalf("expected HTTP 307, got %v", err)
	}
}

func TestStatusIsPublic(t *testing.T) {
	t.Setenv("PORCUPINE_API_KEY", "example")
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected status request")
		}
		io.WriteString(w, "ready")
	}))
	defer s.Close()
	t.Setenv("PORCUPINE_URL", s.URL)
	result, err := invokeCommand(t, "status")
	if err != nil || result != "ready" {
		t.Fatalf("unexpected status %q / %v", result, err)
	}
	t.Setenv("PORCUPINE_URL", "https://example.org/unusable-origin")
	result, err = invoke(t, s.URL, "status")
	if err != nil || result != "ready" {
		t.Fatalf("--url did not override PORCUPINE_URL: %q / %v", result, err)
	}
}

func TestCommandAPIErrorMessages(t *testing.T) {
	t.Setenv("PORCUPINE_API_KEY", "private-test-credential")
	atLimit := `{"error":"rejected"}`
	atLimit += strings.Repeat(" ", (64<<10)-len(atLimit))
	for _, tc := range []struct {
		name, contentType, body, message string
	}{
		{"porcupine", "application/json; charset=utf-8", `{"error":"name must contain 1 to 200 UTF-8 bytes"}`, "name must contain 1 to 200 UTF-8 bytes"},
		{"query recovery", "application/json", `{"error":"Unknown column","code":"unknown_column","field":"missing","hint":"Read get-event-schema."}`, "Unknown column [unknown_column] field: missing. Read get-event-schema."},
		{"safe recovery fields", "application/json", `{"error":"Rejected","code":"bad\u001b","field":"private-test-credential","hint":"Retry\nprivate-test-credential","token":"do not display"}`, "Rejected [bad ] field: [redacted]. Retry [redacted]"},
		{"problem", "application/problem+json", `{"title":"Invalid request","detail":"name is required"}`, "name is required"},
		{"problem title", "application/problem+json", `{"title":"Invalid request"}`, "Invalid request"},
		{"unicode", "application/json", `{"error":"Projet introuvable — Café"}`, "Projet introuvable — Café"},
		{"reflected secret", "application/json", `{"error":"Rejected private-test-credential","token":"private-test-credential"}`, "Rejected [redacted]"},
		{"terminal controls", "application/json", `{"error":"invalid\nname\u001b[31m\u202e value"}`, "invalid name [31m value"},
		{"gateway html", "text/html", "<html>private-test-credential</html>", ""},
		{"invalid json", "application/json", `{"error":"private-test-credential"`, ""},
		{"nonstring error", "application/json", `{"error":{"token":"private-test-credential"}}`, ""},
		{"other fields", "application/json", `{"token":"private-test-credential","title":"ignored"}`, ""},
		{"trailing data", "application/json", `{"error":"private-test-credential"} other`, ""},
		{"empty", "application/json", "", ""},
		{"whitespace", "application/json", `{"error":"\n\t"}`, ""},
		{"byte limit", "application/json", atLimit, "rejected"},
		{"oversized", "application/json", atLimit + " ", ""},
		{"rune limit", "application/json", `{"error":"` + strings.Repeat("é", 1024) + `"}`, strings.Repeat("é", 1024)},
		{"bounded message", "application/json", `{"error":"` + strings.Repeat("é", 1025) + `"}`, strings.Repeat("é", 1024) + "…"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(http.StatusBadRequest)
				io.WriteString(w, tc.body)
			}))
			defer server.Close()
			output, err := invoke(t, server.URL, "list-projects")
			want := "GET /api/v1/projects returned HTTP 400 (Bad Request)"
			if tc.message != "" {
				want += ": " + tc.message
			}
			if err == nil || err.Error() != want {
				t.Fatalf("want %q, got %v", want, err)
			}
			if output != "" {
				t.Fatalf("error response leaked to stdout: %q", output)
			}
		})
	}
}

func TestErrorBodyReadFailureKeepsHTTPStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, `{"error":"partial"}`)
	}))
	defer server.Close()
	_, err := invoke(t, server.URL, "status")
	if err == nil || err.Error() != "GET /readyz returned HTTP 503 (Service Unavailable)" {
		t.Fatalf("unexpected error: %v", err)
	}
}
