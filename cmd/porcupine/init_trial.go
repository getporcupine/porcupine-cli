package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"time"
)

var cloudPortal = "https://app.getporcupine.eu"

func trialURL() string { return cloudPortal + "/api/trials" }

var errTrialBusy = errors.New("trial busy (HTTP 429); retry the same command shortly")
var errTrialEnded = errors.New("trial expired or claimed; run porcupine login then porcupine init --project ID for an authorized project, keeping the same ID after claim")

func (s projectSetup) checkTrial() error {
	if !time.Now().Before(s.Expires) {
		return errTrialEnded
	}
	return nil
}

type trialResponse struct {
	Project string    `json:"project_id"`
	Expires time.Time `json:"expires_at"`
	API     string    `json:"api_url"`
	Key     string    `json:"capture_key"`
}

func (s *projectSetup) trialInfo(ctx context.Context, client *http.Client, path string) (trialResponse, error) {
	var info trialResponse
	if s.Session == "" {
		var err error
		if s.Session, err = oauthRandom(); err != nil {
			return info, err
		}
		if s.Claim, err = oauthRandom(); err != nil {
			return info, err
		}
		// Commit both secrets before the first network call. An ambiguous
		// response is retried using this same reservation.
		if err = savePrivateJSON(path, s); err != nil {
			return info, err
		}
	}
	api := setupAPI{client, trialURL(), s.Session}
	if s.Project == "" {
		body := map[string]string{"claim_hash": fmt.Sprintf("%x", sha256.Sum256([]byte(s.Claim)))}
		if err := api.request(ctx, "/start", body, &info); err != nil {
			return info, err
		}
	} else {
		if err := s.checkTrial(); err != nil {
			return info, err
		}
		if err := api.request(ctx, "/status", nil, &info); err != nil {
			return info, err
		}
	}
	if info.API != trialURL() || !setupID.MatchString(info.Project) || !browserKey.MatchString(info.Key) || info.Expires.IsZero() ||
		s.Project != "" && (s.Project != info.Project || !s.Expires.Equal(info.Expires)) {
		return info, errors.New("invalid or mismatched Porcupine trial")
	}
	s.Project, s.Expires = info.Project, info.Expires
	return info, s.checkTrial()
}

// A trial session is never an engine credential. Only these reads on the
// bound project use the Cloud proxy. Other operations retain normal auth.
func trialAccess(origin, op, project string) (string, error) {
	if origin != cloudOrigin || (op != "get-event-schema" && op != "get-event-catalog" && op != "query-events") {
		return "", nil
	}
	_, path, _, err := setupLocation(origin)
	if err != nil {
		return "", err
	}
	state, err := loadSetup(path)
	if err != nil || state.Project != project || state.Session == "" {
		return "", err
	}
	return state.Session, state.checkTrial()
}

// Open a one-use localhost redirect so that the claim secret never appears
// in the browser launcher's process arguments, CLI output or HTTP request.
func (s projectSetup) openClaim(ctx context.Context, show bool, w io.Writer, open func(string)) error {
	link := cloudPortal + "/claim#" + s.Claim
	if show {
		f, ok := w.(*os.File)
		if !ok {
			return errors.New("show the link only on a private terminal")
		}
		if info, err := f.Stat(); err != nil || info.Mode()&os.ModeCharDevice == 0 {
			return errors.New("refusing to redirect the private claim link")
		}
		_, err := fmt.Fprintln(w, link)
		return err
	}
	nonce, err := oauthRandom()
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	host := listener.Addr().String()
	var used atomic.Bool
	done := make(chan struct{})
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, MaxHeaderBytes: 8192}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host || r.Method != http.MethodGet || r.RequestURI != "/"+nonce || used.Swap(true) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Location", link)
		w.WriteHeader(http.StatusFound)
		close(done)
	})
	go server.Serve(listener)
	defer server.Close()
	open("http://" + host + "/" + nonce)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(30 * time.Second):
		return errors.New("could not open a browser; on a private interactive terminal use porcupine init --claim --show-link")
	case <-done:
		stop, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return server.Shutdown(stop)
	}
}
