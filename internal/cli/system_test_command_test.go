package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSimulationCommand(t *testing.T) {
	for _, args := range [][]string{{"--tier", "3", "--json", "fixtures"}, {"--server", "localhost", "--project-id", "p", "app-dir"}, {"--tier", "all", "."}} {
		if isSimulationTest(args) {
			t.Fatalf("legacy command shadowed: %q", args)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test" {
			t.Error("wrong credential")
		}
		switch r.URL.Path {
		case "/api/projects/p/system/scenarios":
			w.Write([]byte(`{"revision":7,"scenarios":{"review":{}}}`))
		case "/api/projects/p/system/simulations":
			var in map[string]any
			if json.NewDecoder(r.Body).Decode(&in) != nil || in["revision"] != float64(7) || in["scenario"] != "review" || in["mode"] != "scripted" || in["allow_models"] != false {
				t.Error(in)
			}
			w.Write([]byte(`{"id":"one","status":"failed","score":0,"passed":false}`))
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	cfg := AptevaConfig{ProjectID: "p", Remote: true, ServerURL: srv.URL, APIKey: "test"}
	var out bytes.Buffer
	args := []string{"--system", "--tier", "3", "--repeat", "2", "--json"}
	if !isSimulationTest(args) {
		t.Fatal("not recognized")
	}
	e := runSimulationTests(t.Context(), cfg, args, &out)
	var report struct {
		Failed  int
		Results []json.RawMessage
	}
	if e == nil || json.Unmarshal(out.Bytes(), &report) != nil || report.Failed != 2 || len(report.Results) != 2 {
		t.Fatal(e, out.String())
	}
}

func TestSimulationCommandSeparatesUnjudgedRuns(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/projects/p/system/scenarios" {
			w.Write([]byte(`{"revision":7,"scenarios":{"review":{}}}`))
			return
		}
		var in map[string]any
		if json.NewDecoder(r.Body).Decode(&in) != nil || in["memory"] != "copy" || in["mode"] != "simulated" {
			t.Error(in)
		}
		w.Write([]byte(`{"id":"one","status":"not_judged","score":100,"warnings":["crm has no saved tool list"]}`))
	}))
	defer srv.Close()
	cfg := AptevaConfig{ProjectID: "p", Remote: true, ServerURL: srv.URL, APIKey: "test"}
	var out bytes.Buffer
	e := runSimulationTests(t.Context(), cfg, []string{"--system", "--memory", "copy", "--mode", "simulated", "--allow-models"}, &out)
	if e == nil || !strings.Contains(e.Error(), "1 simulations ran but could not be judged") || !strings.Contains(out.String(), "no saved tool list") {
		t.Fatal(e, out.String())
	}
}
