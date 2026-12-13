package cli

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Exercise the actual wizard against Server and Core. The isolated catalog
// uses the real runtime credential mapping without contacting a model provider.
func TestStartupFlow(t *testing.T) {
	if os.Getenv("RUN_STARTUP_TEST") == "" {
		t.Skip("set RUN_STARTUP_TEST=1 to run (starts real server + core)")
	}
	t.Chdir(filepath.Join("..", ".."))
	server, core := findServerBinary(""), findCoreBinary("")
	if server == "" || core == "" {
		t.Fatal("set APTEVA_SERVER_BIN and APTEVA_CORE_BIN")
	}
	home := t.TempDir()
	t.Setenv("APTEVA_HOME", home)
	catalog := filepath.Join(home, "catalog")
	if err := os.Mkdir(catalog, 0700); err != nil {
		t.Fatal(err)
	}
	const fixture = `{"slug":"openai-api","name":"OpenAI","base_url":"http://127.0.0.1:1","auth":{"types":["bearer"],"credential_fields":[{"name":"token"}]},"runtime":{"role":"llm","provider_key":"openai","env":{"OPENAI_API_KEY":"{{credentials.token}}"}}}`
	if err := os.WriteFile(filepath.Join(catalog, "openai-api.json"), []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_, port, _ := net.SplitHostPort(addr)
	listener.Close()
	token := randomHex(24)
	cmd := exec.Command(server)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "APTEVA_HOME=" + home, "PORT=" + port, "APTEVA_BIND=127.0.0.1", "DATA_DIR=" + home, "DB_PATH=" + filepath.Join(home, "apteva.db"), "CORE_CMD=" + core, "APPS_DIR=" + catalog, "APTEVA_REGISTRATION=setup", "APTEVA_SETUP_TOKEN=" + token, "APTEVA_BOOT_META_AGENTS=0", "QUIET=1"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cmd.Process.Signal(os.Interrupt)
		timer := time.AfterFunc(5*time.Second, func() { cmd.Process.Kill() })
		defer timer.Stop()
		cmd.Wait()
	}()
	c := newCoreClient(addr)
	c.setupToken = token
	if err := waitForHealth(c, 15*time.Second); err != nil {
		t.Fatal(err)
	}
	cfg := AptevaConfig{}
	m := newSetupModel(c, &cfg)
	m.config = setupConfig{AccountEmail: "cli-test", AccountPassword: randomHex(16), Provider: "openai", APIKey: "test-key", Directive: "Test agent"}
	if err := m.applyConfig(); err != nil {
		t.Fatal(err)
	}
	if cfg.APIKey == "" || cfg.UserID <= 0 || cfg.ProjectID == "" || cfg.InstanceID <= 0 || cfg.AccountPassword != "" {
		t.Fatal("incomplete or unsafe CLI config")
	}
	if id, err := c.currentUser(); err != nil || id != cfg.UserID {
		t.Fatalf("saved key not usable: %v", err)
	}
	c.instancePrefix = fmt.Sprintf("/instances/%d", cfg.InstanceID)
	defer c.requestJSON("POST", c.instancePrefix+"/stop", nil, nil)
	if err := waitForHealth(c, 15*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := c.requestJSON("GET", c.instancePrefix+"/threads", nil, new(json.RawMessage)); err != nil {
		t.Fatal(err)
	}
	details, err := c.providerDetails(cfg.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if len(details) != 1 || details[0].ptype != "openai" || !details[0].isDefault || details[0].currentLarge != "gpt-5.4-mini" {
		t.Fatalf("unexpected provider details: %+v", details)
	}
	var config struct {
		Servers []struct{ Name, URL string } `json:"mcp_servers"`
	}
	raw, err := os.ReadFile(filepath.Join(home, fmt.Sprintf("instance_%d", cfg.InstanceID), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, entry := range config.Servers {
		found[entry.Name] = true
		if entry.Name != "channels" {
			continue
		}
		resp, err := c.client.Post(entry.URL, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		if err != nil {
			t.Fatal(err)
		}
		var tools struct {
			Result struct{ Tools []json.RawMessage }
		}
		err = json.NewDecoder(resp.Body).Decode(&tools)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || err != nil || len(tools.Result.Tools) == 0 {
			t.Fatalf("channels tools/list HTTP %d: %v", resp.StatusCode, err)
		}
	}
	if !found["channels"] || !found["agent-output"] || found["apteva-server"] {
		t.Fatalf("unexpected normal agent tools: %v", found)
	}
}
