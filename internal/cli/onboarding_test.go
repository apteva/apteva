package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestWizardProviderConnections(t *testing.T) {
	for _, tc := range []struct {
		name, slug, auth, field string
		models                  bool
	}{
		{"openai", "openai-api", "bearer", "token", true},
		{"anthropic", "anthropic-api", "api_key", "api_key", true},
		{"google", "gemini", "api_key", "api_key", false},
		{"fireworks", "fireworks", "bearer", "token", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer saved-key" {
					t.Error("wrong account")
				}
				path := r.Method + " " + r.URL.Path
				calls = append(calls, path)
				switch path {
				case "GET /api/projects":
					fmt.Fprint(w, `[{"id":"other"},{"id":"selected"}]`)
				case "POST /api/connections":
					var body map[string]any
					if json.NewDecoder(r.Body).Decode(&body) != nil {
						t.Error("invalid connection body")
					}
					creds, _ := body["credentials"].(map[string]any)
					if body["project_id"] != "selected" || body["app_slug"] != tc.slug || body["auth_type"] != tc.auth || body["auto_mcp"] != false || len(creds) != 1 || creds[tc.field] != "test-key" {
						t.Error("wrong project or catalog credentials")
					}
					fmt.Fprint(w, `{"id":91,"status":"active"}`)
				case "PATCH /api/connections/91/runtime-config":
					var patch map[string]string
					if json.NewDecoder(r.Body).Decode(&patch) != nil || len(patch) != 3 || patch["model_large"] == "" || patch["model_medium"] == "" || patch["model_small"] == "" {
						t.Error("missing or invalid tiers")
					}
					fmt.Fprint(w, `{}`)
				case "POST /api/instances":
					var body map[string]any
					var cfg map[string]string
					if json.NewDecoder(r.Body).Decode(&body) != nil {
						t.Error("invalid agent body")
					}
					raw, _ := body["config"].(string)
					if json.Unmarshal([]byte(raw), &cfg) != nil || cfg["default_provider"] != tc.name || body["project_id"] != "selected" || body["provider_id"] != nil || body["include_channels"] != true {
						t.Error("incorrect provider selection")
					}
					fmt.Fprint(w, `{"id":34,"status":"running"}`)
				default:
					t.Errorf("unexpected %s", path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			cfg := AptevaConfig{APIKey: "saved-key", ProjectID: "selected"}
			m := newSetupModel(newCoreClient(server.URL), &cfg)
			m.config = setupConfig{Provider: tc.name, APIKey: "test-key"}
			if err := m.applyConfig(); err != nil {
				t.Fatal(err)
			}
			want := "GET /api/projects,POST /api/connections,"
			if tc.models {
				want += "PATCH /api/connections/91/runtime-config,"
			}
			if strings.Join(calls, ",") != want+"POST /api/instances" || cfg.InstanceID != 34 {
				t.Fatalf("unexpected calls %v", calls)
			}
		})
	}
}

func TestWizardStopsOnFailure(t *testing.T) {
	for _, tc := range []struct {
		path   string
		status int
		body   string
	}{
		{"/projects", 403, "private"},
		{"/connections", 400, `{"detail":"private"}`},
		{"/connections", 200, `{"id":0}`},
		{"/connections", 200, `{"id":91,"status":"pending"}`},
		{"/connections/91/runtime-config", 502, "private"},
		{"/instances", 200, `{"id":9,"status":"stopped","warning":"private"}`},
		{"/instances", 200, `{}`},
		{"/instances", 500, "private"},
	} {
		t.Run(fmt.Sprintf("%s-%d", tc.path, tc.status), func(t *testing.T) {
			failed := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if failed {
					t.Errorf("continued to %s after failure", r.URL.Path)
				}
				path := strings.TrimPrefix(r.URL.Path, "/api")
				if path == tc.path {
					failed = true
					w.WriteHeader(tc.status)
					fmt.Fprint(w, tc.body)
					return
				}
				switch path {
				case "/projects":
					fmt.Fprint(w, `[{"id":"one"}]`)
				case "/connections":
					fmt.Fprint(w, `{"id":91}`)
				case "/connections/91/runtime-config":
					fmt.Fprint(w, `{}`)
				default:
					t.Error("unexpected request")
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			cfg := AptevaConfig{APIKey: "saved", InstanceID: 22}
			before := cfg
			m := newSetupModel(newCoreClient(server.URL), &cfg)
			m.config = setupConfig{Provider: "openai", APIKey: "private"}
			err := m.applyConfig()
			if !failed || err == nil || strings.Contains(err.Error(), "private") || cfg != before {
				t.Fatalf("unexpected failure handling: %v", err)
			}
		})
	}
}

func TestWizardRemoteAuth(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Setup-Token") != "" {
			t.Error("local setup token sent to remote")
		}
		switch r.URL.Path {
		case "/api/auth/me":
			if r.Header.Get("Authorization") != "Bearer working" {
				w.WriteHeader(401)
				return
			}
			fmt.Fprint(w, `{"user_id":42}`)
		case "/api/instances":
			fmt.Fprint(w, `[{"id":3,"project_id":"proj"}]`)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	c := newCoreClient("localhost:5280")
	c.setupToken = "local-only"
	cfg := AptevaConfig{Remote: true, ServerURL: s.URL}
	m := newSetupModel(c, &cfg)
	m.config.RemoteAPIKey = "invalid"
	if err := m.applyRemote(); !statusIs(err, 401) || cfg.APIKey != "" || c.setupToken == "" {
		t.Fatal("failed remote login changed local state")
	}
	m.config.RemoteAPIKey = "working"
	if err := m.applyRemote(); err != nil {
		t.Fatal(err)
	}
	if cfg.InstanceID != 3 || cfg.ProjectID != "proj" || cfg.UserID != 42 || c.setupToken != "" || c.base != s.URL {
		t.Fatal("incorrect remote account")
	}
}

func TestWizardBackAndSecretRendering(t *testing.T) {
	m := newSetupModel(newCoreClient("localhost:5280"), &AptevaConfig{})
	m.width, m.height = 110, 30
	m.step = stepCapabilities
	m.cursor = len(m.caps) - 1
	m.config.Provider = "google"
	v, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = v.(setupModel)
	m.input.SetValue("never-print-me")
	if m.step != stepAPIKey || providers[m.cursor].Name != "google" || strings.Contains(m.View(), "never-print-me") {
		t.Fatal("back navigation lost provider or exposed key")
	}
	m.input.Reset()
	t.Setenv("GOOGLE_API_KEY", "test-env")
	v, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = v.(setupModel)
	if m.config.APIKey != "test-env" || m.step != stepCapabilities {
		t.Fatal("advertised environment key ignored")
	}
}

func TestWizardLocalRegistrationAndLogin(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		login   string
		success bool
	}{
		{"existing", 200, `{"user_id":42}`, true},
		{"bad-password", 401, `{"error":"private"}`, false},
		{"mfa", 200, `{"mfa_required":true}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/auth/register" && r.Header.Get("X-Setup-Token") != "" {
					t.Error("unexpected bootstrap token")
				}
				switch r.URL.Path {
				case "/api/auth/register":
					if r.Header.Get("X-Setup-Token") != "one-time" {
						t.Error("missing setup token")
					}
					w.WriteHeader(403)
				case "/api/auth/login":
					http.SetCookie(w, &http.Cookie{Name: "session", Value: "temporary"})
					w.WriteHeader(tc.status)
					fmt.Fprint(w, tc.login)
				case "/api/auth/keys":
					cookie, err := r.Cookie("session")
					if !tc.success || err != nil || cookie.Value != "temporary" {
						t.Error("unexpected key creation")
					}
					fmt.Fprint(w, `{"key":"cli-key"}`)
				default:
					t.Errorf("unexpected %s", r.URL.Path)
				}
			}))
			defer s.Close()
			c := newCoreClient(s.URL)
			c.setupToken = "one-time"
			key, id, err := c.loginKey("local", "private", true)
			if tc.success {
				if err != nil || key != "cli-key" || id != 42 {
					t.Fatalf("login failed: %v", err)
				}
			} else if err == nil || key != "" || strings.Contains(err.Error(), "private") {
				t.Fatal("failed sign-in was not handled safely")
			}
		})
	}
}

func TestRuntimeMenuUsesAgentProject(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/connections/runtime":
			if r.URL.Query().Get("project_id") != "team & lab" {
				t.Error("unscoped list")
			}
			fmt.Fprint(w, `[
   {"role":"llm","provider_key":"openai","id":9,"project_id":"team & lab","runtime_config":{"model_large":"example","builtins":{"search":{"enabled":true}}},"builtin_capabilities":[{"name":"search"}]},
   {"role":"llm","provider_key":"other","id":10,"project_id":"different"},
   {"role":"voice","provider_key":"speech","id":11}
   ]`)
		case "/api/instances/5/config":
			if r.Method == "PUT" {
				var req struct {
					Providers []struct {
						Name    string
						Default bool
					}
				}
				if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Providers) != 1 || req.Providers[0].Name != "openai" || !req.Providers[0].Default {
					t.Error("invalid provider selection")
				}
				return
			}
			fmt.Fprint(w, `{"providers":[{"name":"openai","default":true},{"name":"openai-realtime","default":true}]}`)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	c := newCoreClient(s.URL)
	c.instancePrefix = "/instances/5"
	details, err := c.providerDetails("team & lab")
	if err != nil || len(details) != 1 || details[0].currentLarge != "example" || !details[0].isDefault || len(details[0].builtinTools) != 1 {
		t.Fatalf("incorrect provider list: %+v %v", details, err)
	}
	if err = c.setDefaultProvider("openai"); err != nil {
		t.Fatal(err)
	}
}
