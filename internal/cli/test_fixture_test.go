package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCompileTier3(t *testing.T) {
	path := filepath.Join(t.TempDir(), "example.yaml")
	err := os.WriteFile(path, []byte(`name: exercise-source
directive: private-directive
prompt: private-prompt
setup:
  interaction: thread
  thread: {id: private-thread, tools: [lookup]}
  driver: [go, run, private-driver.go]
  fixtures:
    - {app: demo, tool: upload, file: private.bin}
assert:
  - {http: "GET /private-path", expect_status: 201}
  - {tool_called: "find|list"}
  - {tool_not_called: delete}
  - {iterations_at_most: 5}
  - {finished_within: 30s}
budget: {total_tokens: 1000, cost_usd: 0.25}
`), 0600)
	if err != nil {
		t.Fatal(err)
	}
	s, err := readScenario(path)
	if err != nil {
		t.Fatal(err)
	}
	project := fixtureProject{Revision: 2, Agents: map[string]int64{"manager": 7, "unrelated": 19, "peer": 8}}
	compile := func(ids []int64, topic string) (fixturePlan, error) {
		return compileTier3(s, project, ids, topic, time.Minute, 10, 2)
	}
	for _, ids := range [][]int64{nil, {404}, {7, 7}} {
		if _, err = compile(ids, "thread"); err == nil {
			t.Fatal("unresolved scope", ids)
		}
	}
	if _, err = compileTier3(s, project, []int64{7}, "thread", 4*time.Hour+35*time.Minute, 650, 8); err != nil {
		t.Fatal(err)
	}
	plan, err := compile([]int64{7}, "thread")
	if err != nil {
		t.Fatal(err)
	}
	doc := plan.request["document"].(string)
	if strings.Contains(doc, "private") || strings.Contains(doc, "unrelated") || strings.Contains(doc, `"peer"`) {
		t.Fatal(doc)
	}
	for _, want := range []string{`"agent":"manager"`, `"speed":2`, `"tokens":1000`, `"cost_cents":25`, `"tool_called"`, `"no_tool_called"`, `"suffix":true`, `"status":201`, `"at_most":5`, `"within":"30s"`, `"custom_driver":true`, `"fixtures":1`} {
		if !strings.Contains(doc, want) {
			t.Fatalf("missing %s in %s", want, doc)
		}
	}
	if len(plan.probes) != 3 || !plan.http[0] {
		t.Fatalf("wrong probes %v", plan.probes)
	}
	topology, err := compile([]int64{7, 8}, "topology")
	if err != nil || len(topology.probes) != 5 || !strings.Contains(topology.request["document"].(string), `"agents":["manager","peer"]`) {
		t.Fatalf("topology %+v %v", topology, err)
	}
}

func TestFixtureSessionFailsClosed(t *testing.T) {
	for _, status := range []string{"unavailable", "cancelled", "failed"} {
		t.Run(status, func(t *testing.T) {
			received := make(chan bool, 1)
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer test" {
					t.Error("missing auth")
				}
				switch r.URL.Path {
				case "/api/projects/p/system":
					fmt.Fprint(w, `{"revision":2,"agent_ids":{"manager":7}}`)
				case "/api/projects/p/system/simulations":
					if status == "unavailable" {
						http.NotFound(w, r)
						return
					}
					fmt.Fprint(w, `{"id":"test","mode":"fixture","revision":2,"status":"running"}`)
				case "/api/projects/p/system/simulations/test/evidence":
					var evidence struct {
						Status map[string]int
						Probes map[string]bool
					}
					if json.NewDecoder(r.Body).Decode(&evidence) != nil || evidence.Status["check-1"] != 201 || !evidence.Probes["check-1"] {
						t.Errorf("bad evidence %+v", evidence)
					}
					received <- true
					fmt.Fprint(w, `{}`)
				case "/api/projects/p/system/simulations/test":
					if status == "failed" {
						select {
						case <-received:
						case <-time.After(time.Second):
							t.Error("no evidence")
						}
					}
					fmt.Fprintf(w, `{"id":"test","status":%q,"passed":false}`, status)
				default:
					t.Error(r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer host.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			var res ScenarioResult
			s := Scenario{Name: "example", Assert: []AssertClause{{HTTP: "GET /local", ExpectStatus: 201}}}
			srv := &testServer{apiKey: "test", addr: strings.TrimPrefix(host.URL, "http://")}
			session, err := beginFixture(ctx, cancel, srv, "p", s, []int64{7}, "thread", time.Minute, 5, 1, &res)
			if status == "unavailable" {
				if err == nil {
					session.close()
					t.Fatal("silent local fallback")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer session.close()
			if status == "cancelled" {
				select {
				case <-ctx.Done():
					if ctx.Err() != context.Canceled {
						t.Fatal("server cancellation ignored")
					}
				case <-time.After(time.Second):
					t.Fatal("driver still running")
				}
				return
			}
			res.BudgetOK = true
			res.Asserts = []AssertResult{{OK: true, httpStatus: 201}}
			session.finish(&res, true)
			if res.OK || res.Error == "" {
				t.Fatal("local success overrode server failure")
			}
		})
	}
}
