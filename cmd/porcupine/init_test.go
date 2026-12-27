package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Exercise the actual commands and configuration directory in a child
// process so parallel tests never share credentials, endpoints, or cwd.
func TestProjectInit(t *testing.T) {
	t.Parallel()
	if os.Getenv("PORCUPINE_INIT_FIXTURE") != "1" {
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		dir, home := t.TempDir(), t.TempDir()
		cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestProjectInit$")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "PORCUPINE_INIT_FIXTURE=1", "PORCUPINE_API_KEY=", "PORCUPINE_URL=", "APPDATA="+home, "HOME="+home, "XDG_CONFIG_HOME="+home)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("init fixture: %v\n%s", err, output)
		}
		return
	}

	var starts, queries atomic.Int32
	var ended atomic.Bool
	expiry := time.Now().UTC().Add(time.Hour)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, path, _, err := setupLocation(cloudOrigin)
		if err != nil {
			t.Error(err)
			return
		}
		state, err := loadSetup(path)
		if err != nil {
			t.Error(err)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/trials/") {
			if state.Session == "" || r.Header.Get("Authorization") != "Bearer "+state.Session {
				t.Error("missing or unsaved trial credential")
			}
			if ended.Load() {
				http.Error(w, state.Session, http.StatusGone)
				return
			}
		} else if r.Header.Get("Authorization") != "Bearer owner" {
			t.Error("unexpected credential outside trial proxy")
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /api/trials/start":
			var body map[string]string
			if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 1 || body["claim_hash"] != fmt.Sprintf("%x", sha256.Sum256([]byte(state.Claim))) {
				t.Error("invalid claim binding")
			}
			if starts.Add(1) == 1 {
				http.Error(w, state.Session+state.Claim, http.StatusBadGateway)
				return
			}
			fallthrough
		case "GET /api/trials/status":
			json.NewEncoder(w).Encode(trialResponse{"first", expiry, trialURL(), "pc_ci_trial_example"})
		case "GET /api/trials/api/v1/projects/first/schema", "GET /api/trials/api/v1/projects/first/catalog":
			if r.URL.Query().Get("event") == "reflection" {
				json.NewEncoder(w).Encode(map[string]string{"reflected": state.Session})
				return
			}
			io.WriteString(w, `{"events":[]}`)
		case "POST /api/trials/api/v1/projects/first/query":
			var query struct {
				SQL    string            `json:"sql"`
				Params map[string]string `json:"parameters"`
			}
			if json.NewDecoder(r.Body).Decode(&query) != nil ||
				!strings.Contains(query.SQL, "event = $event") || !strings.Contains(query.SQL, "=$marker") ||
				query.Params["event"] != "signup_completed" || query.Params["path"] != "$.test_marker" || !setupMarker.MatchString(query.Params["marker"]) {
				t.Error("expected parameterized exact SQL verification")
			}
			switch n := queries.Add(1); n {
			case 1:
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
			case 4:
				w.WriteHeader(http.StatusTooManyRequests)
			default:
				fmt.Fprintf(w, `{"result":{"data":[{"total":"%d"}]}}`, n-1)
			}
		case "GET /api/v1/projects":
			io.WriteString(w, `{"projects":[{"id":"other","ingestion_mode":"server_only"},{"id":"first","ingestion_mode":"mixed"}]}`)
		case "GET /api/v1/projects/first/client-ingestion-key":
			io.WriteString(w, `{"key":"pc_ci_owner"}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	cloudOrigin, cloudPortal = server.URL, server.URL
	_, path, oauth, err := setupLocation(cloudOrigin)
	if err != nil {
		t.Fatal(err)
	}
	out, err := invoke(t, server.URL, "init")
	if err == nil || !strings.Contains(err.Error(), "porcupine login") || !strings.Contains(err.Error(), "porcupine init --trial") || out != "" || starts.Load() != 0 {
		t.Fatal("signed-out setup must explain both paths without starting a trial")
	}
	out, err = invoke(t, server.URL, "init", "--trial")
	state, e := loadSetup(path)
	if e != nil || state.Session == "" || state.Session == state.Claim || err == nil || strings.Contains(err.Error(), state.Session) || strings.Contains(err.Error(), state.Claim) || out != "" {
		t.Fatal("lost or exposed the pending reservation")
	}
	if info, e := os.Stat(path); e != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("trial secrets must stay private")
	}
	run := func(args ...string) string {
		t.Helper()
		out, e := invoke(t, server.URL, args...)
		if e != nil || strings.Contains(out, state.Claim) || strings.Contains(out, state.Session) {
			t.Fatalf("unexpected failure or secret disclosure in %s", args[0])
		}
		return out
	}
	fail := func(args ...string) {
		t.Helper()
		out, e := invoke(t, server.URL, args...)
		if e == nil || out != "" || strings.Contains(e.Error(), state.Claim) || strings.Contains(e.Error(), state.Session) {
			t.Fatalf("expected private failure in %s", args[0])
		}
	}
	var result struct {
		Marker string `json:"test_marker"`
	}
	out = run("init", "--trial")
	if json.Unmarshal([]byte(out), &result) != nil || !setupMarker.MatchString(result.Marker) || !strings.Contains(out, "pc_ci_trial_example") {
		t.Fatal("missing public setup information")
	}
	run("init")
	run("init", "--trial")
	after, e := loadSetup(path)
	if e != nil || after.Claim != state.Claim || after.Session != state.Session || starts.Load() != 2 {
		t.Fatal("ambiguous response caused a new reservation")
	}
	for _, base := range []string{".agents", ".claude"} {
		skill, e := os.ReadFile(filepath.Join(base, "skills", "porcupine", "SKILL.md"))
		if e != nil || !bytes.Equal(skill, after.skill()) || bytes.Contains(skill, []byte(state.Session)) || bytes.Contains(skill, []byte(state.Claim)) || bytes.Contains(skill, []byte("pc_ci_")) || !bytes.Contains(skill, []byte("porcupine docs search")) {
			t.Fatal("missing or unsafe skill")
		}
	}
	run("get-event-schema", "--id", "first")
	run("get-event-catalog", "--id", "first")
	fail("get-event-catalog", "--id", "first", "--event", "reflection")
	fail("get-event-schema", "--id", "other")
	fail("list-projects")
	fail("init", "--claim", "--show-link")
	fail("init", "--verify", "signup_completed")
	args := []string{"init", "--verify", "signup_completed", "--marker", result.Marker}
	if !strings.Contains(run(args...), `"count":1`) {
		t.Fatal("missing exact verification")
	}
	fail(args...)
	fail(args...)
	if queries.Load() != 4 {
		t.Fatal("retried a permanent trial limit")
	}
	ended.Store(true)
	fail("init", "--trial")
	fail("get-event-catalog", "--id", "first")
	if err := saveSession(oauth, oauthSession{Origin: cloudOrigin, Client: analyticsClient, Access: "owner", Refresh: "refresh", Expires: expiry, Scopes: []string{"events:read", "management:read"}}); err != nil {
		t.Fatal(err)
	}
	fail("init", "--project", "other")
	if !strings.Contains(run("init", "--project", "first"), "pc_ci_owner") {
		t.Fatal("missing owned project key")
	}
	owned, e := loadSetup(path)
	if e != nil || owned.Session != "" || owned.Claim != "" || owned.Project != "first" || !bytes.Equal(owned.skill(), after.skill()) {
		t.Fatal("incorrect transition after claim")
	}
	run("init")
	fail("init", "--trial")
	fail("init", "--claim")
	after.Expires = time.Now().Add(-time.Minute)
	if err := savePrivateJSON(path, after); err != nil {
		t.Fatal(err)
	}
	fail("init", "--trial")
	// An upgrade may leave one install on the previous template.
	if err := os.WriteFile(filepath.Join(".agents", "skills", "porcupine", "SKILL.md"), after.legacySkill(), 0644); err != nil {
		t.Fatal(err)
	}
	other := run("init", "--project", "other")
	if strings.Contains(other, "browser_key") || !strings.Contains(other, `"project_id":"other"`) {
		t.Fatal("expected expired trial replacement with the authorized server-only project")
	}
	if err := (projectSetup{Origin: cloudOrigin, Project: "other"}).skills(".", false, nil); err != nil {
		t.Fatal(err)
	}
	if starts.Load() != 2 {
		t.Fatal("unexpected trial restart")
	}
}

func TestInitClaimBrowser(t *testing.T) {
	t.Parallel()
	state := projectSetup{Claim: "private-example"}
	var output bytes.Buffer
	err := state.openClaim(t.Context(), false, &output, func(address string) {
		if strings.Contains(address, state.Claim) || !strings.HasPrefix(address, "http://127.0.0.1:") {
			t.Fatal("unsafe browser arguments")
		}
		client := newNoRedirectClient(time.Second)
		defer client.CloseIdleConnections()
		for i, target := range []string{address + "extra", address, address} {
			res, err := client.Get(target)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if i == 1 {
				if res.Header.Get("Location") != cloudPortal+"/claim#"+state.Claim || res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Referrer-Policy") != "no-referrer" {
					t.Fatal("unsafe claim redirect")
				}
			} else if res.StatusCode != 404 || res.Header.Get("Location") != "" {
				t.Fatal("unexpected redirect or replay")
			}
		}
	})
	if err != nil || output.Len() != 0 {
		t.Fatal("claim failed or secret printed")
	}
}

func TestInitPreservesLocalFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	state := projectSetup{Origin: cloudOrigin, Project: "example"}
	if err := state.skills(dir, true, nil); err != nil {
		t.Fatal(err)
	}
	if err := (projectSetup{Origin: cloudOrigin}).skills(dir, false, nil); err == nil {
		t.Fatal("permitted a new trial over an existing skill")
	}
	file := filepath.Join(dir, ".claude", "skills", "porcupine", "SKILL.md")
	if err := os.WriteFile(file, []byte("personal edits"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := state.skills(dir, true, nil); err == nil {
		t.Fatal("overwrote a custom skill")
	}
	if runtime.GOOS != "windows" {
		dir = t.TempDir()
		if err := os.Symlink(t.TempDir(), filepath.Join(dir, ".agents")); err != nil {
			t.Fatal(err)
		}
		if err := state.skills(dir, false, nil); err == nil {
			t.Fatal("followed a foreign symlink")
		}
	}
	state.Expires = time.Now().Add(-time.Minute)
	if !errors.Is(state.checkTrial(), errTrialEnded) {
		t.Fatal("accepted expired trial")
	}
}

func TestBundledSkillSetup(t *testing.T) {
	t.Parallel()
	for _, want := range []string{"porcupine login", "porcupine init --project PROJECT_ID", "porcupine init --trial", "explicitly approved", "synthetic events", "same session"} {
		if !bytes.Contains(bundledSkill(), []byte(want)) {
			t.Errorf("missing setup guidance %q", want)
		}
	}
}

func TestScopedSkillUpgrade(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	state := projectSetup{Origin: "https://analytics.example", Project: "example"}
	if err := state.skills(dir, true, nil); err != nil {
		t.Fatal(err)
	}
	for _, skill := range [][]byte{bundledSkill(), state.skill()} {
		for _, want := range []string{"HTTP API", "CLI + skill", "MCP", "ask before switching", "reuse a working connection", "terminal or coding chat", "even for analytics", "chat without a shell", "at runtime"} {
			if !bytes.Contains(skill, []byte(want)) {
				t.Errorf("missing %q in %s", want, skill)
			}
		}
	}
	for _, want := range []string{"--url " + state.Origin, "project_id \"example\"", "synthetic local tests", "/api/v1", "/mcp"} {
		if !bytes.Contains(state.skill(), []byte(want)) {
			t.Errorf("missing %q", want)
		}
	}
	path := filepath.Join(dir, ".agents", "skills", "porcupine", "SKILL.md")
	legacy := state.legacySkill()
	for _, protected := range [][]byte{
		append(bytes.Clone(legacy), ' '),
		(projectSetup{Origin: cloudOrigin, Project: state.Project}).legacySkill(),
		(projectSetup{Origin: state.Origin, Project: "different"}).legacySkill(),
	} {
		if err := os.WriteFile(path, protected, 0644); err != nil {
			t.Fatal(err)
		}
		if err := state.skills(dir, true, nil); err == nil {
			t.Fatal("accepted edited or unrelated skill")
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, protected) {
			t.Fatal("changed protected skill")
		}
	}
	if err := os.WriteFile(path, legacy, 0644); err != nil {
		t.Fatal(err)
	}
	for _, install := range []bool{false, true} {
		if err := state.skills(dir, install, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, state.skill()) {
		t.Fatal("failed to upgrade scoped skill")
	}
}
