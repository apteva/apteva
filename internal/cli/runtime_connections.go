package cli

import (
	"fmt"
	"net/url"
	"strings"
)

func (c *coreClient) createConnection(project, slug, name, auth string, credentials map[string]string) (int64, error) {
	if project == "" {
		return 0, fmt.Errorf("select a project before connecting %s", name)
	}
	var result struct {
		ID     int64  `json:"id"`
		Status string `json:"status"`
	}
	err := c.requestJSON("POST", "/connections", map[string]any{
		"project_id": project, "app_slug": slug, "name": name, "auth_type": auth,
		"credentials": credentials, "auto_mcp": false,
	}, &result)
	if statusIs(err, 409) {
		return 0, fmt.Errorf("%s is already connected in this project. Manage the existing connection in Settings", name)
	}
	if err != nil {
		return 0, err
	}
	if result.ID <= 0 || (result.Status != "" && result.Status != "active") {
		return 0, fmt.Errorf("no active %s connection returned", name)
	}
	return result.ID, nil
}

func (c *coreClient) configureRuntime(id int64, patch map[string]any) error {
	return c.requestJSON("PATCH", fmt.Sprintf("/connections/%d/runtime-config", id), patch, nil)
}

func (c *coreClient) addProvider(project string, p *providerOption, key string) error {
	if p == nil || strings.TrimSpace(key) == "" {
		return fmt.Errorf("provider and API key required")
	}
	id, err := c.createConnection(project, p.Slug, p.Name, p.Auth, map[string]string{p.Field: key})
	if err != nil {
		return fmt.Errorf("connect %s: %w", p.Name, err)
	}
	// Fireworks and Gemini have catalog model policies. Let the server
	// select available models instead of pinning obsolete preview IDs.
	if p.Large != "" {
		err = c.configureRuntime(id, map[string]any{"model_large": p.Large, "model_medium": p.Medium, "model_small": p.Small})
		if err != nil {
			return fmt.Errorf("connection %d saved, but setting model tiers failed: %w", id, err)
		}
	}
	return nil
}

func (c *coreClient) providerDetails(project string) ([]providerDetail, error) {
	path := "/connections/runtime"
	if project != "" {
		path += "?project_id=" + url.QueryEscape(project)
	}
	var entries []struct {
		ID      int64  `json:"id"`
		Name    string `json:"name"`
		Key     string `json:"provider_key"`
		Role    string `json:"role"`
		Project string `json:"project_id"`
		Config  struct {
			Large    string `json:"model_large"`
			Medium   string `json:"model_medium"`
			Small    string `json:"model_small"`
			Builtins map[string]struct {
				Enabled bool `json:"enabled"`
			} `json:"builtins"`
		} `json:"runtime_config"`
		Capabilities []struct {
			Name string `json:"name"`
		} `json:"builtin_capabilities"`
	}
	if err := c.requestJSON("GET", path, nil, &entries); err != nil {
		return nil, err
	}
	var current struct {
		Providers []struct {
			Name    string
			Default bool
		}
	}
	if err := c.requestJSON("GET", c.instancePrefix+"/config", nil, &current); err != nil {
		return nil, err
	}
	// Core can report both a chat default and a realtime default.
	defaults := map[string]bool{}
	for _, p := range current.Providers {
		defaults[p.Name] = p.Default
	}
	var result []providerDetail
	for _, p := range entries {
		if p.Role != "llm" || p.ID <= 0 || p.Key == "" || (p.Project != "" && p.Project != project) {
			continue
		}
		d := providerDetail{id: p.ID, name: p.Name, ptype: p.Key, isDefault: defaults[p.Key], currentLarge: p.Config.Large, currentMedium: p.Config.Medium, currentSmall: p.Config.Small}
		for _, b := range p.Capabilities {
			d.availableBuiltins = append(d.availableBuiltins, b.Name)
			if p.Config.Builtins[b.Name].Enabled {
				d.builtinTools = append(d.builtinTools, b.Name)
			}
		}
		result = append(result, d)
	}
	return result, nil
}

// Server hydrates the selected provider from the agent's project pool.
func (c *coreClient) setDefaultProvider(key string) error {
	return c.requestJSON("PUT", c.instancePrefix+"/config", map[string]any{"providers": []map[string]any{{"name": key, "default": true}}}, nil)
}
