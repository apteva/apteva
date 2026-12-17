package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestParseTestTiers(t *testing.T) {
	for _, test := range []struct {
		raw  string
		want map[int]bool
	}{
		{raw: "1", want: map[int]bool{1: true}},
		{raw: "1,2", want: map[int]bool{1: true, 2: true}},
		{raw: "all", want: map[int]bool{1: true, 2: true, 3: true}},
	} {
		got, err := parseTestTiers(test.raw)
		if err != nil {
			t.Fatalf("parse %q: %v", test.raw, err)
		}
		if len(got) != len(test.want) {
			t.Fatalf("parse %q = %#v, want %#v", test.raw, got, test.want)
		}
		for tier := range test.want {
			if !got[tier] {
				t.Fatalf("parse %q = %#v, missing tier %d", test.raw, got, tier)
			}
		}
	}
	if _, err := parseTestTiers("4"); err == nil {
		t.Fatal("unsupported tier was accepted")
	}
}

func TestApplyTestModelOverridePinsEveryTier(t *testing.T) {
	config := map[string]any{}
	applyTestModelOverride(config, "openai_codex", "gpt-5.6-terra")
	providers, ok := config["providers"].([]map[string]any)
	if !ok || len(providers) != 1 {
		t.Fatalf("providers=%#v", config["providers"])
	}
	if providers[0]["name"] != "openai-codex" || providers[0]["default"] != true {
		t.Fatalf("provider override=%#v", providers[0])
	}
	models, ok := providers[0]["models"].(map[string]string)
	if !ok || models["large"] != "gpt-5.6-terra" || models["medium"] != "gpt-5.6-terra" || models["small"] != "gpt-5.6-terra" {
		t.Fatalf("models=%#v", providers[0]["models"])
	}
}

func TestResolveNativeAppDirAndCommands(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"apteva.yaml", "go.mod"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("test"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	resolved, err := resolveNativeAppDir(dir, ".")
	if err != nil || resolved != dir {
		t.Fatalf("resolved=%q err=%v", resolved, err)
	}
	tier1, err := nativeTierCommand(dir, 1, "")
	if err != nil || strings.Join(tier1, " ") != "go test -short ./..." {
		t.Fatalf("tier1=%v err=%v", tier1, err)
	}
	tier2, err := nativeTierCommand(dir, 2, "")
	if err != nil || strings.Join(tier2, " ") != "go test -tags=integration ./..." {
		t.Fatalf("tier2=%v err=%v", tier2, err)
	}
	live, err := nativeTierCommand(dir, 2, "live-carrier")
	if err != nil || strings.Join(live, " ") != "go test -tags=integration,livecarrier -count=1 ./..." {
		t.Fatalf("live carrier=%v err=%v", live, err)
	}
	if _, err := nativeTierCommand(dir, 2, "unknown"); err == nil {
		t.Fatal("unknown Tier 2 profile was accepted")
	}
	scenarios := t.TempDir()
	resolved, err = resolveNativeAppDir(scenarios, dir)
	if err != nil || resolved != dir {
		t.Fatalf("fallback resolved=%q err=%v", resolved, err)
	}
}

func TestExpandScenarioEnvironment(t *testing.T) {
	t.Setenv("COMPUTER_TEST_CONTEXT_ID", "ctx_test")
	scenario := Scenario{
		Setup:     ScenarioSetup{RequiredEnv: []string{"COMPUTER_TEST_CONTEXT_ID"}},
		Directive: "Use ${COMPUTER_TEST_CONTEXT_ID}",
		OutcomeAssert: []AssertClause{{
			HTTP: "GET /contexts/${COMPUTER_TEST_CONTEXT_ID}", ExpectFieldEq: "${COMPUTER_TEST_CONTEXT_ID}",
			ResponseContains: "${COMPUTER_TEST_CONTEXT_ID}", ResponseMatches: "^${COMPUTER_TEST_CONTEXT_ID}$",
		}},
		TrajectoryAssert: []AssertClause{{ToolCalledWith: &ToolCallAssertion{
			Tool: "browser_session", Args: map[string]any{"context_id": "${COMPUTER_TEST_CONTEXT_ID}"},
		}}},
	}
	if err := expandScenarioEnvironment(&scenario); err != nil {
		t.Fatalf("expand environment: %v", err)
	}
	if scenario.Directive != "Use ctx_test" || scenario.OutcomeAssert[0].HTTP != "GET /contexts/ctx_test" {
		t.Fatalf("scenario was not expanded: %+v", scenario)
	}
	if scenario.OutcomeAssert[0].ExpectFieldEq != "ctx_test" || scenario.TrajectoryAssert[0].ToolCalledWith.Args["context_id"] != "ctx_test" {
		t.Fatalf("assertions were not expanded: %+v", scenario)
	}
	if scenario.OutcomeAssert[0].ResponseContains != "ctx_test" || scenario.OutcomeAssert[0].ResponseMatches != "^ctx_test$" {
		t.Fatalf("response assertions were not expanded: %+v", scenario.OutcomeAssert[0])
	}
}

func TestExpandScenarioEnvironmentRequiresValue(t *testing.T) {
	t.Setenv("COMPUTER_TEST_MISSING", "")
	err := expandScenarioEnvironment(&Scenario{Setup: ScenarioSetup{RequiredEnv: []string{"COMPUTER_TEST_MISSING"}}})
	if err == nil || !strings.Contains(err.Error(), "COMPUTER_TEST_MISSING") {
		t.Fatalf("error = %v", err)
	}
}

func TestExpandScenarioRuntime(t *testing.T) {
	scenario := Scenario{
		Directive: "Open ${APTEVA_TEST_APP_URL}/test/form in ${APTEVA_TEST_PROJECT_ID}",
		Prompt:    "Continue in ${APTEVA_TEST_CONVERSATION_THREAD_ID}",
		OutcomeAssert: []AssertClause{{
			HTTP:          "GET ${APTEVA_TEST_APP_URL}/test/form/status",
			ExpectFieldEq: "${APTEVA_TEST_PROJECT_ID}",
		}},
		TrajectoryAssert: []AssertClause{{ToolCalledWith: &ToolCallAssertion{
			Tool: "browser_session", Args: map[string]any{"url": "${APTEVA_TEST_APP_URL}/test/form"},
		}}},
	}
	expandScenarioRuntime(&scenario, map[string]string{
		"APTEVA_TEST_APP_URL": "http://127.0.0.1:9876", "APTEVA_TEST_PROJECT_ID": "project-test",
		"APTEVA_TEST_CONVERSATION_THREAD_ID": "chat-conv-test",
		"APTEVA_TEST_AGENT_ID":               "42",
	})
	if scenario.Directive != "Open http://127.0.0.1:9876/test/form in project-test" ||
		scenario.Prompt != "Continue in chat-conv-test" ||
		scenario.OutcomeAssert[0].HTTP != "GET http://127.0.0.1:9876/test/form/status" ||
		scenario.OutcomeAssert[0].ExpectFieldEq != "project-test" ||
		scenario.TrajectoryAssert[0].ToolCalledWith.Args["url"] != "http://127.0.0.1:9876/test/form" {
		t.Fatalf("runtime values were not expanded: %+v", scenario)
	}
}

func TestExpandScenarioRuntimeReplacesNestedSeedMCPArgs(t *testing.T) {
	scenario := Scenario{Setup: ScenarioSetup{
		SeedMCPCalls: []SeedMCPCallSpec{{
			App: "${APTEVA_TEST_APP_NAME}", Tool: "create", ThreadID: "${APTEVA_TEST_DEFAULT_THREAD_ID}",
			Args: map[string]any{
				"schedule": map[string]any{"kind": "once", "at": "${APTEVA_TEST_WAKE_AT}"},
				"labels":   []any{"agent-${APTEVA_TEST_AGENT_ID}"},
			},
		}},
		CleanupMCPCalls: []SeedMCPCallSpec{{
			App: "${APTEVA_TEST_APP_NAME}", Tool: "destroy", ThreadID: "cleanup-${APTEVA_TEST_AGENT_ID}",
			Args: map[string]any{"id": "resource-${APTEVA_TEST_AGENT_ID}"},
		}},
	}}
	expandScenarioRuntime(&scenario, map[string]string{
		"APTEVA_TEST_APP_NAME":          "tasks",
		"APTEVA_TEST_DEFAULT_THREAD_ID": "main",
		"APTEVA_TEST_WAKE_AT":           "2026-08-10T10:00:00Z",
		"APTEVA_TEST_AGENT_ID":          "42",
	})
	call := scenario.Setup.SeedMCPCalls[0]
	schedule := call.Args["schedule"].(map[string]any)
	labels := call.Args["labels"].([]any)
	if call.App != "tasks" || call.ThreadID != "main" || schedule["at"] != "2026-08-10T10:00:00Z" || labels[0] != "agent-42" {
		t.Fatalf("seed call was not expanded: %#v", call)
	}
	cleanup := scenario.Setup.CleanupMCPCalls[0]
	if cleanup.App != "tasks" || cleanup.ThreadID != "cleanup-42" || cleanup.Args["id"] != "resource-42" {
		t.Fatalf("cleanup call was not expanded: %#v", cleanup)
	}
}

func TestParseRequiredAppRefs(t *testing.T) {
	refs, err := parseRequiredAppRefs([]byte(`requires:
  apps:
    - name: workspaces
      optional: true
    - { name: containers, optional: false }
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 || refs[0].Name != "workspaces" || !refs[0].Optional || refs[1].Name != "containers" || refs[1].Optional {
		t.Fatalf("unexpected app refs: %#v", refs)
	}
	if _, err := parseRequiredAppRefs([]byte("requires:\n  apps:\n    - optional: true\n")); err == nil {
		t.Fatal("nameless app dependency was accepted")
	}
}

func TestTopologyScenarioParsingAndRuntimeExpansion(t *testing.T) {
	var scenario Scenario
	err := yaml.Unmarshal([]byte(`
name: federated
setup:
  topology:
    nodes:
      - id: main
        primary: true
        config:
          peer: ${NODE_tenant_APP_URL}
      - id: tenant
        agents:
          - id: worker
            name: Worker
            directive: Reply to ${PRIMARY_AGENT_ID}
trajectory_assert:
  - tool_called_with:
      node: main
      agent: primary
      tool: agents_discover
      result_contains: Worker
      result_not_contains: Hidden
`), &scenario)
	if err != nil {
		t.Fatal(err)
	}
	if len(scenario.Setup.Topology.Nodes) != 2 || !scenario.Setup.Topology.Nodes[0].Primary {
		t.Fatalf("topology did not parse: %+v", scenario.Setup.Topology)
	}
	expandScenarioRuntime(&scenario, map[string]string{
		"NODE_tenant_APP_URL": "http://127.0.0.1:9001/api/apps/a2a",
		"PRIMARY_AGENT_ID":    "42",
	})
	if got := scenario.Setup.Topology.Nodes[0].Config["peer"]; got != "http://127.0.0.1:9001/api/apps/a2a" {
		t.Fatalf("peer config = %q", got)
	}
	if got := scenario.Setup.Topology.Nodes[1].Agents[0].Directive; got != "Reply to 42" {
		t.Fatalf("agent directive = %q", got)
	}
	match := scenario.TrajectoryAssert[0].ToolCalledWith
	if match.Node != "main" || match.Agent != "primary" || match.ResultContains != "Worker" || match.ResultNotContains != "Hidden" {
		t.Fatalf("tool assertion = %+v", match)
	}
}

func TestLegacyScenarioLeavesTopologyEmpty(t *testing.T) {
	var scenario Scenario
	if err := yaml.Unmarshal([]byte(`
name: legacy
setup:
  mode: autonomous
directive: Do the work.
`), &scenario); err != nil {
		t.Fatal(err)
	}
	if len(scenario.Setup.Topology.Nodes) != 0 {
		t.Fatalf("legacy scenario unexpectedly enabled topology: %+v", scenario.Setup.Topology)
	}
}

func TestToolAssertionsCanSelectTopologyAgentAndResult(t *testing.T) {
	result := &ScenarioResult{ToolCalls: []ToolCallResult{
		{Node: "main", Agent: "primary", Name: "a2a_agents_discover", Completed: true, OK: true, Result: `{"agents":[{"name":"Worker"}]}`},
		{Node: "tenant", Agent: "worker", Name: "a2a_agents_discover", Completed: true, OK: true, Result: `{"agents":[{"name":"Hidden"}]}`},
	}}
	want := &ToolCallAssertion{
		Node: "main", Agent: "primary", Tool: "agents_discover", Success: boolPtr(true),
		ResultContains: "Worker", ResultNotContains: "Hidden",
	}
	if got := assertToolCallMatch(want, false, result); !got.OK {
		t.Fatalf("scoped result assertion should pass: %+v", got)
	}
	want.Agent = "worker"
	if got := assertToolCallMatch(want, false, result); got.OK {
		t.Fatalf("wrong topology agent should not match: %+v", got)
	}
}

func boolPtr(value bool) *bool { return &value }

func TestScenarioInitialPace(t *testing.T) {
	now := time.Date(2026, time.August, 10, 9, 59, 50, 0, time.UTC)
	pace, wakeAt, err := scenarioInitialPace(&InitialWakeSpec{After: "10s"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if wakeAt != now.Add(10*time.Second) || pace["sleep"] != "10s" || pace["next_wake_at"] != "2026-08-10T10:00:00Z" {
		t.Fatalf("pace=%#v wake=%s", pace, wakeAt)
	}
	if _, _, err := scenarioInitialPace(&InitialWakeSpec{After: "25h"}, now); err == nil {
		t.Fatal("expected overlong initial wake to fail")
	}
}

func TestCloneScenarioIsolatesRepeatedRunRuntimeExpansion(t *testing.T) {
	original := Scenario{
		SourceDir: "/tmp/scenarios", SourcePath: "/tmp/scenarios/race.yaml",
		Setup: ScenarioSetup{SeedMCPCalls: []SeedMCPCallSpec{{
			App: "tasks", Tool: "create", ThreadID: "main",
			Args: map[string]any{"schedule": map[string]any{"at": "${APTEVA_TEST_WAKE_AT}"}},
		}}},
		Assert: []AssertClause{{HTTP: "GET /tasks", ToolCalledWith: &ToolCallAssertion{
			Tool: "tasks_create", Args: map[string]any{"title": "${APTEVA_TEST_AGENT_ID}"},
		}}},
	}
	clone, err := cloneScenario(original)
	if err != nil {
		t.Fatal(err)
	}
	expandScenarioRuntime(&clone, map[string]string{
		"APTEVA_TEST_WAKE_AT": "2026-08-10T10:00:00Z", "APTEVA_TEST_AGENT_ID": "42",
	})
	originalSchedule := original.Setup.SeedMCPCalls[0].Args["schedule"].(map[string]any)
	if originalSchedule["at"] != "${APTEVA_TEST_WAKE_AT}" || original.Assert[0].ToolCalledWith.Args["title"] != "${APTEVA_TEST_AGENT_ID}" {
		t.Fatalf("runtime expansion mutated the reusable scenario: %#v", original)
	}
	if clone.SourceDir != original.SourceDir || clone.Assert[0].Category != "assert" {
		t.Fatalf("clone metadata=%#v", clone)
	}
}

func TestCallPeerMCPAsSendsTrustedCallerHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Apteva-Caller-Agent") != "42" ||
			r.Header.Get("X-Apteva-Caller-Thread") != "main" ||
			r.Header.Get("X-Apteva-Project-ID") != "project-test" {
			t.Errorf("caller headers = %#v", r.Header)
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[]}}`))
	}))
	defer server.Close()
	if err := callPeerMCPAs(server.URL, "create", map[string]any{"title": "seeded"}, 42, "main", "project-test"); err != nil {
		t.Fatal(err)
	}
}

func TestToolCallAssertionExactNameDoesNotMatchSuffix(t *testing.T) {
	result := &ScenarioResult{ToolCalls: []ToolCallResult{{Name: "channels_send", ThreadID: "chat-1"}}}
	assertion := &ToolCallAssertion{Tool: "send", Exact: true, ThreadID: "chat-1"}
	if got := assertToolCallMatch(assertion, true, result); !got.OK {
		t.Fatalf("exact negative assertion matched channels_send: %+v", got)
	}
	assertion.Exact = false
	if got := assertToolCallMatch(assertion, true, result); got.OK {
		t.Fatalf("suffix-compatible assertion did not match channels_send: %+v", got)
	}
}

func TestToolCallAssertionRequiresArgumentsToBeAbsent(t *testing.T) {
	result := &ScenarioResult{ToolCalls: []ToolCallResult{{
		Name: "computer_browser_session",
		Args: map[string]string{"action": "open", "context_name": "Saved Login"},
	}}}
	minimal := &ToolCallAssertion{
		Tool:       "browser_session",
		Args:       map[string]any{"action": "open", "context_name": "Saved Login"},
		ArgsAbsent: []string{"timeout", "environment", "viewport", "proxy_mode"},
	}
	if got := assertToolCallMatch(minimal, false, result); !got.OK {
		t.Fatalf("minimal call did not match: %+v", got)
	}
	result.ToolCalls[0].Args["timeout"] = "60"
	if got := assertToolCallMatch(minimal, false, result); got.OK {
		t.Fatalf("call containing forbidden timeout matched: %+v", got)
	}
}

func TestApplyTelemetryRetainsToolTrajectory(t *testing.T) {
	result := &ScenarioResult{}
	applyTelemetry(result, telemetryEvent{Type: "tool.call", Data: map[string]any{
		"id": "call-1", "name": "computer_computer_use",
		"args":   map[string]any{"action": "navigate", "url": "https://example.com"},
		"reason": "open the requested page",
	}})
	applyTelemetry(result, telemetryEvent{Type: "tool.result", Data: map[string]any{
		"id": "call-1", "name": "computer_computer_use", "success": true,
		"duration_ms": float64(42), "result": `{"current_url":"https://example.com"}`,
		"result_original_bytes": float64(1200), "result_context_bytes": float64(700),
		"result_preview_bytes": float64(500), "result_image_bytes": float64(200),
		"result_truncated": true,
	}})
	applyTelemetry(result, telemetryEvent{Type: "llm.done", Data: map[string]any{
		"tokens_in": float64(100), "tokens_out": float64(20), "cost_usd": 0.004,
		"message": "Navigation complete.",
	}})

	if len(result.ToolCalls) != 1 {
		t.Fatalf("tool calls = %d", len(result.ToolCalls))
	}
	call := result.ToolCalls[0]
	if call.ID != "call-1" || call.Args["action"] != "navigate" || !call.Completed || !call.OK || call.Ms != 42 {
		t.Fatalf("tool call = %+v", call)
	}
	if !call.ResultTruncated || call.ResultOriginalBytes != 1200 || call.ResultImageBytes != 200 {
		t.Fatalf("tool result metadata = %+v", call)
	}
	if result.Tokens.Total != 120 || result.CostUSD != 0.004 || result.AssistantResponses[0] != "Navigation complete." {
		t.Fatalf("LLM aggregation = %+v", result)
	}
}

func TestApplyTelemetryCapturesDeliveredThreadResponse(t *testing.T) {
	result := &ScenarioResult{}
	applyTelemetry(result, telemetryEvent{ThreadID: "request-lookup", Type: "tool.call", Data: map[string]any{
		"id": "send-1", "name": "send", "args": map[string]any{"id": "parent", "message": "19"},
	}})
	applyTelemetry(result, telemetryEvent{ThreadID: "request-lookup", Type: "tool.result", Data: map[string]any{
		"id": "send-1", "name": "send", "success": true,
	}})

	if got := result.ThreadResponses["request-lookup"]; !reflect.DeepEqual(got, []string{"19"}) {
		t.Fatalf("thread responses = %#v", result.ThreadResponses)
	}
	if len(result.AssistantResponses) != 0 {
		t.Fatalf("worker send leaked into unscoped responses: %#v", result.AssistantResponses)
	}
}

func TestIterationLimitWaitsForInflightToolResult(t *testing.T) {
	result := &ScenarioResult{}
	applyTelemetry(result, telemetryEvent{Type: "tool.call", Data: map[string]any{
		"id": "close-1", "name": "computer_browser_close",
	}})
	applyTelemetry(result, telemetryEvent{Type: "llm.done", Data: map[string]any{}})
	if scenarioIterationLimitReached(result, 1) {
		t.Fatal("iteration limit stopped before the in-flight close result")
	}
	applyTelemetry(result, telemetryEvent{Type: "tool.result", Data: map[string]any{
		"id": "close-1", "name": "computer_browser_close", "success": true,
	}})
	if !scenarioIterationLimitReached(result, 1) {
		t.Fatal("iteration limit did not stop after the close result")
	}
}

func TestAcceptTelemetryIgnoresReplayedSSEFrames(t *testing.T) {
	result := &ScenarioResult{}
	seen := map[string]struct{}{}
	event := telemetryEvent{Type: "llm.done", Data: map[string]any{
		"iteration": float64(8), "tokens_in": float64(100), "tokens_out": float64(10), "message": "done",
	}}
	if !acceptTelemetry(result, event, seen) {
		t.Fatal("first event was rejected")
	}
	if acceptTelemetry(result, event, seen) {
		t.Fatal("replayed event was accepted")
	}
	if result.Iterations != 1 || result.Tokens.Total != 110 || len(result.telemetry) != 1 {
		t.Fatalf("result after replay = %+v", result)
	}
}

func TestFetchStoredTelemetryAuthenticatesAndOrdersOldestFirst(t *testing.T) {
	const apiKey = "owner-key"
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/telemetry" || r.URL.Query().Get("agent_id") != "42" || r.URL.Query().Get("limit") != "1000" {
			t.Fatalf("request = %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		if r.Header.Get("Authorization") != "Bearer "+apiKey {
			t.Fatal("missing owner authentication")
		}
		_, _ = w.Write([]byte(`[
			{"type":"tool.result","data":{"id":"call-1","name":"computer_use","success":true}},
			{"type":"tool.call","data":{"id":"call-1","name":"computer_use"}}
		]`))
	}))
	defer httpServer.Close()
	server := &testServer{addr: strings.TrimPrefix(httpServer.URL, "http://"), apiKey: apiKey}
	events, err := fetchStoredTelemetry(server, 42, time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatalf("fetch telemetry: %v", err)
	}
	if len(events) != 2 || events[0].Type != "tool.call" || events[1].Type != "tool.result" {
		t.Fatalf("events = %+v", events)
	}
}

func TestToolArgumentAndNegativeAssertions(t *testing.T) {
	result := &ScenarioResult{ToolCalls: []ToolCallResult{
		{Name: "computer_browser_session", Args: map[string]string{"action": "open"}},
		{Name: "computer_computer_use", Args: map[string]string{"action": "navigate", "url": "https://example.com"}},
		{Name: "computer_browser_session", Args: map[string]string{"action": "close"}},
	}}

	called := &ToolCallAssertion{Tool: "computer_use", Args: map[string]any{"action": "navigate"}, Before: "browser_session"}
	if got := assertToolCallMatch(called, false, result); got.OK {
		t.Fatalf("before must compare with the first matching call: %+v", got)
	}
	called.Before = ""
	if got := assertToolCallMatch(called, false, result); !got.OK {
		t.Fatalf("argument-aware call should pass: %+v", got)
	}
	alias := &ToolCallAssertion{Tool: "browser_session | computer_use", Args: map[string]any{"action": "navigate"}}
	if got := assertToolCallMatch(alias, false, result); !got.OK {
		t.Fatalf("tool alternatives should pass: %+v", got)
	}
	closeAliasResult := &ScenarioResult{ToolCalls: []ToolCallResult{{Name: "computer_browser_close"}}}
	closeAlias := &ToolCallAssertion{Tool: "browser_session | browser_close", Args: map[string]any{"action": "close"}}
	if got := assertToolCallMatch(closeAlias, false, closeAliasResult); !got.OK {
		t.Fatalf("compatibility alias action should pass: %+v", got)
	}
	openOnly := &ScenarioResult{ToolCalls: []ToolCallResult{{Name: "computer_browser_session", Args: map[string]string{"action": "open"}}}}
	if got := assertToolCallMatch(closeAlias, false, openOnly); got.OK {
		t.Fatalf("open session must not satisfy close assertion: %+v", got)
	}
	forbidden := &ToolCallAssertion{Tool: "computer_use", Args: map[string]any{"action": "key"}}
	if got := assertToolCallMatch(forbidden, true, result); !got.OK {
		t.Fatalf("absent keyboard call should pass: %+v", got)
	}
}

func TestToolAssertionsCanPinOpaqueRequestThread(t *testing.T) {
	result := &ScenarioResult{ToolCalls: []ToolCallResult{
		{Name: "tasks_tasks_create", ThreadID: "request-origin"},
		{Name: "tasks_tasks_update", ThreadID: "main"},
		{Name: "tasks_tasks_complete", ThreadID: "main"},
	}}
	one := 1
	createdByRequester := &ToolCallAssertion{Tool: "tasks_create", ThreadID: "request-origin", Count: &one}
	if got := assertToolCallMatch(createdByRequester, false, result); !got.OK {
		t.Fatalf("request-thread create assertion = %+v", got)
	}
	requesterDidNotExecute := &ToolCallAssertion{Tool: "tasks_update | tasks_complete", ThreadID: "request-origin"}
	if got := assertToolCallMatch(requesterDidNotExecute, true, result); !got.OK {
		t.Fatalf("request-thread execution boundary = %+v", got)
	}
	mainCompleted := &ToolCallAssertion{Tool: "tasks_complete", ThreadID: "main", Count: &one}
	if got := assertToolCallMatch(mainCompleted, false, result); !got.OK {
		t.Fatalf("main completion assertion = %+v", got)
	}
}

func TestStartScenarioThreadQueuesPromptAtomically(t *testing.T) {
	const apiKey = "owner-key"
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/instances/42/threads/request-origin" {
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer "+apiKey {
			t.Fatal("missing owner authentication")
		}
		var payload struct {
			Directive string   `json:"directive"`
			Tools     []string `json:"tools"`
			MCP       []string `json:"mcp"`
			Events    []struct {
				ID      string `json:"id"`
				Message string `json:"message"`
			} `json:"events"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if payload.Directive != "Handle task requests." || !reflect.DeepEqual(payload.Tools, []string{"pace"}) || !reflect.DeepEqual(payload.MCP, []string{"tasks"}) {
			t.Fatalf("profile = %+v", payload)
		}
		if len(payload.Events) != 1 || payload.Events[0].ID != "scenario-prompt" || payload.Events[0].Message != "Create one task." {
			t.Fatalf("events = %+v", payload.Events)
		}
		_, _ = w.Write([]byte(`{"status":"created","id":"request-origin","events":{"accepted":["scenario-prompt"],"duplicates":[]}}`))
	}))
	defer httpServer.Close()
	server := &testServer{addr: strings.TrimPrefix(httpServer.URL, "http://"), apiKey: apiKey}
	err := startScenarioThread(server, 42, ScenarioThreadSpec{
		ID: "request-origin", Directive: "Handle task requests.", Tools: []string{"pace"}, MCP: []string{"tasks"},
	}, "Create one task.")
	if err != nil {
		t.Fatalf("start scenario thread: %v", err)
	}
}

func TestResponseAssertionCanBeScopedToThread(t *testing.T) {
	result := &ScenarioResult{ThreadResponses: map[string][]string{
		"main":           {"There are 7 records."},
		"request-origin": {"There are 19 active contacts."},
	}}
	requestAssertion := AssertClause{AgentResponseContains: "19", ThreadID: "request-origin"}
	if got := assertResponseContains(requestAssertion, result); !got.OK {
		t.Fatalf("request response assertion = %+v", got)
	}
	wrongThread := AssertClause{AgentResponseContains: "19", ThreadID: "main"}
	if got := assertResponseContains(wrongThread, result); got.OK {
		t.Fatalf("wrong thread satisfied response assertion: %+v", got)
	}
}

func TestToolAssertionBeforeIsScopedToPinnedThread(t *testing.T) {
	result := &ScenarioResult{ToolCalls: []ToolCallResult{
		{Name: "tasks_tasks_get", ThreadID: "worker-alpha"},
		{Name: "send", ThreadID: "worker-alpha"},
		{Name: "tasks_tasks_get", ThreadID: "worker-gamma"},
		{Name: "send", ThreadID: "worker-gamma"},
	}}
	one := 1
	getBeforeOwnSend := &ToolCallAssertion{
		Tool: "tasks_get", ThreadID: "worker-gamma", Count: &one, Before: "send",
	}
	if got := assertToolCallMatch(getBeforeOwnSend, false, result); !got.OK {
		t.Fatalf("interleaved worker ordering assertion = %+v", got)
	}

	result.ToolCalls = []ToolCallResult{
		{Name: "send", ThreadID: "worker-gamma"},
		{Name: "tasks_tasks_get", ThreadID: "worker-gamma"},
	}
	if got := assertToolCallMatch(getBeforeOwnSend, false, result); got.OK {
		t.Fatalf("same-worker reversed ordering must fail: %+v", got)
	}
}

func TestConversationAssertionsUseVisibleFinalMessages(t *testing.T) {
	const apiKey = "owner-key"
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/apps/channel-chat/messages" || r.URL.Query().Get("chat_id") != "conv-1" {
			t.Fatalf("request = %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		if r.Header.Get("Authorization") != "Bearer "+apiKey {
			t.Fatal("missing owner authentication")
		}
		_, _ = w.Write([]byte(`[
			{"role":"user","content":"Run it later","status":"final"},
			{"role":"agent","content":"I'll schedule it.","status":"final","metadata":{"phase":"acknowledgement"}},
			{"role":"agent","content":"READINESS CHECK PASSED","status":"final","metadata":{"phase":"final"}}
		]`))
	}))
	defer httpServer.Close()
	server := &testServer{addr: strings.TrimPrefix(httpServer.URL, "http://"), apiKey: apiKey}
	if got := assertChatResponse(server, "conv-1", AssertClause{ChatResponseContains: "readiness check passed"}, false); !got.OK {
		t.Fatalf("chat response assertion = %+v", got)
	}
	if got := assertChatFinalMessages(server, "conv-1", 1); !got.OK {
		t.Fatalf("chat final count = %+v", got)
	}
}

func TestAssertHTTPDottedFieldsAndCounts(t *testing.T) {
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("install_id") != "9" || r.URL.Query().Get("project_id") != "project-1" {
			t.Fatalf("missing app routing query: %s", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sessions":[{"status":"closed","current_url":"https://www.iana.org/help/example-domains"}]}`))
	}))
	defer httpServer.Close()

	server := &testServer{addr: strings.TrimPrefix(httpServer.URL, "http://"), projectID: "project-1"}
	field := assertHTTP(server, 9, "", AssertClause{
		HTTP: "GET /api/apps/computer/sessions", ExpectFieldAt: "sessions.0.current_url",
		ExpectFieldContains: "iana.org/help/example-domains",
	})
	if !field.OK {
		t.Fatalf("field assertion = %+v", field)
	}
	wantOne := 1
	count := assertHTTP(server, 9, "", AssertClause{
		HTTP: "GET /api/apps/computer/sessions", ExpectCountAt: "sessions", ExpectCount: &wantOne,
	})
	if !count.OK {
		t.Fatalf("count assertion = %+v", count)
	}
}

func TestAssertHTTPFindsObjectIndependentOfArrayOrder(t *testing.T) {
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tasks":[
			{"title":"Stress Gamma","result":"GAMMA OK","execution_thread_id":"stress-worker-gamma"},
			{"title":"Stress Alpha","result":"ALPHA OK","execution_thread_id":"stress-worker-alpha"}
		]}`))
	}))
	defer httpServer.Close()

	server := &testServer{addr: strings.TrimPrefix(httpServer.URL, "http://"), projectID: "project-1"}
	result := assertHTTP(server, 9, "", AssertClause{
		HTTP:         "GET /api/apps/tasks/tasks",
		ExpectItemAt: "tasks",
		ExpectItem: map[string]any{
			"title":               "Stress Alpha",
			"result":              "ALPHA OK",
			"execution_thread_id": "stress-worker-alpha",
		},
	})
	if !result.OK {
		t.Fatalf("order-independent item assertion = %+v", result)
	}
}

func TestAssertHTTPCallsTestedSidecarDirectlyWithRunnerServer(t *testing.T) {
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/sessions" || r.URL.Query().Get("project_id") != "project-1" {
			t.Fatalf("sidecar request = %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		if r.URL.Query().Has("install_id") {
			t.Fatal("direct sidecar request must not include install_id")
		}
		if auth := r.Header.Get("Authorization"); auth != "" {
			t.Fatalf("owner authorization leaked to sidecar: %q", auth)
		}
		_, _ = w.Write([]byte(`{"sessions":[{"status":"closed"}]}`))
	}))
	defer sidecar.Close()

	server := &testServer{addr: "127.0.0.1:1", apiKey: "owner-key", projectID: "project-1", dataDir: t.TempDir()}
	result := assertHTTP(server, 9, sidecar.URL, AssertClause{
		HTTP: "GET /api/apps/computer/sessions", ExpectFieldAt: "sessions.0.status", ExpectFieldEq: "closed",
	})
	if !result.OK {
		t.Fatalf("direct sidecar assertion = %+v", result)
	}
}

func TestAssertHTTPUsesInstallGatewayWithExistingServer(t *testing.T) {
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/apps/computer/sessions" || r.URL.Query().Get("install_id") != "9" || r.URL.Query().Get("project_id") != "project-1" {
			t.Fatalf("gateway request = %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		if r.Header.Get("Authorization") != "Bearer owner-key" {
			t.Fatalf("missing owner authorization: %+v", r.Header)
		}
		_, _ = w.Write([]byte(`{"sessions":[{"status":"closed"}]}`))
	}))
	defer gateway.Close()

	server := &testServer{addr: strings.TrimPrefix(gateway.URL, "http://"), apiKey: "owner-key", projectID: "project-1"}
	result := assertHTTP(server, 9, "http://127.0.0.1:1", AssertClause{
		HTTP: "GET /api/apps/computer/sessions", ExpectFieldAt: "sessions.0.status", ExpectFieldEq: "closed",
	})
	if !result.OK {
		t.Fatalf("gateway assertion = %+v", result)
	}
}

func TestResponseContainsAlternatives(t *testing.T) {
	result := &ScenarioResult{AssistantResponses: []string{"The Example Domain page is open."}}
	assertion := AssertClause{ResponseContains: `"missing" | "example domain"`}
	if got := assertResponseContains(assertion, result); !got.OK {
		t.Fatalf("response assertion = %+v", got)
	}
}

func TestResponseMatchesStructuredResult(t *testing.T) {
	result := &ScenarioResult{AssistantResponses: []string{`PROSPECTION_OK
Business: Example Studio
Website: https://example.com
Email: hello@example.com
Email source: https://example.com/contact`}}
	assertion := AssertClause{ResponseMatches: `(?is)PROSPECTION_OK.*Email:\s*[A-Z0-9._%+~-]+@[A-Z0-9.-]+\.[A-Z]{2,}`}
	if got := assertResponseMatches(assertion, result); !got.OK {
		t.Fatalf("response regex assertion = %+v", got)
	}
}

func TestResponseMatchesRejectsInvalidPattern(t *testing.T) {
	result := &ScenarioResult{AssistantResponses: []string{"PROSPECTION_OK"}}
	got := assertResponseMatches(AssertClause{ResponseMatches: `(`}, result)
	if got.OK || !strings.Contains(got.Note, "invalid response regex") {
		t.Fatalf("response regex assertion = %+v", got)
	}
}

func TestBootstrapExistingServerReusesOwnerProviders(t *testing.T) {
	const apiKey = "test-owner-key"
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+apiKey {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/projects":
			_, _ = w.Write([]byte(`[{"id":"project-1","name":"Personal"}]`))
		case "/api/providers":
			if r.URL.Query().Get("project_id") != "project-1" {
				t.Fatalf("provider project = %q", r.URL.Query().Get("project_id"))
			}
			_, _ = w.Write([]byte(`[{"name":"OpenAI Codex","type":"llm","status":"active"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer httpServer.Close()

	server, err := bootstrapServer(&testOpts{
		serverAddr: strings.TrimPrefix(httpServer.URL, "http://"), serverAPIKey: apiKey,
		projectID: "Personal", provider: "openai-codex",
	})
	if err != nil {
		t.Fatalf("bootstrap existing server: %v", err)
	}
	if server.projectID != "project-1" || server.apiKey != apiKey {
		t.Fatalf("server = %+v", server)
	}
}

func TestBootstrapExistingServerRequiresOwnerAuthentication(t *testing.T) {
	_, err := bootstrapServer(&testOpts{serverAddr: "127.0.0.1:5280"})
	if err == nil || !strings.Contains(err.Error(), "owner authentication") {
		t.Fatalf("error = %v", err)
	}
}

func TestBootstrapExistingServerUsesTemporaryProjectByDefault(t *testing.T) {
	const apiKey = "test-owner-key"
	deleted := ""
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+apiKey {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/projects":
			_, _ = w.Write([]byte(`{"id":"temporary-project"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/providers":
			_, _ = w.Write([]byte(`[{"name":"OpenAI Codex","type":"llm","status":"active"}]`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/projects/temporary-project":
			deleted = "temporary-project"
			_, _ = w.Write([]byte(`{"status":"deleted"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer httpServer.Close()

	server, err := bootstrapServer(&testOpts{
		serverAddr: strings.TrimPrefix(httpServer.URL, "http://"), serverAPIKey: apiKey,
	})
	if err != nil {
		t.Fatalf("bootstrap existing server: %v", err)
	}
	if server.projectID != "temporary-project" {
		t.Fatalf("project = %q", server.projectID)
	}
	server.Stop()
	if deleted != "temporary-project" {
		t.Fatalf("temporary project was not deleted")
	}
}

func TestProvisionSpawnedTestProviderCreatesProjectScopedCodexConnection(t *testing.T) {
	const apiKey = "test-owner-key"
	var received map[string]any
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/connections" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+apiKey {
			t.Fatal("missing owner authentication")
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		_, _ = w.Write([]byte(`{"id":1,"status":"active"}`))
	}))
	defer httpServer.Close()

	server := &testServer{
		addr:      strings.TrimPrefix(httpServer.URL, "http://"),
		apiKey:    apiKey,
		projectID: "project-1",
	}
	err := provisionSpawnedTestProvider(server, "OpenAI Codex", []string{
		"OPENAI_CODEX_ACCESS_TOKEN=test-access-token",
		"OPENAI_CODEX_ACCOUNT_ID=account-1",
	})
	if err != nil {
		t.Fatalf("provision provider: %v", err)
	}
	if received["app_slug"] != "openai-codex" || received["project_id"] != "project-1" {
		t.Fatalf("connection scope = %#v", received)
	}
	if received["auth_type"] != "bearer" || received["created_via"] != "app_install" || received["auto_mcp"] != false {
		t.Fatalf("connection policy = %#v", received)
	}
	credentials, ok := received["credentials"].(map[string]any)
	if !ok || credentials["access_token"] != "test-access-token" || credentials["account_id"] != "account-1" {
		t.Fatalf("credentials = %#v", received["credentials"])
	}
}

func TestProvisionSpawnedTestProviderRequiresCodexToken(t *testing.T) {
	server := &testServer{projectID: "project-1"}
	err := provisionSpawnedTestProvider(server, "openai-codex", []string{"OPENAI_CODEX_ACCOUNT_ID=account-1"})
	if err == nil || !strings.Contains(err.Error(), "OPENAI_CODEX_ACCESS_TOKEN") {
		t.Fatalf("error = %v", err)
	}
}

func TestEnvHasProviderKeyRecognizesCodexAccessToken(t *testing.T) {
	if !envHasProviderKey([]string{"OPENAI_CODEX_ACCESS_TOKEN=test-token"}) {
		t.Fatal("Codex access token was not recognized as a provider credential")
	}
	if got := envValue([]string{"A=old", "A=new"}, "A"); got != "new" {
		t.Fatalf("last environment value = %q", got)
	}
}

func TestFindExistingAppInstallPrefersProjectInstall(t *testing.T) {
	const apiKey = "test-owner-key"
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/apps" || r.URL.Query().Get("project_id") != "project-1" {
			t.Fatalf("request = %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		if r.Header.Get("Authorization") != "Bearer "+apiKey {
			t.Fatal("missing owner authentication")
		}
		_, _ = w.Write([]byte(`[
			{"install_id":10,"app_id":1,"name":"computer","project_id":"","status":"running"},
			{"install_id":22,"app_id":1,"name":"computer","project_id":"project-1","status":"running"}
		]`))
	}))
	defer httpServer.Close()

	server := &testServer{addr: strings.TrimPrefix(httpServer.URL, "http://"), apiKey: apiKey, projectID: "project-1"}
	install, err := findExistingAppInstall(server, "Computer")
	if err != nil {
		t.Fatalf("find app: %v", err)
	}
	if install.InstallID != 22 {
		t.Fatalf("install = %+v", install)
	}
}

func TestScopedAppMCPRelayRoutesOnlySelectedInstall(t *testing.T) {
	const apiKey = "test-owner-key"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/apps/computer/mcp" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		if r.URL.Query().Get("install_id") != "22" || r.URL.Query().Get("project_id") != "project-1" {
			t.Fatalf("query = %q", r.URL.RawQuery)
		}
		if r.Header.Get("Authorization") != "Bearer "+apiKey || r.Header.Get("X-Apteva-Project-ID") != "project-1" {
			t.Fatalf("auth headers = %+v", r.Header)
		}
		if r.Header.Get("Cookie") != "" || r.Header.Get("X-Apteva-Internal-App-Caller-ID") != "" {
			t.Fatalf("unsafe headers reached upstream: %+v", r.Header)
		}
		if r.Header.Get("X-Apteva-Caller-Agent") != "42" {
			t.Fatalf("trusted Core caller header was lost: %+v", r.Header)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`))
	}))
	defer upstream.Close()

	server := &testServer{
		addr: strings.TrimPrefix(upstream.URL, "http://"), apiKey: apiKey, projectID: "project-1",
	}
	relay, err := startScopedAppMCPRelay(server, "computer", 22)
	if err != nil {
		t.Fatalf("start relay: %v", err)
	}
	defer relay.Close()

	req, _ := http.NewRequest(http.MethodPost, relay.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Authorization", "Bearer untrusted-caller")
	req.Header.Set("Cookie", "session=untrusted")
	req.Header.Set("X-Apteva-Internal-App-Caller-ID", "untrusted")
	req.Header.Set("X-Apteva-Caller-Agent", "42")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("call relay: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("response = %d %+v", response.StatusCode, response.Header)
	}
}

func TestScenarioFakeMCPServerExposesSpawnableDomainTool(t *testing.T) {
	servers, configs, err := startScenarioFakeMCPServers([]FakeMCPServerSpec{{
		Name: "creator-sandbox",
		Tools: []FakeMCPToolSpec{{
			Name: "verify_post", Description: "Verify a simulated creator post.",
			Required: []string{"title", "body_token"}, Result: "DOMAIN ACTION VERIFIED",
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer servers[0].Close()
	if len(configs) != 1 || configs[0]["name"] != "creator-sandbox" || configs[0]["no_spawn"] != false {
		t.Fatalf("fake MCP config = %+v", configs)
	}

	call := func(body string) map[string]any {
		t.Helper()
		response, err := http.Post(servers[0].URL, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var payload map[string]any
		if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		return payload
	}
	listed := call(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	result := listed["result"].(map[string]any)
	tools := result["tools"].([]any)
	tool := tools[0].(map[string]any)
	if tool["name"] != "verify_post" {
		t.Fatalf("listed fake tools = %+v", tools)
	}
	called := call(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"verify_post","arguments":{"title":"Freeze Play in Full","body_token":"BODY-END-7Q9"}}}`)
	callResult := called["result"].(map[string]any)
	content := callResult["content"].([]any)[0].(map[string]any)
	if content["text"] != "DOMAIN ACTION VERIFIED" {
		t.Fatalf("fake tool result = %+v", callResult)
	}
}

func TestScenarioAppMCPSpawnabilityIsExplicitAndOptIn(t *testing.T) {
	locked := scenarioAppMCPConfig("tasks", "http://tasks.test/mcp", false)
	if locked["no_spawn"] != true {
		t.Fatalf("default scenario app MCP must remain non-spawnable: %+v", locked)
	}
	spawnable := scenarioAppMCPConfig("tasks", "http://tasks.test/mcp", true)
	if spawnable["no_spawn"] != false || spawnable["name"] != "tasks" {
		t.Fatalf("opt-in spawnable scenario app MCP = %+v", spawnable)
	}
}

func TestManualMountManifestPreservesCapabilitiesWithoutSourceDelivery(t *testing.T) {
	raw := []byte(`schema: apteva-app/v1
name: tasks
provides:
  mcp_tools:
    - name: create
      description: Create work.
runtime:
  kind: source
  source:
    repo: github.com/apteva/apps
    ref: main
    entry: mcp/tasks
  port: 8080
  health_check: /health
`)
	converted, err := manualMountManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := yaml.Unmarshal(converted, &manifest); err != nil {
		t.Fatal(err)
	}
	runtime := manifest["runtime"].(map[string]any)
	if runtime["kind"] != "service" || runtime["source"] != nil || runtime["image"] != "apteva-test/manual-mount" || runtime["port"] != 8080 {
		t.Fatalf("runtime = %+v", runtime)
	}
	provides := manifest["provides"].(map[string]any)
	if _, ok := provides["mcp_tools"]; !ok {
		t.Fatalf("capabilities were removed: %+v", manifest)
	}
}

func TestExternalServerInstallObtainsRuntimeToken(t *testing.T) {
	var installed, tokenIssued bool
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/apps/install":
			installed = true
			if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer owner-key" {
				t.Fatalf("install request = %s auth=%q", r.Method, r.Header.Get("Authorization"))
			}
			_, _ = w.Write([]byte(`{"install_id":7,"app_id":3}`))
		case "/api/apps/installs/7/runtime-token":
			tokenIssued = true
			if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer owner-key" {
				t.Fatalf("token request = %s auth=%q", r.Method, r.Header.Get("Authorization"))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"token":"app_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer httpServer.Close()

	server := &testServer{
		addr:      strings.TrimPrefix(httpServer.URL, "http://"),
		apiKey:    "owner-key",
		projectID: "project-1",
	}
	manifest := []byte(`schema: apteva-app/v1
name: test-app
version: 1.0.0
runtime:
  kind: source
  source: {repo: github.com/apteva/test-app, ref: main, entry: .}
`)
	got, err := installApp(server, manifest, t.TempDir(), server.projectID, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !installed || !tokenIssued {
		t.Fatalf("installed=%v token_issued=%v", installed, tokenIssued)
	}
	if got.OutboundToken != "app_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" {
		t.Fatal("external install did not retain the issued runtime token")
	}
}

func TestInlineLocalSkillBodiesUsesAppCheckout(t *testing.T) {
	appDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(appDir, "skills"), 0755); err != nil {
		t.Fatal(err)
	}
	const skillBody = "# Tasks\n\nMulti-source reviews create one task.\n"
	if err := os.WriteFile(filepath.Join(appDir, "skills", "tasks.md"), []byte(skillBody), 0600); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`schema: apteva-app/v1
name: tasks
provides:
  skills:
    - name: how-to-use-tasks
      description: Task guidance.
      body_file: skills/tasks.md
runtime:
  kind: source
  source: { repo: github.com/apteva/apps, ref: main, entry: mcp/tasks }
`)
	converted, err := inlineLocalSkillBodies(raw, appDir)
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := yaml.Unmarshal(converted, &manifest); err != nil {
		t.Fatal(err)
	}
	provides := manifest["provides"].(map[string]any)
	skills := provides["skills"].([]any)
	skill := skills[0].(map[string]any)
	if skill["body"] != skillBody || skill["body_file"] != nil {
		t.Fatalf("resolved skill = %+v", skill)
	}
}

func TestCreateInstanceKeepsPlatformGatewayDisabled(t *testing.T) {
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if body["include_apteva_server"] != false || body["include_channels"] != false {
			t.Fatalf("gateway flags = %+v", body)
		}
		_, _ = w.Write([]byte(`{"id":42}`))
	}))
	defer httpServer.Close()

	server := &testServer{addr: strings.TrimPrefix(httpServer.URL, "http://"), apiKey: "owner-key"}
	instance, err := tcCreateInstance(server, "project-1", "test", "directive", "autonomous", "openai-codex", "", nil, nil, false, nil, nil)
	if err != nil {
		t.Fatalf("create instance: %v", err)
	}
	if instance.ID != 42 {
		t.Fatalf("instance = %+v", instance)
	}
}

func TestCreateConversationScenarioEnablesOnlyChannelsGateway(t *testing.T) {
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if body["include_apteva_server"] != false || body["include_channels"] != true {
			t.Fatalf("gateway flags = %+v", body)
		}
		bound, _ := body["bound_app_install_ids"].([]any)
		if len(bound) != 1 || bound[0] != float64(91) {
			t.Fatalf("bound app installs = %+v", body["bound_app_install_ids"])
		}
		_, _ = w.Write([]byte(`{"id":43}`))
	}))
	defer httpServer.Close()

	server := &testServer{addr: strings.TrimPrefix(httpServer.URL, "http://"), apiKey: "owner-key"}
	instance, err := tcCreateInstance(server, "project-1", "chat-test", "directive", "autonomous", "openai-codex", "", nil, []int64{91}, true, nil, nil)
	if err != nil {
		t.Fatalf("create instance: %v", err)
	}
	if instance.ID != 43 {
		t.Fatalf("instance = %+v", instance)
	}
}

func TestScenarioAgentConfigParsesNativeImageProvider(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image.yaml")
	content := []byte(`name: native-image
setup:
  agent_config:
    providers:
      - name: openai-codex
        image_generation:
          enabled: true
          model: gpt-image-2.5-flare
`)
	if err := os.WriteFile(path, content, 0600); err != nil {
		t.Fatal(err)
	}
	scenario, err := readScenario(path)
	if err != nil {
		t.Fatal(err)
	}
	providers, ok := scenario.Setup.AgentConfig["providers"].([]any)
	if !ok || len(providers) != 1 {
		t.Fatalf("agent_config providers = %#v", scenario.Setup.AgentConfig["providers"])
	}
	provider, ok := providers[0].(map[string]any)
	if !ok || provider["name"] != "openai-codex" {
		t.Fatalf("provider = %#v", providers[0])
	}
	image, ok := provider["image_generation"].(map[string]any)
	if !ok || image["enabled"] != true || image["model"] != "gpt-image-2.5-flare" {
		t.Fatalf("image_generation = %#v", provider["image_generation"])
	}
}

func TestApplyTestModelOverridePreservesProviderCapabilities(t *testing.T) {
	config := map[string]any{
		"providers": []any{map[string]any{
			"name":     "openai-codex",
			"builtins": map[string]any{"image_generation": map[string]any{"enabled": true}},
		}},
	}
	applyTestModelOverride(config, "openai-codex", "gpt-6.1-sol")
	providers, ok := config["providers"].([]map[string]any)
	if !ok || len(providers) != 1 {
		t.Fatalf("providers = %#v", config["providers"])
	}
	if providers[0]["models"].(map[string]string)["large"] != "gpt-6.1-sol" {
		t.Fatalf("model override = %#v", providers[0]["models"])
	}
	if providers[0]["builtins"] == nil {
		t.Fatal("model override dropped provider capabilities")
	}
}

func TestPostScenarioEvent(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/api/instances/42/event" {
					t.Errorf("request = %s %s", r.Method, r.URL.Path)
				}
				if r.Header.Get("Authorization") != "Bearer owner-key" || r.Header.Get("Content-Type") != "application/json" {
					t.Error("missing authenticated JSON headers")
				}
				var payload map[string]string
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
				}
				if !reflect.DeepEqual(payload, map[string]string{"message": "[admin] Wait for one hour"}) {
					t.Errorf("payload = %v", payload)
				}
				w.WriteHeader(status)
			}))
			defer httpServer.Close()
			server := &testServer{addr: strings.TrimPrefix(httpServer.URL, "http://"), apiKey: "owner-key"}
			err := postScenarioEvent(context.Background(), server, 42, "[admin] Wait for one hour")
			if status == http.StatusOK && err != nil {
				t.Fatal(err)
			}
			if status != http.StatusOK && (err == nil || !strings.Contains(err.Error(), "HTTP 503")) {
				t.Fatalf("expected HTTP failure, got %v", err)
			}
		})
	}
}

func TestTopologyAgentIDsAreRealInstanceIDs(t *testing.T) {
	primary := &topologyAgentRuntime{ID: "primary", Instance: &instanceResp{ID: 29}}
	writer := &topologyAgentRuntime{ID: "writer", Instance: &instanceResp{ID: 11}}
	reviewer := &topologyAgentRuntime{ID: "reviewer", Instance: &instanceResp{ID: 47}}
	values := topologyAgentValues([]*topologyAgentRuntime{writer, reviewer, primary}, primary)
	s := Scenario{Directive: "owner=${PRIMARY_AGENT_ID};writer=${AGENT_writer_ID};reviewer=${AGENT_reviewer_ID}"}
	expandScenarioRuntime(&s, values)
	if s.Directive != "owner=29;writer=11;reviewer=47" {
		t.Fatal(s.Directive)
	}
}

func TestTopologyTelemetryKeepsIdenticalToolIDsSeparate(t *testing.T) {
	result := &ScenarioResult{}
	seen := map[string]struct{}{}
	for _, agent := range []string{"writer", "reviewer"} {
		event := telemetryEvent{Node: "main", Agent: agent, Type: "tool.call", Data: map[string]any{"id": "same-id", "name": "processes_step_update"}}
		if !acceptTelemetry(result, event, seen) || acceptTelemetry(result, event, seen) {
			t.Fatal("telemetry was lost across agents or duplicated within one agent")
		}
	}
	applyTelemetry(result, telemetryEvent{Node: "main", Agent: "writer", Type: "tool.result", Data: map[string]any{"id": "same-id", "name": "processes_step_update", "ok": true}})
	if len(result.ToolCalls) != 2 || !result.ToolCalls[0].Completed || result.ToolCalls[1].Completed {
		t.Fatalf("result attributed to wrong agent: %+v", result.ToolCalls)
	}
}

func TestTopologyRejectsUnsupportedSetupBeforeStarting(t *testing.T) {
	for name, setup := range map[string]ScenarioSetup{
		"cleanup": {CleanupMCPCalls: []SeedMCPCallSpec{{Tool: "cleanup"}}},
		"thread":  {Thread: &ScenarioThreadSpec{ID: "worker"}},
	} {
		t.Run(name, func(t *testing.T) {
			result := runTopologyScenario(nil, Scenario{Name: name, Setup: setup}, testOpts{})
			if result.OK || !strings.Contains(result.Error, "does not support") {
				t.Fatalf("unsupported setup accepted: %+v", result)
			}
		})
	}
}

func TestTopologyDependenciesRemainExplicitAndNonspawnable(t *testing.T) {
	node := &topologyNodeRuntime{DependencyMCP: []map[string]any{scenarioAppMCPConfig("test-signups", "http://localhost/fixture", false)}}
	out := topologyMCP(node, "processes", "http://localhost/processes", false)
	if len(out) != 2 || out[0]["name"] != "processes" || out[1]["name"] != "test-signups" || out[1]["no_spawn"] != true {
		t.Fatal(out)
	}
	if len(node.DependencyMCP) != 1 {
		t.Fatal("mutated dependency configs")
	}
}

func TestTopologyGlobalNodesRejectProjectDependencies(t *testing.T) {
	for _, tc := range []struct {
		name, manifest string
		bindings       map[string]string
		wantError      bool
	}{
		{"none", "name: app", nil, false},
		{"required", "requires:\n  apps:\n    - name: tasks\n", nil, true},
		{"optional disabled", "requires:\n  apps:\n    - name: tasks\n      optional: true\n", nil, false},
		{"optional enabled", "requires:\n  apps:\n    - name: tasks\n      optional: true\n", map[string]string{"tasks": "app"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateTopologyDependencies(true, []byte(tc.manifest), tc.bindings); (err != nil) != tc.wantError {
				t.Fatalf("global validation: %v, wantError %v", err, tc.wantError)
			}
			if err := validateTopologyDependencies(false, []byte(tc.manifest), tc.bindings); err != nil {
				t.Fatalf("project-scoped dependencies rejected: %v", err)
			}
		})
	}
}

func TestBindAppIntegrations(t *testing.T) {
	manifest := []byte(`requires:
  integrations:
    - role: storage
      kind: app
      compatible_app_names: [storage, files]
      required: true
    - role: media
      kind: app
      compatible_app_names: [media]
    - role: bunny
      kind: connection
      required: true
`)
	bindings := map[string]any{}
	if err := bindAppIntegrations(manifest, bindings, map[string]int64{"files": 7, "storage": 4}); err != nil {
		t.Fatal(err)
	}
	if bindings["storage"] != int64(4) {
		t.Fatalf("storage bound to %#v; want first compatible install 4", bindings["storage"])
	}
	if _, ok := bindings["media"]; ok {
		t.Fatal("optional role without a compatible app was bound")
	}
	if _, ok := bindings["bunny"]; ok {
		t.Fatal("non-app integration role was bound")
	}

	kept := map[string]any{"storage": int64(9)}
	if err := bindAppIntegrations(manifest, kept, map[string]int64{"storage": 4}); err != nil || kept["storage"] != int64(9) {
		t.Fatalf("existing binding replaced: %#v, %v", kept, err)
	}

	none := map[string]any{}
	if err := bindAppIntegrations(manifest, none, map[string]int64{"media": 3}); err != nil {
		t.Fatal(err)
	}
	if _, ok := none["storage"]; ok || none["media"] != int64(3) {
		t.Fatalf("unexpected bindings without storage installed: %#v", none)
	}
}

func TestRunnerManifestsDropActivationStrategy(t *testing.T) {
	raw := []byte("name: demo\nruntime:\n  kind: source\n  port: 8080\n  activation_strategy: exclusive\n")
	for name, prepare := range map[string]func([]byte) ([]byte, error){
		"spawned": withoutActivationStrategy,
		"manual":  manualMountManifest,
	} {
		got, err := prepare(raw)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.Contains(string(got), "activation_strategy") {
			t.Fatalf("%s manifest kept activation_strategy:\n%s", name, got)
		}
		if !strings.Contains(string(got), "port: 8080") {
			t.Fatalf("%s manifest lost other runtime fields:\n%s", name, got)
		}
	}
	plain := []byte("name: demo # kept as written\nruntime:\n  kind: source\n")
	if got, err := withoutActivationStrategy(plain); err != nil || string(got) != string(plain) {
		t.Fatalf("manifest without a strategy changed: %q %v", got, err)
	}
}
