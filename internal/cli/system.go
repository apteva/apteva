package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/apteva/apteva/internal/cli/transport"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

const systemUsage = `apteva system <command> [file|-] [--project ID]

  export [--revision N] [--json]   Write YAML or JSON to stdout
  export --package                 Include apps, their setup and the dashboard
  validate FILE                    Check the document and local dependencies
  diff FILE                        Preview changes against the project
  apply FILE [--yes]               Preview, then apply with --yes
  import FILE [--install] [--yes]  Preview a package, then add it with --yes
  health                           Inspect evaluation history and current health
  evaluate --base N [--wait] [--allow-models]
  evaluation ID [--cancel]         Inspect a report or cancel a running evaluation
  capture --trace ID | --activity ID | --agent-id N --execution ID
          [--message TEXT] [--reply TEXT] [--expected TEXT] [--snapshot ID]
  proposals help                   Draft, test, compare and deploy changes
  versions                         List revisions
  restore N [--yes]                Preview, then restore with --yes

Use --new NAME with apply or import --yes to create a project first. If dependencies
are missing, bind them in the new empty project and retry with --project ID.
Uses the active Apteva config or APTEVA_HOME. Model-backed evaluations require --allow-models.`

func cmdSystem(args []string) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "help" {
		fmt.Println(systemUsage)
		return 0
	}
	if err := runSystem(loadAptevaConfig(), args, os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}
func runSystem(cfg AptevaConfig, args []string, stdin io.Reader, out, diagnostic io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("%s", systemUsage)
	}
	cmd, args := args[0], args[1:]
	switch cmd {
	case "health", "evaluate", "evaluation", "capture":
		return runEvaluationCommand(cfg, cmd, args, out, diagnostic)
	}
	if cmd == "proposals" {
		return runProposals(cfg, args, stdin, out, diagnostic)
	}
	fs := flag.NewFlagSet("system", flag.ContinueOnError)
	fs.SetOutput(diagnostic)
	project := fs.String("project", cfg.ProjectID, "project id")
	create := fs.String("new", "", "create a new project")
	yes := fs.Bool("yes", false, "apply the validated plan")
	asJSON := fs.Bool("json", false, "export JSON")
	revision := fs.Int("revision", 0, "revision to export")
	pack := fs.Bool("package", false, "export the whole project")
	install := fs.Bool("install", false, "install missing apps from the registry before the preview")
	var param string
	if len(args) > 0 && (!strings.HasPrefix(args[0], "-") || args[0] == "-") {
		param, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 1 && param == "" {
		param = fs.Arg(0)
	} else if fs.NArg() > 0 {
		return fmt.Errorf("%s", systemUsage)
	}
	input := map[string]any{}
	switch cmd {
	case "export", "versions":
		if param != "" || *revision < 0 || cmd == "versions" && (*revision != 0 || *pack) || *pack && *revision != 0 {
			return fmt.Errorf("%s", systemUsage)
		}
	case "validate", "diff", "apply", "import":
		if param == "" {
			return fmt.Errorf("provide a definition file or -")
		}
		reader := stdin
		if param != "-" {
			file, e := os.Open(param)
			if e != nil {
				return e
			}
			defer file.Close()
			reader = file
		}
		b, e := io.ReadAll(io.LimitReader(reader, (2<<20)+1))
		if e != nil {
			return e
		}
		if len(b) == 0 || len(b) > 2<<20 {
			return fmt.Errorf("expected 1 byte to 2 MiB of YAML or JSON")
		}
		input["document"] = string(b)
	case "restore":
		n, e := strconv.Atoi(param)
		if e != nil || n < 1 {
			return fmt.Errorf("positive revision required")
		}
		input["restore"] = n
	default:
		return fmt.Errorf("%s", systemUsage)
	}
	call, err := systemClient(cfg)
	if err != nil {
		return err
	}
	if *create != "" {
		explicit := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "project" {
				explicit = true
			}
		})
		if cmd != "apply" && cmd != "import" || !*yes || explicit {
			return fmt.Errorf("--new requires apply or import --yes without --project")
		}
		b, e := call("", map[string]string{"name": *create})
		if e != nil {
			return e
		}
		var p struct{ ID string }
		if json.Unmarshal(b, &p) != nil || p.ID == "" {
			return fmt.Errorf("invalid project receipt")
		}
		*project = p.ID
		if cmd == "apply" {
			input["keep_project_name"] = true
		}
		fmt.Fprintln(diagnostic, "Created project", p.ID)
	}
	if *project == "" || *project == "." || *project == ".." || strings.ContainsAny(*project, "/\\") {
		return fmt.Errorf("provide --project ID")
	}
	path := "/" + url.PathEscape(*project) + "/system"
	if cmd == "export" || cmd == "versions" {
		if cmd == "versions" {
			path += "/versions"
		} else if *pack {
			path += "/package"
		} else if *revision > 0 {
			path += fmt.Sprintf("/versions/%d", *revision)
		}
		b, e := call(path, nil)
		if e != nil {
			return e
		}
		if cmd == "versions" {
			_, e = out.Write(b)
			return e
		}
		var v struct {
			YAML       string
			Definition json.RawMessage
			Package    json.RawMessage
			Warnings   []string
		}
		if e = json.Unmarshal(b, &v); *pack {
			v.Definition = v.Package
		}
		if e != nil || v.YAML == "" || v.Definition == nil {
			return fmt.Errorf("invalid export")
		}
		for _, msg := range v.Warnings {
			fmt.Fprintln(diagnostic, msg)
		}
		if *asJSON {
			_, e = fmt.Fprintln(out, string(v.Definition))
		} else {
			_, e = io.WriteString(out, v.YAML)
		}
		return e
	}
	op := "/diff"
	if cmd == "validate" {
		op = "/validate"
	}
	apply := path + "/apply"
	if cmd == "import" {
		op, apply = "/package/preview", path+"/package/apply"
		if *install {
			input["install"] = true
		}
	}
	b, e := call(path+op, input)
	if e != nil {
		return e
	}
	delete(input, "install")
	var plan struct {
		Base     int
		Plan     string
		Problems []string
	}
	if json.Unmarshal(b, &plan) != nil || plan.Base <= 0 || plan.Plan == "" && len(plan.Problems) == 0 {
		return fmt.Errorf("invalid preview")
	}
	if cmd == "validate" || cmd == "diff" || !*yes || len(plan.Problems) > 0 {
		fmt.Fprintln(out, string(b))
		if len(plan.Problems) > 0 {
			return fmt.Errorf("resolve the listed problems before applying")
		}
		if cmd == "apply" || cmd == "import" || cmd == "restore" {
			fmt.Fprintln(diagnostic, "Preview only. Use --yes to apply.")
		}
		return nil
	}
	input["base"] = plan.Base
	input["plan"] = plan.Plan
	result, e := call(apply, input)
	if e != nil {
		return e
	}
	var receipt struct {
		Revision int
		Warnings []string
		Failed   map[string]string
	}
	if json.Unmarshal(result, &receipt) != nil || receipt.Revision <= 0 {
		return fmt.Errorf("invalid apply receipt")
	}
	for _, msg := range receipt.Warnings {
		fmt.Fprintln(diagnostic, msg)
	}
	fmt.Fprintf(out, "Project %s at revision %d\n", *project, receipt.Revision)
	if len(receipt.Failed) > 0 {
		for _, name := range slices.Sorted(maps.Keys(receipt.Failed)) {
			fmt.Fprintf(diagnostic, "%s was not imported: %s\n", name, receipt.Failed[name])
		}
		return fmt.Errorf("the team was added. Fix the parts above and import the same file again")
	}
	return nil
}

func systemClient(cfg AptevaConfig) (func(string, any) ([]byte, error), error) {
	base := strings.TrimRight(cfg.ServerURL, "/")
	if !cfg.Remote {
		port := cfg.ServerPort
		if port == 0 {
			port = defaultServerPort
		}
		base = fmt.Sprintf("http://127.0.0.1:%d", port)
	}
	if cfg.APIKey == "" || base == "" {
		return nil, fmt.Errorf("configure the Apteva API key and server first")
	}
	client := &http.Client{Timeout: 90 * time.Second}
	return func(path string, data any) ([]byte, error) {
		return transport.Request(context.Background(), client, base, cfg.APIKey, path, data)
	}, nil
}

//go:generate sh -c "mkdir -p transport && cp ../../../app-sdk/agentsystem/transport/client.go ../../../app-sdk/agentsystem/transport/fixture.go transport/"
