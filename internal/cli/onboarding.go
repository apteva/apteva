package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Never surface raw provider responses. A failed credential probe may echo a secret.
type apiStatusError struct {
	method, path string
	status       int
}

func (e *apiStatusError) Error() string {
	return fmt.Sprintf("%s %s returned HTTP %d (%s)", e.method, e.path, e.status, http.StatusText(e.status))
}
func statusIs(err error, status int) bool {
	var e *apiStatusError
	return errors.As(err, &e) && e.status == status
}

// requestJSON is used for control-plane operations where an HTTP failure
// must stop the wizard before it starts the next step.
func (c *coreClient) requestJSON(method, path string, body, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.apiBase()+path, r)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	// Connection probes and starting Core can take longer than a normal UI read.
	hc := *c.client
	if method != "GET" && hc.Timeout < 60*time.Second {
		hc.Timeout = 60 * time.Second
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &apiStatusError{method, req.URL.Path, resp.StatusCode}
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("invalid response from %s: %w", req.URL.Path, err)
	}
	return nil
}

func (c *coreClient) currentUser() (int64, error) {
	var me struct {
		UserID int64 `json:"user_id"`
	}
	if err := c.requestJSON("GET", "/auth/me", nil, &me); err != nil {
		return 0, err
	}
	if me.UserID <= 0 {
		return 0, errors.New("server returned no account ID")
	}
	return me.UserID, nil
}

func (c *coreClient) loginKey(email, password string, local bool) (string, int64, error) {
	body, _ := json.Marshal(map[string]string{"email": email, "password": password})
	hc := *c.client
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	name := "cli-remote"
	if local {
		name = "cli"
		req, err := http.NewRequest("POST", c.apiBase()+"/auth/register", bytes.NewReader(body))
		if err != nil {
			return "", 0, err
		}
		req.Header.Set("Content-Type", "application/json")
		if c.setupToken != "" {
			req.Header.Set("X-Setup-Token", c.setupToken)
		}
		resp, err := hc.Do(req)
		if err != nil {
			return "", 0, fmt.Errorf("register: %w", err)
		}
		resp.Body.Close()
		// Registration is locked after setup. Existing users can still sign in.
		if resp.StatusCode >= 300 && resp.StatusCode != 409 && resp.StatusCode != 403 {
			return "", 0, fmt.Errorf("registration failed (HTTP %d)", resp.StatusCode)
		}
	}
	resp, err := hc.Post(c.apiBase()+"/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", 0, fmt.Errorf("sign-in failed (HTTP %d). Check your username and password", resp.StatusCode)
	}
	var login struct {
		UserID int64 `json:"user_id"`
		MFA    bool  `json:"mfa_required"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&login); err != nil {
		return "", 0, errors.New("invalid login response")
	}
	if login.MFA {
		return "", 0, errors.New("this account requires MFA. Sign in through the dashboard and use an API key")
	}
	var session *http.Cookie
	for _, cookie := range resp.Cookies() {
		if cookie.Name == "session" && cookie.Value != "" {
			session = cookie
		}
	}
	if session == nil || login.UserID <= 0 {
		return "", 0, errors.New("incomplete login response")
	}
	keyBody, _ := json.Marshal(map[string]string{"name": name})
	req, err := http.NewRequest("POST", c.apiBase()+"/auth/keys", bytes.NewReader(keyBody))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(session)
	keyResp, err := hc.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer keyResp.Body.Close()
	if keyResp.StatusCode >= 300 {
		return "", 0, fmt.Errorf("could not create CLI key (HTTP %d)", keyResp.StatusCode)
	}
	var result struct {
		Key string `json:"key"`
	}
	if json.NewDecoder(keyResp.Body).Decode(&result) != nil || result.Key == "" {
		return "", 0, errors.New("server returned no CLI key")
	}
	return result.Key, login.UserID, nil
}

func (c *coreClient) setupProject(selected string) (string, error) {
	type project struct {
		ID string `json:"id"`
	}
	var projects []project
	if err := c.requestJSON("GET", "/projects", nil, &projects); err != nil {
		return "", err
	}
	if selected != "" {
		for _, p := range projects {
			if p.ID == selected {
				return selected, nil
			}
		}
		return "", errors.New("the selected project is no longer available")
	}
	var p project
	if len(projects) > 0 {
		p = projects[0]
	} else if err := c.requestJSON("POST", "/projects", map[string]string{"name": "Default"}, &p); err != nil {
		return "", err
	}
	if p.ID == "" {
		return "", errors.New("server returned no project ID")
	}
	return p.ID, nil
}

func (m *setupModel) applyConfig() error {
	c := *m.client
	cfg := *m.aptevaCfg
	p := getProviderByName(m.config.Provider)
	if p == nil || strings.TrimSpace(m.config.APIKey) == "" {
		return errors.New("choose a provider and enter an API key")
	}
	if cfg.APIKey == "" {
		key, user, err := c.loginKey(m.config.AccountEmail, m.config.AccountPassword, true)
		if err != nil {
			return err
		}
		cfg.AccountEmail = m.config.AccountEmail
		cfg.APIKey, cfg.UserID = key, user
	}
	c.apiKey = cfg.APIKey
	project, err := c.setupProject(cfg.ProjectID)
	if err != nil {
		return fmt.Errorf("select project: %w", err)
	}
	cfg.ProjectID = project
	cfg.AccountPassword = ""
	cfg.Capabilities = Capabilities{
		Tools: m.config.Tools, Browser: m.config.Computer, Integrations: m.config.Integrations,
		Telegram: m.config.Telegram, Projects: m.config.Projects,
	}
	// Local Chrome is a local capability and has no catalog credential.
	if m.config.Computer && m.config.ComputerType == "browserbase" {
		_, err = c.createConnection(project, "browserbase", "browserbase", "api_key", map[string]string{"api_key": m.config.BrowserbaseKey, "project_id": m.config.BrowserbasePID})
		if err != nil {
			return fmt.Errorf("connect Browserbase: %w", err)
		}
	}
	if err = c.addProvider(project, p, m.config.APIKey); err != nil {
		return err
	}
	config, _ := json.Marshal(map[string]string{"default_provider": p.Name})
	var agent struct {
		ID      int64  `json:"id"`
		Warning string `json:"warning"`
		Status  string `json:"status"`
	}
	// The terminal needs its reply channel even when Conversations isn't installed.
	err = c.requestJSON("POST", "/instances", map[string]any{
		"name": "default", "project_id": project, "directive": m.config.Directive,
		"include_channels": true, "mode": "autonomous", "config": string(config),
	}, &agent)
	if err != nil {
		return fmt.Errorf("connection saved but agent creation failed: %w", err)
	}
	if agent.ID <= 0 {
		return errors.New("server returned no agent ID")
	}
	if agent.Warning != "" || agent.Status == "stopped" {
		return fmt.Errorf("agent %d was created but could not start. Check its provider in the dashboard", agent.ID)
	}
	cfg.InstanceID = agent.ID
	c.setupToken = ""
	*m.client = c
	*m.aptevaCfg = cfg
	return nil
}

func (m *setupModel) applyRemote() error {
	base := strings.TrimRight(m.config.RemoteURL, "/")
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("invalid remote server URL")
	}
	c := *m.client
	c.base, c.setupToken, c.apiKey = base, "", m.config.RemoteAPIKey
	if c.apiKey == "" {
		c.apiKey, _, err = c.loginKey(m.config.RemoteEmail, m.config.RemotePass, false)
		if err != nil {
			return err
		}
	}
	user, err := c.currentUser()
	if err != nil {
		return fmt.Errorf("verify remote account: %w", err)
	}
	var instances []struct {
		ID        int64  `json:"id"`
		ProjectID string `json:"project_id"`
	}
	if err = c.requestJSON("GET", "/instances", nil, &instances); err != nil {
		return err
	}
	cfg := AptevaConfig{Remote: true, ServerURL: base, APIKey: c.apiKey, UserID: user, ServerPort: m.aptevaCfg.ServerPort}
	if len(instances) > 0 {
		cfg.InstanceID = instances[0].ID
		cfg.ProjectID = instances[0].ProjectID
	}
	*m.aptevaCfg = cfg
	*m.client = c
	return nil
}
