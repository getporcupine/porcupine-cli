package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/urfave/cli/v3"
)

func initCommand() *cli.Command {
	return &cli.Command{
		Name: "init", Usage: "Connect this directory to a project and install Codex and Claude skills",
		Description: "Run at the project root. With an account, use porcupine login, then porcupine init to resume or list projects. Select one with porcupine init --project ID. Without an account, an approved synthetic Cloud experiment can use porcupine init --trial. Both paths install project skills under .agents and .claude.",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "project", Usage: "Use this authorized project ID"},
			&cli.BoolFlag{Name: "trial", Usage: "Request a temporary Cloud project for synthetic local events only"},
			&cli.StringFlag{Name: "verify", Usage: "Check SQL delivery of this exact event name"},
			&cli.StringFlag{Name: "marker", Usage: "Unique test_marker property sent on this action"},
			&cli.BoolFlag{Name: "claim", Usage: "Open the trial claim page in your browser"},
			&cli.BoolFlag{Name: "show-link", Usage: "With --claim, reveal the secret link on a private terminal instead"},
		},
		Action: runInit,
	}
}

func runInit(ctx context.Context, c *cli.Command) error {
	origin, err := instanceOrigin(c)
	if err != nil {
		return err
	}
	if !setupOrigin.MatchString(origin) {
		return errors.New("use a plain API hostname for the project skill")
	}
	project, trial, claim := c.String("project"), c.Bool("trial"), c.Bool("claim")
	event, marker := c.String("verify"), c.String("marker")
	if c.IsSet("project") && !setupID.MatchString(project) {
		return errors.New("--project requires a project ID")
	}
	if c.IsSet("verify") || c.IsSet("marker") {
		if strings.TrimSpace(event) == "" || len(event) > 500 || !setupMarker.MatchString(marker) {
			return errors.New("use --verify EVENT with --marker and a unique test_marker (32 hex digits or a UUID)")
		}
	}
	modes := 0
	for _, enabled := range []bool{project != "", trial, claim, event != ""} {
		if enabled {
			modes++
		}
	}
	if modes > 1 || trial && origin != cloudOrigin || c.Bool("show-link") && !claim {
		return errors.New("choose --project, --trial (Cloud only), --verify with --marker, or --claim [--show-link]")
	}
	key, err := configuredAPIKey(c)
	if err != nil {
		return err
	}
	root, path, oauth, err := setupLocation(origin)
	if err != nil {
		return err
	}
	if rel, e := filepath.Rel(root, path); e == nil && filepath.IsLocal(rel) {
		return errors.New("the private Porcupine configuration must be outside the project")
	}
	unlock, err := lockSession(ctx, path)
	if err != nil {
		return err
	}
	defer unlock()
	state, err := loadSetup(path)
	if err != nil {
		return err
	}
	if state.Origin != "" && state.Origin != origin {
		return errors.New("this directory is already associated with another instance")
	}
	var expiredSkills [][]byte
	if project != "" && state.Project != "" && state.Project != project {
		if state.Session == "" || time.Now().Before(state.Expires) {
			return errors.New("this directory is already associated with another project")
		}
		expiredSkills = [][]byte{state.skill(), state.legacySkill()}
	}
	out := json.NewEncoder(c.Root().Writer)
	client := newNoRedirectClient(15 * time.Second)
	defer client.CloseIdleConnections()
	api := setupAPI{client, origin, key}
	if claim || event != "" {
		if state.Project == "" {
			return errors.New("run porcupine init first in the project directory")
		}
		if state.Session != "" {
			if err := state.checkTrial(); err != nil {
				return err
			}
			api = setupAPI{client, trialURL(), state.Session}
		}
		if claim {
			if state.Session == "" {
				return errors.New("this project has no trial to claim")
			}
			return state.openClaim(ctx, c.Bool("show-link"), c.Root().Writer, openLoginBrowser)
		}
		return api.verify(ctx, out, state.Project, event, marker)
	}
	if trial && state.Session == "" {
		if _, err := os.Lstat(oauth); err == nil || key != "" || state.Project != "" {
			return errors.New("already connected; use porcupine init and select an authorized project")
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if origin == cloudOrigin && state.Project == "" && state.Session == "" && key == "" && !trial && project == "" {
		if _, err := os.Lstat(oauth); errors.Is(err, os.ErrNotExist) {
			return errors.New("signed out of Porcupine Cloud. With an account, run porcupine login then porcupine init. For an approved synthetic local experiment without an account, run porcupine init --trial if enabled")
		}
	}
	state.Origin = origin
	if project != "" {
		state.Project = project
	}
	if trial || state.Session != "" && project == "" {
		if err := state.skills(root, false, nil); err != nil {
			return err
		}
		info, err := state.trialInfo(ctx, client, path)
		if err != nil {
			return err
		}
		if err := savePrivateJSON(path, state); err != nil {
			return err
		}
		return state.finish(out, root, path, info.API, info.Key, nil)
	}

	return api.connect(ctx, out, root, path, state.Project, expiredSkills)
}

func (api *setupAPI) connect(ctx context.Context, out *json.Encoder, root, path, project string, expiredSkills [][]byte) error {
	var available struct {
		Projects []struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Mode   string `json:"ingestion_mode"`
			Tenant string `json:"tenant_id"`
		} `json:"projects"`
	}
	if err := api.request(ctx, "/api/v1/projects", nil, &available); err != nil {
		return err
	}
	if project == "" {
		return out.Encode(available)
	}
	for _, p := range available.Projects {
		if p.ID != project {
			continue
		}
		var browser struct {
			Key string `json:"key"`
		}
		if p.Mode == "mixed" {
			if err := api.request(ctx, "/api/v1/projects/"+p.ID+"/client-ingestion-key", nil, &browser); err != nil {
				return err
			}
			if !browserKey.MatchString(browser.Key) {
				return errors.New("invalid public browser key")
			}
		} else if p.Mode != "server_only" {
			return errors.New("unknown project ingestion mode")
		}
		// A successful authorized lookup of the same project supersedes
		// the local trial secrets without changing the project's skill.
		owned := projectSetup{Origin: api.base, Project: p.ID}
		return owned.finish(out, root, path, api.base, browser.Key, expiredSkills)
	}
	return errors.New("project unavailable to this account; check the project ID and authorize it with porcupine login")
}

var (
	browserKey  = regexp.MustCompile(`^pc_ci_[A-Za-z0-9_-]+$`)
	setupMarker = regexp.MustCompile(`(?i)^([0-9a-f]{32}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$`)
)

func (s projectSetup) finish(out *json.Encoder, root, path, api, key string, expired [][]byte) error {
	if err := s.skills(root, false, expired); err != nil {
		return err
	}
	if err := s.skills(root, true, expired); err != nil {
		return err
	}
	if s.Session == "" {
		if err := savePrivateJSON(path, s); err != nil {
			return err
		}
	}
	var marker [16]byte
	rand.Read(marker[:])
	return out.Encode(struct {
		Project string    `json:"project_id"`
		API     string    `json:"api_url"`
		Key     string    `json:"browser_key,omitempty"`
		Trial   bool      `json:"trial"`
		Expires time.Time `json:"expires_at,omitzero"`
		Marker  string    `json:"test_marker"`
	}{s.Project, api, key, s.Session != "", s.Expires, fmt.Sprintf("%x", marker)})
}

type setupAPI struct {
	client *http.Client
	base   string
	token  string
}

func (a *setupAPI) request(ctx context.Context, path string, body any, result any) error {
	if a.token == "" {
		token, err := accessToken(ctx, a.base)
		if err != nil {
			return err
		}
		a.token = token
	}
	method := http.MethodGet
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		method, payload = http.MethodPost, bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, payload)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := a.client.Do(req)
	if err != nil {
		return errors.New("could not reach Porcupine; retry the same command")
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusGone && a.base == trialURL() {
		return errTrialEnded
	}
	if res.StatusCode == http.StatusTooManyRequests && a.base == trialURL() && res.Header.Get("Retry-After") == "1" {
		return errTrialBusy
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("Porcupine %s returned HTTP %d", path, res.StatusCode)
	}
	raw, err := readSetupResponse(res.Body, a.base, a.token)
	if err != nil || json.Unmarshal(raw, result) != nil {
		return errors.New("invalid Porcupine response")
	}
	return nil
}

// A proxy error can be returned with a successful HTTP status. Check the
// bounded response before emitting anything from a trial session.
func readSetupResponse(body io.Reader, base, token string) ([]byte, error) {
	const limit = 2 << 20
	raw, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil || len(raw) > limit || base == trialURL() && bytes.Contains(raw, []byte(token)) {
		return nil, errors.New("invalid Porcupine response")
	}
	return raw, nil
}

func (a *setupAPI) verify(ctx context.Context, out *json.Encoder, project, event, marker string) error {
	check, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	query := map[string]any{
		"sql":        "SELECT count(*) AS total FROM events WHERE event = $event AND json_extract_string(properties,CAST($path AS VARCHAR))=$marker",
		"parameters": map[string]string{"event": event, "path": "$.test_marker", "marker": marker},
	}
	for {
		var answer struct {
			Result struct {
				Data []struct {
					Total string `json:"total"`
				} `json:"data"`
			} `json:"result"`
		}
		err := a.request(check, "/api/v1/projects/"+project+"/query", query, &answer)
		if check.Err() != nil {
			break
		}
		if errors.Is(err, errTrialBusy) {
			if waitForProbe(check, time.Second) {
				continue
			}
			break
		}
		if err != nil {
			return err
		}
		if len(answer.Result.Data) != 1 {
			return errors.New("unexpected SQL result for test event")
		}
		switch answer.Result.Data[0].Total {
		case "1":
			return out.Encode(map[string]any{"project_id": project, "event": event, "test_marker": marker, "count": 1})
		case "0":
			if waitForProbe(check, 2*time.Second) {
				continue
			}
		default:
			return errors.New("expected exactly one matching delivered event; check for duplicate captures")
		}
		break
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.New("the marked action was not visible in SQL within 45s; check delivery before sending it again")
}
