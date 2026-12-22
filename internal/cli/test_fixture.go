package cli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/apteva/apteva/internal/cli/transport"
)

// A fixture drives actual, CLI-owned instances. The project checkpoint already
// contains the provisioned agents and bindings. Resolve by ID, never by name.
type fixtureProject struct {
	Revision int              `json:"revision"`
	Agents   map[string]int64 `json:"agent_ids"`
}
type fixturePlan struct {
	request    map[string]any
	probes     map[int]string
	http       map[int]bool
	assertions int
}

func compileTier3(s Scenario, project fixtureProject, ids []int64, topic string, timeout time.Duration, maxIterations int, speed float64) (fixturePlan, error) {
	var plan fixturePlan
	if project.Revision <= 0 || len(ids) == 0 || timeout <= 0 {
		return plan, fmt.Errorf("require a current revision, participants and a positive timeout")
	}
	aliases := make(map[int64]string)
	for key, id := range project.Agents {
		if aliases[id] != "" {
			return plan, fmt.Errorf("ambiguous participant")
		}
		aliases[id] = key
	}
	scope := make([]string, 0, len(ids))
	for _, id := range ids {
		key := aliases[id]
		if id <= 0 || key == "" {
			return plan, fmt.Errorf("test agent %d missing from project revision %d", id, project.Revision)
		}
		scope = append(scope, key)
		delete(aliases, id)
	}
	// Fingerprint the unexpanded source. Do not copy prompts, HTTP bodies,
	// operator policies, credentials, fixture paths or driver commands.
	source := []byte(s.Name)
	if s.SourcePath != "" {
		data, err := os.ReadFile(s.SourcePath)
		if err != nil {
			return plan, fmt.Errorf("fingerprint test source: %w", err)
		}
		source = data
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(source))
	limits := map[string]any{"duration": timeout.String()}
	if s.Budget.TotalTokens > 0 {
		limits["tokens"] = s.Budget.TotalTokens
	}
	if s.Budget.CostUSD > 0 {
		limits["cost_cents"] = int(math.Ceil(s.Budget.CostUSD * 100))
	}
	if maxIterations > 0 {
		limits["turns"] = maxIterations
	}
	payload := map[string]any{"source_sha256": fingerprint, "fixtures": len(s.Setup.Fixtures), "custom_driver": len(s.Setup.Driver) > 0, "timeline": len(s.Timeline), "nodes": len(s.Setup.Topology.Nodes)}
	input := map[string]any{"kind": "driver", "agent": scope[0], "one_way": true, "topic": topic, "payload": payload, "speed": speed}
	var checks []map[string]any
	probe := func(id, kind string) map[string]any {
		p := map[string]any{"id": id, "kind": kind}
		checks = append(checks, map[string]any{"probe": p, "critical": true})
		return p
	}
	probe("completed", "completion")
	probe("runtime", "provider")
	plan.probes = map[int]string{}
	plan.http = map[int]bool{}
	clauses := scenarioAssertions(s)
	plan.assertions = len(clauses)
	for i, c := range clauses {
		kind := "response"
		switch {
		case c.HTTP != "":
			kind = "http"
		case c.ToolCalled != "" || c.ToolNotCalled != "":
			// A topology observes remote calls too. Only use native telemetry
			// predicates when all calls belong to the local test instance.
			if topic != "topology" && len(ids) == 1 && s.Budget.Scope != "project" {
				op, name := "tool_called", c.ToolCalled
				if name == "" {
					op, name = "no_tool_called", c.ToolNotCalled
				}
				checks = append(checks, map[string]any{op: map[string]any{"tool": name, "suffix": true}, "critical": true})
				continue
			}
			kind = "tool"
		case c.ToolCalledWith != nil || c.ToolNotCalledWith != nil:
			kind = "tool"
		case c.ChatFinalMessages != nil || c.ChatResponseContains != "" || c.ChatResponseMatches != "":
			kind = "conversation"
		case c.IterationsAtMost > 0:
			kind = "iterations"
		case c.FinishedWithin != "":
			kind = "duration"
		}
		id := fmt.Sprintf("check-%d", i+1)
		plan.probes[i] = id
		p := probe(id, kind)
		switch kind {
		case "http":
			status := c.ExpectStatus
			if status == 0 {
				status = 200
			}
			p["status"] = status
			plan.http[i] = true
		case "iterations":
			p["at_most"] = c.IterationsAtMost
		case "duration":
			p["within"] = c.FinishedWithin
		}
	}
	doc, err := json.Marshal(map[string]any{"input": input, "scope": map[string]any{"agents": scope}, "limits": limits, "expect": checks})
	if err != nil {
		return plan, err
	}
	plan.request = map[string]any{"mode": "fixture", "scenario": "tier3-" + fingerprint[:16], "revision": project.Revision, "document": string(doc), "allow_models": true}
	return plan, nil
}

type fixtureSession struct {
	call     simulationCall
	endpoint string
	plan     fixturePlan
	done     chan fixtureOutcome
	stop     context.CancelFunc
}
type fixtureOutcome struct {
	receipt simulationReceipt
	err     error
}

// Monitor the same run as 'test --system'. Failure or cancellation stops
// local work, including any external driver process. Never silently fall
// back to an untracked test when talking to an older server.
func beginFixture(ctx context.Context, cancel context.CancelFunc, server *testServer, pid string, s Scenario, ids []int64, topic string, timeout time.Duration, maxIterations int, speed float64, res *ScenarioResult) (*fixtureSession, error) {
	if pid == "" || pid == "." || pid == ".." || strings.ContainsAny(pid, "/\\") {
		return nil, fmt.Errorf("invalid test project")
	}
	path := "/" + url.PathEscape(pid) + "/system"
	client := &http.Client{Timeout: 10 * time.Second}
	call := func(path string, data any) ([]byte, error) {
		reqCtx := ctx
		if strings.HasSuffix(path, "/cancel") {
			reqCtx = context.WithoutCancel(ctx)
		}
		return transport.Request(reqCtx, client, "http://"+server.addr, server.apiKey, path, data)
	}
	data, err := call(path, nil)
	if err != nil {
		return nil, fmt.Errorf("load test project: %w", err)
	}
	var project fixtureProject
	if err = json.Unmarshal(data, &project); err != nil {
		return nil, fmt.Errorf("invalid test project: %w", err)
	}
	plan, err := compileTier3(s, project, ids, topic, timeout, maxIterations, speed)
	if err != nil {
		return nil, err
	}
	path += "/simulations"
	v, raw, err := startTestSimulation(call, path, plan.request)
	if err != nil {
		return nil, fmt.Errorf("start Tier 3 simulation: %w", err)
	}
	endpoint := path + "/" + url.PathEscape(v.ID)
	if v.Mode != "fixture" || v.Revision != project.Revision || v.Status != "running" {
		_, _ = call(endpoint+"/cancel", struct{}{})
		return nil, fmt.Errorf("server did not start a fixture simulation at revision %d", project.Revision)
	}
	res.SimulationID = v.ID
	res.Revision = v.Revision
	watch, stop := context.WithCancel(ctx)
	session := &fixtureSession{call: call, endpoint: endpoint, plan: plan, done: make(chan fixtureOutcome, 1), stop: stop}
	go func() {
		defer close(session.done)
		report, _, err := waitTestSimulation(watch, call, endpoint, v, raw)
		if err != nil && err != context.Canceled && err != context.DeadlineExceeded {
			_, _ = call(endpoint+"/cancel", struct{}{})
		}
		session.done <- fixtureOutcome{report, err}
		// A successful POST can still be reading its response while a GET
		// observes the terminal state. Keep its context alive until finish.
		if err != nil || report.Status == "cancelled" || report.Status == "timed_out" || report.Status == "error" {
			cancel()
		}
	}()
	return session, nil
}

func (f *fixtureSession) close() {
	f.stop()
	<-f.done
}

func (f *fixtureSession) finish(res *ScenarioResult, completed bool) {
	res.OK = false
	if len(res.Asserts) < f.plan.assertions {
		res.Error = "incomplete fixture results"
		return
	}
	statuses := map[string]int{}
	probes := map[string]bool{"completed": completed && res.Error == "" && res.BudgetOK, "runtime": true}
	for i, ar := range res.Asserts {
		if i >= f.plan.assertions {
			probes["runtime"] = probes["runtime"] && ar.OK
		} else if id, ok := f.plan.probes[i]; ok {
			probes[id] = ar.OK
			if f.plan.http[i] {
				statuses[id] = ar.httpStatus
			}
		} else if !ar.OK {
			// The live stream may see a prohibited tool before persistence catches up.
			probes["completed"] = false
		}
	}
	_, err := f.call(f.endpoint+"/evidence", transport.FixtureEvidence{Probes: probes, Status: statuses, ElapsedMS: res.ElapsedMs, Turns: res.Iterations, Tokens: res.Tokens.Total, CostUSD: res.CostUSD})
	if err != nil {
		f.stop()
	}
	out := <-f.done
	v := out.receipt
	res.SimulationScore = v.Score
	res.OK = err == nil && out.err == nil && v.Status == "passed" && v.Passed && v.Score == 100 && probes["completed"] && probes["runtime"]
	for _, ok := range probes {
		res.OK = res.OK && ok
	}
	if !res.OK && res.Error == "" {
		switch {
		case v.Error != "":
			res.Error = v.Error
		case err != nil:
			res.Error = "submit fixture evidence: " + err.Error()
		case out.err != nil:
			res.Error = "wait for simulation: " + out.err.Error()
		default:
			res.Error = fmt.Sprintf("simulation %s (%d/100)", v.Status, v.Score)
		}
	}
}
