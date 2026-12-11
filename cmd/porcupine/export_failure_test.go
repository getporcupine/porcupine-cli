package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestExportFailureStatusCommand(t *testing.T) {
	t.Parallel()
	if origin := os.Getenv("PORCUPINE_EXPORT_TEST_ORIGIN"); origin != "" {
		out, err := invoke(t, origin, "get-event-export", "--id", "test-project", "--export-id", "test-export")
		if err != nil {
			os.Exit(1)
		}
		_, _ = io.WriteString(os.Stdout, out)
		os.Exit(0)
	}
	message := "No analytical engine memory is available. Run on a dedicated jobs worker."
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/projects/test-project/exports/test-export" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("unexpected export status request")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"state": "failed", "error": "export_memory_admission", "error_message": message,
		})
	}))
	t.Cleanup(server.Close)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestExportFailureStatusCommand$")
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "PORCUPINE_API_KEY=") && !strings.HasPrefix(entry, "PORCUPINE_EXPORT_TEST_ORIGIN=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "PORCUPINE_API_KEY=fixture", "PORCUPINE_EXPORT_TEST_ORIGIN="+server.URL)
	var output bytes.Buffer
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	var response map[string]string
	if err := json.Unmarshal(output.Bytes(), &response); err != nil || response["error"] != "export_memory_admission" || response["error_message"] != message {
		t.Fatal("CLI lost failure diagnostics")
	}
}
