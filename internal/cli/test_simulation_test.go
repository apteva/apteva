package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAcceleratedScenario(t *testing.T) {
	path := filepath.Join(t.TempDir(), "timed.yaml")
	if err := os.WriteFile(path, []byte(`name: publication
timeout: 40m
simulation:
  mode: accelerated
  speed: 8
  horizon: 4h
  intervals: {edition: 48m, recovery: 4m}
setup:
  initial_wake: {after: 8m, sleep: 4m}
  app:
    config: {cadence: "${APTEVA_TEST_INTERVAL_EDITION}"}
  apps:
    - path: ../desk
      env: {SETTLE: "${APTEVA_TEST_INTERVAL_RECOVERY}"}
directive: "Review after ${APTEVA_TEST_INTERVAL_EDITION}"
timeline:
  - at: 1h
    event: drop
    app: desk
    tool: change
    args: {lag: "${APTEVA_TEST_INTERVAL_RECOVERY}"}
`), 0600); err != nil {
		t.Fatal(err)
	}
	scenario, err := readScenario(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		s, err := cloneScenario(scenario)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := prepareSimulation(&s, testOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if plan.wallHorizon != 30*time.Minute || plan.completion != "horizon" || plan.offsets[0] != 450*time.Second || s.Timeout != "40m" {
			t.Fatalf("plan %+v", plan)
		}
		if plan.ready(29*time.Minute, 1) || plan.ready(31*time.Minute, 0) || !plan.ready(30*time.Minute, 1) {
			t.Fatal("horizon or timeline ignored")
		}
		if s.Directive != "Review after 6m0s" || s.Setup.App.Config["cadence"] != "6m0s" || s.Setup.Apps[0].Env["SETTLE"] != "30s" || s.Timeline[0].Args["lag"] != "30s" || s.Setup.InitialWake.After != "1m0s" || s.Setup.InitialWake.Sleep != "30s" {
			t.Fatalf("incorrect scaling %+v", s)
		}
		if plan.env["APTEVA_TEST_WALL_HORIZON"] != "30m0s" || plan.report(30*time.Minute, nil).ScenarioMS != int64(4*time.Hour/time.Millisecond) {
			t.Fatal("wrong wall/nominal times")
		}
	}
	scenario.Timeout = "800h"
	p, err := prepareSimulation(&scenario, testOpts{timeMode: "realtime", horizon: "30d"})
	if err != nil || p.speed != 1 || p.wallHorizon != 720*time.Hour || scenario.Setup.InitialWake.After != "8m" {
		t.Fatalf("override %+v %v", p, err)
	}
}

func TestInvalidSimulation(t *testing.T) {
	entry := TimelineEvent{At: "2m", Event: "change", App: "desk", Tool: "update"}
	for name, s := range map[string]Scenario{
		"virtual":            {Simulation: SimulationSpec{Mode: "virtual"}},
		"speed":              {Simulation: SimulationSpec{Mode: "accelerated", Speed: 1}},
		"speed in realtime":  {Simulation: SimulationSpec{Speed: 5}},
		"invalid day":        {Simulation: SimulationSpec{Horizon: "-1d"}},
		"overflow":           {Simulation: SimulationSpec{Horizon: "999999999d"}},
		"impossible timeout": {Simulation: SimulationSpec{Horizon: "1h"}, Timeout: "1h"},
		"unknown completion": {Completion: CompletionSpec{Mode: "idle"}},
		"missing driver":     {Completion: CompletionSpec{Mode: "driver"}},
		"missing horizon":    {Completion: CompletionSpec{Mode: "horizon"}},
		"past horizon":       {Simulation: SimulationSpec{Horizon: "1m"}, Timeline: []TimelineEvent{entry}},
		"out of order":       {Timeline: []TimelineEvent{entry, {At: "1m", App: "desk", Tool: "x", Event: "event"}}},
		"ambiguous":          {Simulation: SimulationSpec{Intervals: map[string]string{"a": "1s", "A": "1h"}}},
		"unknown scope":      {Budget: Budget{Scope: "all"}},
		"core clamp":         {Simulation: SimulationSpec{Mode: "accelerated", Speed: 10}, Setup: ScenarioSetup{InitialWake: &InitialWakeSpec{After: "1s"}}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := prepareSimulation(&s, testOpts{}); err == nil {
				t.Fatal("invalid simulation accepted")
			}
		})
	}
}

func TestTimelineLocalOnly(t *testing.T) {
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" || r.Header.Get("X-Apteva-Project-ID") != "demo" || r.Header.Get("X-Apteva-Caller-Agent") != "" {
			t.Error("wrong fixture routing")
		}
		var body struct {
			Params struct {
				Name      string
				Arguments map[string]any
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Params.Arguments["value"] != float64(42) {
			t.Error("bad event payload")
		}
		fmt.Fprintf(w, `{"result":{"isError":%t}}`, body.Params.Name == "fail")
	}))
	defer host.Close()
	for _, tool := range []string{"change", "fail"} {
		event := TimelineEvent{App: "desk", Tool: tool, Args: map[string]any{"value": 42}}
		err := deliverTimelineEvent(context.Background(), event, map[string]string{"desk": host.URL}, "demo")
		if (tool == "fail") != (err != nil) {
			t.Fatalf("%s: %v", tool, err)
		}
	}
}

func TestProjectUsageIncludesSpecialists(t *testing.T) {
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Header.Get("Authorization") != "Bearer key" || q.Get("project_id") != "p" || q.Get("projection") != "metadata" || q.Get("format") != "page" || q.Get("since") == "" {
			t.Error("missing usage scope")
		}
		if q.Get("cursor") == "" {
			fmt.Fprint(w, `{"events":[{"id":"b","project_id":"p","instance_id":42,"type":"llm.done","data":{"tokens_in":40,"cost_usd":0.5}}],"next_cursor":"next"}`)
		} else {
			fmt.Fprint(w, `{"events":[{"id":"a","project_id":"p","instance_id":1,"type":"llm.done","data":{"tokens_in":15}}]}`)
		}
	}))
	defer host.Close()
	server := &testServer{apiKey: "key", addr: strings.TrimPrefix(host.URL, "http://"), projectID: "p"}
	res := &ScenarioResult{}
	u := newScenarioUsage(server, []int64{1}, time.Now(), res, "project", false)
	seen := map[string]struct{}{}
	event := telemetryEvent{InstanceID: 1, ID: "a", Type: "llm.done", Data: map[string]any{"tokens_in": float64(15)}}
	acceptTelemetry(res, event, seen)
	event.Data = map[string]any{"tokens_in": float64(15), "cost_usd": 0.25}
	for i := 0; i < 2; i++ {
		acceptTelemetry(res, event, seen)
		rows, err := u.projectUsage(context.Background())
		if err != nil || len(rows) != 1-i {
			t.Fatalf("usage rows %v %v", rows, err)
		}
		for _, row := range rows {
			acceptTelemetry(res, row, seen)
		}
	}
	if !slices.Equal(res.UsageAgents, []int64{1, 42}) || res.Tokens.Total != 55 || res.Iterations != 2 || res.CostUSD != 0.75 {
		t.Fatalf("wrong usage %+v", res)
	}
	if withinTestBudget(Budget{TotalTokens: 54}, testOpts{}, res) || withinTestBudget(Budget{}, testOpts{spentUSD: 0.5, maxBudgetUSD: 1}, res) {
		t.Fatal("missed budget overrun")
	}
}

// Exercise the normal setup, event stream, stored history, completion and
// teardown paths without launching a model or connecting to a user instance.
func TestTimedRunner(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "apteva.yaml"), []byte("name: demo\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var submitted atomic.Bool
	var passed atomic.Bool
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/projects/p/system":
			fmt.Fprint(w, `{"revision":4,"agent_ids":{"demo":7,"unrelated":11}}`)
		case "/api/projects/p/system/simulations":
			var request struct {
				Mode, Document string
				Revision       int
				AllowModels    bool `json:"allow_models"`
			}
			if json.NewDecoder(r.Body).Decode(&request) != nil || request.Mode != "fixture" || !request.AllowModels || request.Revision != 4 || strings.Contains(request.Document, "unrelated") || !strings.Contains(request.Document, `"agent":"demo"`) {
				t.Errorf("invalid simulation: %+v", request)
			}
			submitted.Store(false)
			fmt.Fprint(w, `{"id":"run","mode":"fixture","revision":4,"status":"running"}`)
		case "/api/projects/p/system/simulations/run/evidence":
			var evidence struct {
				Probes map[string]bool
				Tokens int
			}
			if json.NewDecoder(r.Body).Decode(&evidence) != nil || len(evidence.Probes) != 2 || evidence.Tokens != 100 {
				t.Errorf("invalid evidence %+v", evidence)
			}
			passed.Store(evidence.Probes["completed"] && evidence.Probes["runtime"])
			submitted.Store(true)
			fmt.Fprint(w, `{}`)
		case "/api/projects/p/system/simulations/run":
			if !submitted.Load() {
				fmt.Fprint(w, `{"id":"run","status":"running"}`)
			} else if passed.Load() {
				fmt.Fprint(w, `{"id":"run","status":"passed","score":100,"passed":true}`)
			} else {
				fmt.Fprint(w, `{"id":"run","status":"failed"}`)
			}
		case "/api/projects/p/system/simulations/run/cancel":
			fmt.Fprint(w, `{}`)
		case "/api/apps":
			fmt.Fprint(w, `[{"name":"demo","project_id":"p","install_id":5,"status":"running"}]`)
		case "/api/instances":
			if r.Method == "POST" {
				fmt.Fprint(w, `{"id":7}`)
			} else {
				fmt.Fprint(w, `[{"id":7,"status":"running"}]`)
			}
		case "/api/instances/7/events":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: "+`{"type":"llm.done","id":"turn","data":{"tokens_in":100}}`+"\n\n")
			fmt.Fprint(w, "data: "+`{"type":"tool.call","id":"call","data":{"name":"check"}}`+"\n\n")
			fmt.Fprint(w, "data: "+`{"type":"tool.result","id":"result","data":{"name":"check","ok":true}}`+"\n\n")
		case "/api/telemetry":
			fmt.Fprint(w, `[{"type":"llm.done","id":"turn","data":{"tokens_in":100,"cost_usd":0.125}}]`)
		case "/api/instances/7", "/api/instances/7/config", "/api/instances/7/start", "/api/instances/7/stop":
			fmt.Fprint(w, "{}")
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer host.Close()
	server := &testServer{addr: strings.TrimPrefix(host.URL, "http://"), projectID: "p", apiKey: "test"}
	opts := testOpts{serverAddr: server.addr, projectID: "p", appDir: dir, timeout: 3 * time.Second}
	s := Scenario{Name: "test", Setup: ScenarioSetup{App: AppSetup{ReuseExisting: true}}, Simulation: SimulationSpec{Mode: "accelerated", Speed: 10, Horizon: "1s"}, Assert: []AssertClause{{ToolCalled: "check"}}}
	res := runScenario(server, s, opts)
	if !res.OK || res.SimulationID != "run" || res.SimulationScore != 100 || res.Revision != 4 || res.Timing == nil || !res.Timing.HorizonReached || res.Timing.WallMS < 100 || res.StopReason != "horizon reached" || res.CostUSD != 0.125 || res.Tokens.Total != 100 {
		t.Fatalf("early success or incorrect usage: %+v", res)
	}
	s.Simulation.Horizon = "20s"
	s.Budget.TotalTokens = 50
	res = runScenario(server, s, opts)
	if res.OK || res.BudgetOK || res.StopReason != "budget exceeded" || res.Timing.HorizonReached {
		t.Fatalf("live budget ignored %+v", res)
	}
	s.Budget.TotalTokens = 0
	s.MaxIterations = 1
	res = runScenario(server, s, opts)
	if res.OK || !strings.Contains(res.StopReason, "max_iterations") {
		t.Fatalf("early completion passed %+v", res)
	}
	s.MaxIterations = 10
	s.Simulation.Horizon = "1s"
	s.Assert = []AssertClause{{ToolNotCalled: "check"}}
	res = runScenario(server, s, opts)
	if res.OK || res.StopReason != "horizon reached" || res.Asserts[0].OK {
		t.Fatalf("missed final assertion %+v", res)
	}
}

func TestTimingCLIPlan(t *testing.T) {
	path := filepath.Join(t.TempDir(), "example.yaml")
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("name: preview\ntimeout: 40m\n")
	for _, args := range [][]string{{path, "--plan", "--time", "accelerated", "--speed", "8", "--horizon", "4h"}, {"--plan", "--time", "realtime", path}} {
		if code := cmdTest(args); code != 0 {
			t.Errorf("%v returned %d", args, code)
		}
	}
	for _, args := range [][]string{{path, "--plan", "--time", "virtual"}, {"--plan", "--speed", "8", path}, {"--plan", "--horizon", "4h", path}, {"--plan", "--tier", "1", path}} {
		if code := cmdTest(args); code != 2 {
			t.Errorf("%v returned %d", args, code)
		}
	}
	write("name: bad\nsimulation: {horizonn: 30d}\n")
	if _, err := readScenario(path); err == nil {
		t.Fatal("misspelled simulation key ignored")
	}
}

func TestTimedDriverHelper(t *testing.T) {
	if os.Getenv("APTEVA_TIMED_HELPER") != "yes" {
		return
	}
	if os.Getenv("APTEVA_TEST_INTERVAL_REVIEW") != "5s" {
		t.Fatal("wrong review interval")
	}
	response, err := http.Post(os.Getenv("APTEVA_TEST_OPERATOR_URL"), "application/json", strings.NewReader(`{"id":"a","match":"advertising","amount":42}`))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var reply operatorReply
	if err := json.NewDecoder(response.Body).Decode(&reply); err != nil || reply.Action != "approve" {
		t.Fatal("missing driver decision")
	}
}

func TestDriverTimingEnvironment(t *testing.T) {
	t.Setenv("APTEVA_TIMED_HELPER", "yes")
	s := Scenario{Simulation: SimulationSpec{Mode: "accelerated", Speed: 10, Intervals: map[string]string{"review": "50s"}}, Setup: ScenarioSetup{Driver: []string{os.Args[0], "-test.run=^TestTimedDriverHelper$"}}, Operator: &OperatorSpec{Decisions: []operatorRule{{Match: "advertising", Action: "approve"}}}, Completion: CompletionSpec{Mode: "driver"}}
	p, err := prepareSimulation(&s, testOpts{})
	if err != nil {
		t.Fatal(err)
	}
	op := &scenarioOperator{policy: p.operator, start: time.Now(), speed: p.speed, records: map[string]*operatorRecord{}}
	endpoint, closeOperator := op.serve()
	defer closeOperator()
	p.env["APTEVA_TEST_OPERATOR_URL"] = endpoint
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	driver, err := startScenarioDriver(ctx, s.Setup.Driver, t.TempDir(), &testServer{addr: "localhost:1"}, 1, "fixture", nil, []int64{7}, p.env)
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Stop()
	<-driver.done
	if _, err := driver.Result(); err != nil || op.summary().Approved != 1 {
		t.Fatalf("driver failed: %v %s", err, driver.Output(""))
	}
}
