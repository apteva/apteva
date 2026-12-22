package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

// Positional app tests provision local fixtures before starting their simulation.
func isSimulationTest(args []string) bool {
	for _, arg := range args {
		k, _, _ := strings.Cut(arg, "=")
		switch strings.TrimLeft(k, "-") {
		case "system", "scenario", "scenario-file", "project", "revision", "compare", "agent", "repeat", "allow-models", "mode", "memory":
			if strings.HasPrefix(k, "-") {
				return true
			}
		}
	}
	return false
}
func runSimulationTests(ctx context.Context, cfg AptevaConfig, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("test --system", flag.ContinueOnError)
	fs.Bool("system", true, "run saved project scenarios")
	pid := fs.String("project", cfg.ProjectID, "project ID")
	scenario := fs.String("scenario", "", "one scenario key")
	file := fs.String("scenario-file", "", "standalone YAML or JSON scenario")
	revision := fs.Int("revision", 0, "revision, default current")
	compare := fs.Int("compare", 0, "baseline revision")
	agent := fs.String("agent", "", "test one agent")
	repeat := fs.Int("repeat", 1, "repetitions per scenario")
	mode := fs.String("mode", "scripted", "scripted (routing check, no model), simulated or sandbox")
	memory := fs.String("memory", "", "none, or copy for a throwaway copy of live memory")
	allow := fs.Bool("allow-models", false, "allow model spending")
	machine := fs.Bool("json", false, "write machine-readable reports")
	tier := fs.String("tier", "3", "system tests are Tier 3")
	if e := fs.Parse(args); e != nil {
		return e
	}
	if fs.NArg() != 0 || *tier != "3" || *repeat < 1 || *repeat > 100 || *revision < 0 || *compare < 0 || *pid == "" || *pid == "." || *pid == ".." || strings.ContainsAny(*pid, "/\\") {
		return fmt.Errorf("provide --project ID and 1 to 100 repetitions for Tier 3")
	}
	call, e := systemClient(cfg)
	if e != nil {
		return e
	}
	path := "/" + url.PathEscape(*pid) + "/system"
	var doc string
	if *file != "" {
		b, e := os.ReadFile(*file)
		if e != nil {
			return e
		}
		if len(b) == 0 || len(b) > 240<<10 {
			return fmt.Errorf("scenario must contain 1 byte to 240 KiB")
		}
		doc = string(b)
		if *scenario == "" {
			*scenario = "local"
		}
	}
	var list struct {
		Revision  int
		Scenarios map[string]json.RawMessage
	}
	b, e := call(fmt.Sprintf("%s/scenarios?revision=%d", path, *revision), nil)
	if e != nil {
		return e
	}
	if json.Unmarshal(b, &list) != nil || list.Revision <= 0 {
		return fmt.Errorf("invalid scenarios response")
	}
	var names []string
	if *scenario != "" {
		names = []string{*scenario}
	} else {
		for k := range list.Scenarios {
			names = append(names, k)
		}
		sort.Strings(names)
	}
	if len(names) == 0 {
		return fmt.Errorf("no scenarios in revision %d", list.Revision)
	}
	path += "/simulations"
	run := func(key string, n int) (simulationReceipt, json.RawMessage, error) {
		v, data, e := startTestSimulation(call, path, map[string]any{"scenario": key, "agent": *agent, "revision": n, "mode": *mode, "allow_models": *allow, "document": doc, "memory": *memory})
		if e != nil {
			return v, nil, e
		}
		v, data, e = waitTestSimulation(ctx, call, path+"/"+url.PathEscape(v.ID), v, data)
		if e != nil {
			return v, nil, e
		}
		if !*machine {
			fmt.Fprintf(out, "%s  r%d  %s  %d/100  %s %s\n", key, n, v.Status, v.Score, v.ID, v.Error)
			for _, text := range v.Warnings {
				fmt.Fprintln(out, "  "+text)
			}
		}
		return v, data, nil
	}
	failed, unjudged := 0, 0
	results := []map[string]json.RawMessage{}
	for _, name := range names {
		for range *repeat {
			item := map[string]json.RawMessage{}
			var base simulationReceipt
			if *compare > 0 {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				base, item["baseline"], e = run(name, *compare)
				if e != nil {
					return e
				}
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			v, data, e := run(name, list.Revision)
			if e != nil {
				return e
			}
			item["run"] = data
			if v.Status == "not_judged" {
				unjudged++
			} else if !v.Passed {
				failed++
			}
			if *compare > 0 {
				diff, e := call(path+"/"+url.PathEscape(v.ID)+"/compare?with="+url.QueryEscape(base.ID), nil)
				if e != nil {
					return e
				}
				item["comparison"] = diff
				if !*machine {
					fmt.Fprintln(out, string(diff))
				}
			}
			results = append(results, item)
		}
	}
	if *machine {
		if e = json.NewEncoder(out).Encode(map[string]any{"results": results, "failed": failed, "not_judged": unjudged}); e != nil {
			return e
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d simulations failed", failed)
	}
	if unjudged > 0 {
		return fmt.Errorf("%d simulations ran but could not be judged. Judge them again in Testing", unjudged)
	}
	return nil
}

type simulationReceipt struct {
	ID, Status, Scenario, Mode, Error string
	Revision, Score                   int
	Passed                            bool
	Warnings                          []string
}
type simulationCall func(string, any) ([]byte, error)

func startTestSimulation(call simulationCall, path string, request any) (simulationReceipt, json.RawMessage, error) {
	var v simulationReceipt
	data, e := call(path, request)
	if e != nil {
		return v, nil, e
	}
	if json.Unmarshal(data, &v) != nil || v.ID == "" || v.ID == "." || v.ID == ".." || strings.ContainsAny(v.ID, "/\\") || v.Status == "" {
		return v, nil, fmt.Errorf("invalid simulation receipt")
	}
	return v, data, nil
}

func waitTestSimulation(ctx context.Context, call simulationCall, endpoint string, v simulationReceipt, data json.RawMessage) (simulationReceipt, json.RawMessage, error) {
	id := v.ID
	for v.Status == "running" {
		select {
		case <-ctx.Done():
			_, _ = call(endpoint+"/cancel", struct{}{})
			return v, nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
		var e error
		data, e = call(endpoint, nil)
		if e != nil {
			return v, nil, e
		}
		v = simulationReceipt{}
		if json.Unmarshal(data, &v) != nil || v.ID != id || v.Status == "" {
			return v, nil, fmt.Errorf("invalid simulation report")
		}
	}
	return v, data, nil
}
