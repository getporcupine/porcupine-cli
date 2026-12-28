package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func readTestOAuthSession(t *testing.T, path string) oauthSession {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var session oauthSession
	if err := json.Unmarshal(data, &session); err != nil {
		t.Fatal(err)
	}
	return session
}

func TestLocalLoginAndRotatingRefresh(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, client, scope string }{
		{"reader", analyticsClient, oauthScope(analyticsClient)},
		{"contributor", analyticsClient, "events:read events:write imports:write"},
		{"instance-admin", adminClient, oauthScope(adminClient)},
		{"tenant-admin", tenantAdminClient, oauthScope(tenantAdminClient)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clientID := tc.client
			scopes := strings.Fields(tc.scope)
			var challenge atomic.Value
			var refreshes atomic.Int32
			var origin string
			issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/oauth/authorize":
					q := r.URL.Query()
					if q.Get("client_id") != clientID || q.Get("scope") != tc.scope || q.Get("resource") != origin+"/api/v1" || q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" || len(q.Get("state")) < 40 {
						t.Error("incorrect authorization parameters")
					}
					challenge.Store(q.Get("code_challenge"))
					v := url.Values{"state": {q.Get("state")}, "iss": {origin}, "code": {"test-code"}}
					if tc.name == "reader" {
						checkInvalidCallbacks(t, q.Get("redirect_uri"), v)
					}
					http.Redirect(w, r, q.Get("redirect_uri")+"?"+v.Encode(), http.StatusFound)
				case "/oauth/token":
					if err := r.ParseForm(); err != nil {
						t.Error(err)
						return
					}
					if r.Method != "POST" || r.PostForm.Get("client_id") != clientID || r.PostForm.Get("resource") != origin+"/api/v1" || r.PostForm.Has("client_secret") {
						t.Error("incorrect token request")
					}
					access, refresh, expires := "issued", "refresh1", 900
					switch r.PostForm.Get("grant_type") {
					case "authorization_code":
						hash := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
						if r.PostForm.Get("code") != "test-code" || challenge.Load() != base64.RawURLEncoding.EncodeToString(hash[:]) {
							t.Error("invalid PKCE")
						}
					case "refresh_token":
						if r.PostForm.Get("refresh_token") != "refresh1" || refreshes.Add(1) != 1 {
							t.Error("refresh token reused")
						}
						access, refresh = "renewed", "refresh2"
					default:
						t.Error("unexpected grant")
					}
					json.NewEncoder(w).Encode(map[string]any{"access_token": access, "refresh_token": refresh, "scope": tc.scope, "expires_in": expires, "token_type": "Bearer", "resource": origin + "/api/v1"})
				default:
					t.Error("unexpected request")
					http.NotFound(w, r)
				}
			}))
			defer issuer.Close()
			origin = issuer.URL
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "session.json")
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			err = browserProviderLogin(ctx, origin, builtinProvider(origin), clientID, scopes, path, listener, func(address string) {
				res, err := http.Get(address)
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				if res.StatusCode != 200 {
					t.Fatal("callback returned", res.StatusCode)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			if runtime.GOOS != "windows" {
				st, err := os.Stat(path)
				if err != nil || st.Mode().Perm()&0077 != 0 {
					t.Fatal("unprotected token store")
				}
			}
			if got, err := storedAccessToken(ctx, origin, path); got != "issued" || err != nil {
				t.Fatal("fresh token was not reused:", err)
			}
			if _, err := storedAccessToken(ctx, cloudOrigin, path); err == nil {
				t.Fatal("cross-origin access returned a token")
			}
			session := readTestOAuthSession(t, path)
			session.Expires = time.Now().Add(-time.Minute)
			if err = saveSession(path, session); err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			for range 4 {
				wg.Go(func() {
					if got, err := storedAccessToken(ctx, origin, path); err != nil || got != "renewed" {
						t.Error("expired token not renewed:", err)
					}
				})
			}
			wg.Wait()
			if refreshes.Load() != 1 {
				t.Fatal("wrong number of refreshes")
			}
			session = readTestOAuthSession(t, path)
			if session.Refresh != "refresh2" || session.Client != clientID || strings.Join(session.Scopes, " ") != tc.scope {
				t.Fatal("rotation was not persisted")
			}
		})
	}
}

func checkInvalidCallbacks(t *testing.T, redirect string, values url.Values) {
	t.Helper()
	callback := redirect + "?" + values.Encode()
	for i, tc := range []struct{ method, address, host string }{
		{"POST", callback, ""},
		{"GET", callback, "other.example"},
		{"GET", strings.Replace(callback, "/callback?", "/wrong?", 1), ""},
		{"GET", callback + "&extra=%zz", ""},
		{"GET", callback + "&iss=second", ""},
		{"GET", callback + "&state=second", ""},
		{"GET", callback + "&code=second", ""},
		{"GET", strings.Replace(callback, "state=", "state=wrong", 1), ""},
		{"GET", strings.Replace(callback, "iss=", "iss=wrong", 1), ""},
	} {
		req, err := http.NewRequest(tc.method, tc.address, nil)
		if err != nil {
			t.Error(err)
			return
		}
		if tc.host != "" {
			req.Host = tc.host
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Error(err)
			return
		}
		res.Body.Close()
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("invalid callback %d returned %d", i, res.StatusCode)
		}
	}
}

func TestTokenEndpointRejectsUnsafeResponses(t *testing.T) {
	for _, kind := range []string{"wrong-resource", "missing-resource", "missing-refresh", "missing-scope", "expanded-scope", "expanded-project-scope", "expired", "missing-access", "wrong-type", "invalid-grant", "unauthorized", "unavailable", "redirect"} {
		t.Run(kind, func(t *testing.T) {
			leaked := false
			attacker := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leaked = true }))
			defer attacker.Close()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reply := map[string]any{"expires_in": 900, "token_type": "Bearer", "resource": "http://" + r.Host + "/api/v1", "scope": "events:read", "access_token": "secret-in-body", "refresh_token": "secret-in-body"}
				switch kind {
				case "wrong-resource":
					reply["resource"] = "https://other.example/api/v1"
				case "missing-resource":
					delete(reply, "resource")
				case "missing-refresh":
					delete(reply, "refresh_token")
				case "missing-scope":
					delete(reply, "scope")
				case "expanded-scope":
					reply["scope"] = "instance:admin"
				case "expanded-project-scope":
					reply["scope"] = "events:read events:write"
				case "expired":
					reply["expires_in"] = 0
				case "missing-access":
					delete(reply, "access_token")
				case "wrong-type":
					reply["token_type"] = "Basic"
				case "unauthorized":
					http.Error(w, "secret-in-body", 401)
					return
				case "unavailable":
					http.Error(w, "secret-in-body", 503)
					return
				case "invalid-grant":
					http.Error(w, "secret-in-body", 400)
					return
				case "redirect":
					http.Redirect(w, r, attacker.URL, 307)
					return
				}
				json.NewEncoder(w).Encode(reply)
			}))
			defer server.Close()
			_, err := exchangeProviderToken(context.Background(), server.URL, builtinProvider(server.URL), analyticsClient, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"secret-in-body"}}, strings.Fields(oauthScope(analyticsClient)))
			if err == nil || strings.Contains(err.Error(), "secret-in-body") || leaked {
				t.Fatal("unexpected token response accepted or secret disclosed")
			}
			wantLogin := kind == "invalid-grant" || kind == "unauthorized"
			if strings.Contains(err.Error(), "run porcupine login again") != wantLogin {
				t.Fatalf("incorrect recovery advice: %v", err)
			}
		})
	}
}

func TestLoginAdministratorModes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		admin, tenant bool
		client, scope string
	}{
		{true, false, adminClient, "instance:admin"},
		{false, true, tenantAdminClient, "tenant:admin"},
	} {
		client, scopes, err := loginOptions(tc.admin, tc.tenant, "")
		if err != nil || client != tc.client || len(scopes) != 1 || scopes[0] != tc.scope {
			t.Fatalf("expected %s with %s, got %s %v %v", tc.client, tc.scope, client, scopes, err)
		}
	}
	_, err := invoke(t, "http://127.0.0.1:8080", "login", "--admin", "--tenant-admin")
	if err == nil || !strings.Contains(err.Error(), "cannot combine") {
		t.Fatalf("combined administrator modes were not rejected: %v", err)
	}
}

func TestLoginClientIDSelection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, url, builtin, configured, want, errorText string
		external                                        bool
	}{
		{name: "Cloud reader", url: "https://api.getporcupine.eu", builtin: analyticsClient, external: true, want: "porcupine-cloud-cli"},
		{name: "Cloud tenant administrator", url: "https://API.GETPORCUPINE.EU:443/", builtin: tenantAdminClient, external: true, want: "porcupine-cloud-cli"},
		{name: "Cloud instance administrator", url: "https://api.getporcupine.eu", builtin: adminClient, external: true, errorText: "--tenant-admin"},
		{name: "Cloud client override", url: "https://api.getporcupine.eu", builtin: adminClient, configured: "custom-cli", external: true, want: "custom-cli"},
		{name: "loopback builtin", url: "http://127.0.0.1:8080", builtin: adminClient, want: adminClient},
		{name: "custom origin external", url: "https://analytics.example.com", builtin: analyticsClient, external: true, errorText: "--client-id"},
		{name: "custom origin external client", url: "https://analytics.example.com", builtin: analyticsClient, configured: "custom-cli", external: true, want: "custom-cli"},
		{name: "Cloud hostname with a different port", url: "https://api.getporcupine.eu:8443", builtin: analyticsClient, external: true, errorText: "--client-id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			origin, err := parseInstanceOrigin(tc.url)
			if err != nil {
				t.Fatal(err)
			}
			id, err := loginClientID(origin, oauthProvider{External: tc.external}, tc.builtin, tc.configured)
			if tc.errorText != "" {
				if err == nil || !strings.Contains(err.Error(), tc.errorText) {
					t.Fatalf("expected an error mentioning %s, got %v", tc.errorText, err)
				}
				return
			}
			if err != nil || id != tc.want {
				t.Fatalf("expected %q, got %q and %v", tc.want, id, err)
			}
		})
	}
}

func TestProjectLoginScopeSelection(t *testing.T) {
	t.Parallel()
	longest := "events:" + strings.Repeat("x", 57)
	maxScopes := strings.Repeat("events:read ", 31) + longest
	if _, err := projectLoginScopes(maxScopes); err != nil {
		t.Fatalf("valid scope limits rejected: %v", err)
	}
	for _, raw := range []string{"events:write,events:read,imports:write", "events:write events:read imports:write events:read"} {
		client, scopes, err := loginOptions(false, false, raw)
		if err != nil || client != analyticsClient || strings.Join(scopes, " ") != "events:read events:write imports:write" {
			t.Fatalf("project scope selection failed: %s %v %v", client, scopes, err)
		}
	}
	for _, raw := range []string{"instance:admin", "tenant:admin", "events:read tenant:admin", "events:read?x=y", " ", ",,", longest + "x", maxScopes + " events:write"} {
		if _, _, err := loginOptions(false, false, raw); err == nil {
			t.Fatalf("unsafe project login scope accepted: %q", raw)
		}
	}
	for _, mode := range []string{"--admin", "--tenant-admin"} {
		if _, err := invoke(t, "http://127.0.0.1:8080", "login", mode, "--scopes", "events:read"); err == nil || !strings.Contains(err.Error(), "cannot combine") {
			t.Fatalf("combined scope and role login accepted: %v", err)
		}
	}
}
