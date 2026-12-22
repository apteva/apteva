package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"
)

const proposalsUsage = `apteva system proposals <command> [--project ID]
  list
  show ID
  create --base N --reason TEXT [--evaluation ID] --document FILE|-
  create --base N --reason TEXT --agent KEY [--instructions TEXT] [--model KEY] [--reasoning LEVEL]
  create --base N --reason TEXT --parent KEY --key KEY --template KEY [--name NAME]
  rollback --base N --reason TEXT --restore N
  test ID --version N [--wait] [--allow-models]
  cancel ID --version N
  apply ID --version N --yes
  reject ID --version N --yes [--note TEXT]
Output is JSON. A rollback creates a draft. Testing can deploy under an automatic policy.`

func runProposals(cfg AptevaConfig, args []string, stdin io.Reader, out, diagnostic io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		fmt.Fprintln(out, proposalsUsage)
		return nil
	}
	cmd, args := args[0], args[1:]
	fs := flag.NewFlagSet("proposals", flag.ContinueOnError)
	fs.SetOutput(diagnostic)
	project := fs.String("project", cfg.ProjectID, "project ID")
	fs.Bool("json", true, "return JSON")
	var input any
	var id, op string
	var wait bool
	switch cmd {
	case "list":
	case "create", "rollback":
		b := fs.Int("base", 0, "base revision")
		reason := fs.String("reason", "", "purpose of change")
		req := map[string]any{}
		input = req
		var restore int
		var evaluation, doc, agent, instructions, model, effort, parent, key, template, name string
		if cmd == "rollback" {
			fs.IntVar(&restore, "restore", 0, "revision to restore")
		} else {
			fs.StringVar(&evaluation, "evaluation", "", "failed evaluation id")
			fs.StringVar(&doc, "document", "", "YAML or JSON file")
			fs.StringVar(&agent, "agent", "", "agent key")
			fs.StringVar(&instructions, "instructions", "", "new instructions")
			fs.StringVar(&model, "model", "", "model binding")
			fs.StringVar(&effort, "reasoning", "", "reasoning effort")
			fs.StringVar(&parent, "parent", "", "parent agent")
			fs.StringVar(&key, "key", "", "new specialist key")
			fs.StringVar(&template, "template", "", "allowed template")
			fs.StringVar(&name, "name", "", "specialist name")
		}
		if e := fs.Parse(args); e != nil {
			return e
		}
		if *b <= 0 || strings.TrimSpace(*reason) == "" {
			return fmt.Errorf("provide --base and --reason")
		}
		req["base"] = *b
		req["reason"] = *reason
		if evaluation != "" {
			req["evaluation_id"] = evaluation
		}
		edit := agent != "" || instructions != "" || model != "" || effort != ""
		child := parent != "" || key != "" || template != "" || name != ""
		switch {
		case cmd == "rollback" && restore > 0 && restore < *b:
			req["restore"] = restore
		case doc != "" && !edit && !child:
			reader := stdin
			if doc != "-" {
				f, e := os.Open(doc)
				if e != nil {
					return e
				}
				defer f.Close()
				reader = f
			}
			raw, e := io.ReadAll(io.LimitReader(reader, (2<<20)+1))
			if e != nil {
				return e
			}
			if len(raw) == 0 || len(raw) > 2<<20 {
				return fmt.Errorf("expected 1 byte to 2 MiB of YAML or JSON")
			}
			req["document"] = string(raw)
		case doc == "" && !child && agent != "" && (instructions != "" || model != "" || effort != ""):
			req["agent"] = agent
			req["instructions"] = instructions
			req["model"] = model
			req["reasoning"] = effort
		case doc == "" && !edit && parent != "" && key != "" && template != "":
			req["create"] = map[string]string{"parent": parent, "key": key, "template": template, "name": name}
		default:
			return fmt.Errorf("%s", proposalsUsage)
		}
	case "show", "test", "apply", "reject", "cancel":
		if len(args) < 1 || args[0] == "" || strings.HasPrefix(args[0], "-") || strings.ContainsAny(args[0], "./\\?#%") {
			return fmt.Errorf("provide proposal ID")
		}
		id, args = args[0], args[1:]
		if cmd != "show" {
			version := fs.Int("version", 0, "reviewed proposal version")
			var allow, yes bool
			var note string
			if cmd == "test" {
				fs.BoolVar(&allow, "allow-models", false, "allow model charges")
				fs.BoolVar(&wait, "wait", false, "wait for verification")
			}
			if cmd == "reject" {
				fs.StringVar(&note, "note", "", "reason for rejection")
			}
			if cmd == "apply" || cmd == "reject" {
				fs.BoolVar(&yes, "yes", false, "confirm decision")
			}
			if e := fs.Parse(args); e != nil {
				return e
			}
			if *version <= 0 {
				return fmt.Errorf("provide --version")
			}
			if (cmd == "apply" || cmd == "reject") && !yes {
				return fmt.Errorf("review with show, then confirm with --yes")
			}
			input = map[string]any{"version": *version, "allow_models": allow, "note": note}
			op = "/" + cmd
		}
	default:
		return fmt.Errorf("%s", proposalsUsage)
	}
	if !fs.Parsed() {
		if e := fs.Parse(args); e != nil {
			return e
		}
	}
	if fs.NArg() != 0 || *project == "" || *project == "." || *project == ".." || strings.ContainsAny(*project, "/\\") {
		return fmt.Errorf("%s", proposalsUsage)
	}
	call, e := systemClient(cfg)
	if e != nil {
		return e
	}
	path := "/" + url.PathEscape(*project) + "/system/proposals"
	if id != "" {
		path += "/" + url.PathEscape(id)
	}
	result, e := call(path+op, input)
	if e != nil {
		return e
	}
	if wait {
		for {
			var q struct{ Status string }
			if json.Unmarshal(result, &q) != nil || q.Status == "" {
				return fmt.Errorf("invalid verification response")
			}
			if q.Status != "testing" {
				if q.Status != "verified" && q.Status != "deployed" {
					fmt.Fprintln(out, string(result))
					return fmt.Errorf("verification %s", q.Status)
				}
				break
			}
			time.Sleep(300 * time.Millisecond)
			result, e = call(path, nil)
			if e != nil {
				return e
			}
		}
	}
	_, e = fmt.Fprintln(out, string(result))
	return e
}
