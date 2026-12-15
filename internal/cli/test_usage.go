package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"
)

func eventCost(ev telemetryEvent) float64 {
	if cost := numberValue(ev.Data["cost_usd"]); cost > 0 {
		return cost
	}
	return numberValue(ev.Data["cost"])
}

func withinTestBudget(b Budget, opts testOpts, r *ScenarioResult) bool {
	return checkBudget(b, r.Tokens, r.CostUSD) && (opts.maxBudgetUSD <= 0 || opts.spentUSD+r.CostUSD <= opts.maxBudgetUSD)
}

type scenarioUsage struct {
	server  *testServer
	agents  []int64
	since   time.Time
	project bool
	lastID  string
	result  *ScenarioResult
}

func newScenarioUsage(server *testServer, agents []int64, since time.Time, result *ScenarioResult, scope string, isolatedTimed bool) *scenarioUsage {
	if scope == "" {
		scope = "runner"
		if isolatedTimed {
			scope = "project"
		}
	}
	result.UsageScope = scope
	result.UsageAgents = slices.Clone(agents)
	return &scenarioUsage{server: server, agents: agents, since: since, result: result, project: scope == "project"}
}

func (u *scenarioUsage) poll(parent context.Context) ([]telemetryEvent, error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	var events []telemetryEvent
	for _, id := range u.agents {
		rows, err := fetchStoredTelemetryContext(ctx, u.server, id, u.since.Add(-time.Second))
		if err != nil {
			return nil, err
		}
		events = append(events, rows...)
	}
	if u.project {
		extra, err := u.projectUsage(ctx)
		if err != nil {
			return nil, fmt.Errorf("read project usage: %w", err)
		}
		events = append(events, extra...)
	}
	return events, nil
}

// Read only usage metadata for other agents. Their messages, model choices
// and tools must never satisfy the runner agents' assertions. History is
// newest ingestion first, so stop at the previous successful poll's head.
func (u *scenarioUsage) projectUsage(ctx context.Context) ([]telemetryEvent, error) {
	if u.server.projectID == "" {
		return nil, fmt.Errorf("project ID is required")
	}
	q := url.Values{
		"project_id": {u.server.projectID}, "format": {"page"}, "projection": {"metadata"},
		"events": {"llm.done,realtime.usage"}, "since": {u.since.UTC().Format(time.RFC3339Nano)}, "limit": {"500"},
	}
	var events []telemetryEvent
	var head string
	cursors := map[string]bool{}
pages:
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+u.server.addr+"/api/telemetry?"+q.Encode(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+u.server.apiKey)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		var page struct {
			Events []struct {
				telemetryEvent
				Project string `json:"project_id"`
			} `json:"events"`
			Cursor string `json:"next_cursor"`
		}
		err = json.NewDecoder(resp.Body).Decode(&page)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		if err != nil || page.Events == nil {
			return nil, fmt.Errorf("invalid telemetry history page")
		}
		for _, row := range page.Events {
			if row.Project != u.server.projectID || row.ID == "" || row.InstanceID <= 0 || (row.Type != "llm.done" && row.Type != "realtime.usage") {
				return nil, fmt.Errorf("unexpected project usage event")
			}
			if head == "" {
				head = row.ID
			}
			if row.ID == u.lastID {
				break pages
			}
			if slices.Contains(u.agents, row.InstanceID) {
				continue
			}
			if !slices.Contains(u.result.UsageAgents, row.InstanceID) {
				u.result.UsageAgents = append(u.result.UsageAgents, row.InstanceID)
			}
			// Only numeric usage is relevant, even if a server includes content.
			data := row.Data
			row.Data = map[string]any{"tokens_in": data["tokens_in"], "tokens_out": data["tokens_out"], "cost_usd": eventCost(row.telemetryEvent)}
			events = append(events, row.telemetryEvent)
		}
		if page.Cursor == "" {
			break
		}
		if cursors[page.Cursor] {
			return nil, fmt.Errorf("repeated telemetry cursor")
		}
		cursors[page.Cursor] = true
		q.Set("cursor", page.Cursor)
	}
	if head != "" {
		u.lastID = head
	}
	slices.Reverse(events)
	return events, nil
}
