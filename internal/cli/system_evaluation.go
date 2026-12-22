package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"
)

func runEvaluationCommand(cfg AptevaConfig, cmd string, args []string, out, diagnostic io.Writer) error {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(diagnostic)
	project := fs.String("project", cfg.ProjectID, "project id")
	var base int
	var wait, cancel, allow bool
	var id string
	var agent int64
	fields := map[string]*string{}
	switch cmd {
	case "evaluate":
		fs.IntVar(&base, "base", 0, "current revision")
		fs.BoolVar(&wait, "wait", false, "wait for a final report")
		fs.BoolVar(&allow, "allow-models", false, "allow model charges for this run")
	case "evaluation":
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			id, args = args[0], args[1:]
		}
		fs.BoolVar(&cancel, "cancel", false, "cancel evaluation")
	case "capture":
		for _, key := range []string{"trace", "activity", "execution", "message", "expected", "reply", "snapshot"} {
			fields[key] = fs.String(key, "", key)
		}
		fs.Int64Var(&agent, "agent-id", 0, "agent id")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	valid := func(v string) bool { return v != "" && v != "." && v != ".." && !strings.ContainsAny(v, "/\\") }
	if !valid(*project) || fs.NArg() != 0 {
		return fmt.Errorf("%s", systemUsage)
	}
	path := "/" + url.PathEscape(*project) + "/system"
	var in any
	op := "/health"
	switch cmd {
	case "evaluate":
		if base <= 0 {
			return fmt.Errorf("provide --base N")
		}
		op = "/evaluations"
		in = map[string]any{"base": base, "allow_models": allow}
	case "evaluation":
		if !valid(id) {
			return fmt.Errorf("provide an evaluation ID")
		}
		op = "/evaluations/" + url.PathEscape(id)
		if cancel {
			op += "/cancel"
			in = struct{}{}
		}
	case "capture":
		req := map[string]any{}
		sources := 0
		for key, v := range fields {
			if *v == "" {
				continue
			}
			if key == "trace" || key == "activity" || key == "execution" {
				key += "_id"
				sources++
			}
			req[key] = *v
		}
		if sources != 1 || (*fields["execution"] != "" && agent < 1) || agent < 0 {
			return fmt.Errorf("provide --trace, --activity or --agent-id and --execution")
		}
		if agent > 0 {
			req["agent_id"] = agent
		}
		op = "/capture"
		in = req
	}
	call, err := systemClient(cfg)
	if err != nil {
		return err
	}
	for {
		data, e := call(path+op, in)
		if e != nil {
			return e
		}
		if cmd == "capture" {
			var d struct {
				Scenario json.RawMessage
				Warnings []string
				Base     int
			}
			if json.Unmarshal(data, &d) != nil || len(d.Scenario) == 0 {
				return fmt.Errorf("invalid captured scenario")
			}
			fmt.Fprintf(diagnostic, "Draft for test set %d. Review before saving.\n", d.Base)
			for _, w := range d.Warnings {
				fmt.Fprintln(diagnostic, w)
			}
			data = d.Scenario
		}
		if wait {
			var r struct{ ID, Status string }
			if json.Unmarshal(data, &r) != nil || !valid(r.ID) || r.Status == "" {
				return fmt.Errorf("invalid evaluation report")
			}
			if r.Status == "running" {
				op = "/evaluations/" + url.PathEscape(r.ID)
				in = nil
				time.Sleep(time.Second)
				continue
			}
			if r.Status != "passed" {
				fmt.Fprintln(out, string(data))
				return fmt.Errorf("evaluation %s", r.Status)
			}
		}
		_, e = fmt.Fprintln(out, string(data))
		return e
	}
}
