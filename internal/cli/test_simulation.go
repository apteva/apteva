package cli

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Limit strict decoding to the new sections. Keep compatibility with
// existing app-specific scenario fields outside the runner schema.
func validateTimingFields(body []byte) error {
	var sections map[string]yaml.Node
	if err := yaml.Unmarshal(body, &sections); err != nil {
		return err
	}
	for _, key := range []string{"simulation", "completion", "timeline", "operator"} {
		section, ok := sections[key]
		if !ok {
			continue
		}
		data, err := yaml.Marshal(&section)
		if err != nil {
			return err
		}
		dec := yaml.NewDecoder(bytes.NewReader(data))
		dec.KnownFields(true)
		switch key {
		case "simulation":
			err = dec.Decode(&SimulationSpec{})
		case "completion":
			err = dec.Decode(&CompletionSpec{})
		case "operator":
			err = dec.Decode(&OperatorSpec{})
		case "timeline":
			err = dec.Decode(&[]TimelineEvent{})
		}
		if err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	return nil
}

// Only scenario-owned durations are compressible. Core, networking and the
// test deadline all stay on the wall clock.
type SimulationSpec struct {
	Mode      string            `yaml:"mode,omitempty"`
	Speed     float64           `yaml:"speed,omitempty"`
	Horizon   string            `yaml:"horizon,omitempty"`
	Intervals map[string]string `yaml:"intervals,omitempty"`
}

type CompletionSpec struct {
	Mode string `yaml:"mode,omitempty"`
}

type TimelineEvent struct {
	At    string         `yaml:"at"`
	Event string         `yaml:"event"`
	App   string         `yaml:"app"`
	Tool  string         `yaml:"tool"`
	Args  map[string]any `yaml:"args,omitempty"`
}

type simulationPlan struct {
	operator             *operatorPolicy
	mode, completion     string
	speed                float64
	horizon, wallHorizon time.Duration
	offsets              []time.Duration
	env                  map[string]string
}

type TimingResult struct {
	Mode           string   `json:"mode"`
	Speed          float64  `json:"speed"`
	Completion     string   `json:"completion"`
	Horizon        string   `json:"horizon,omitempty"`
	WallMS         int64    `json:"wall_ms"`
	ScenarioMS     int64    `json:"scenario_ms"`
	HorizonReached bool     `json:"horizon_reached"`
	Events         []string `json:"events,omitempty"`
}

var intervalName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*$`)

func scenarioDuration(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if strings.HasSuffix(raw, "d") {
		days, err := strconv.ParseUint(strings.TrimSuffix(raw, "d"), 10, 32)
		if err != nil || days > uint64(math.MaxInt64/(24*time.Hour)) {
			return 0, fmt.Errorf("invalid number of 24-hour days %q", raw)
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	return time.ParseDuration(raw)
}

func (p simulationPlan) scale(raw string) (time.Duration, error) {
	d, err := scenarioDuration(raw)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("expected a positive duration, got %q", raw)
	}
	if p.speed == 1 {
		return d, nil
	}
	scaled := time.Duration(math.Round(float64(d) / p.speed))
	if scaled <= 0 {
		return 0, fmt.Errorf("%q rounds below timer resolution at speed %g", raw, p.speed)
	}
	return scaled, nil
}

func (p simulationPlan) ready(elapsed time.Duration, sent int) bool {
	return sent == len(p.offsets) && elapsed >= p.wallHorizon
}

func (p simulationPlan) report(elapsed time.Duration, events []string) *TimingResult {
	ms := float64(elapsed) / float64(time.Millisecond) * p.speed
	ms = math.Min(ms, float64(math.MaxInt64/int64(time.Millisecond)))
	r := &TimingResult{Mode: p.mode, Speed: p.speed, Completion: p.completion, WallMS: elapsed.Milliseconds(), ScenarioMS: int64(ms), Events: events}
	if p.horizon > 0 {
		r.Horizon = p.horizon.String()
		r.HorizonReached = elapsed >= p.wallHorizon
	}
	return r
}

// Validate every scenario before bootstrapping a server or starting an agent.
// Apply to each attempt's private clone so repeated runs compress exactly once.
func prepareSimulation(s *Scenario, opts testOpts) (simulationPlan, error) {
	spec := s.Simulation
	if opts.timeMode != "" {
		spec.Mode = opts.timeMode
		if spec.Mode == "realtime" {
			spec.Speed = 1
		}
	}
	if opts.speed != 0 {
		spec.Speed = opts.speed
	}
	if opts.horizon != "" {
		spec.Horizon = opts.horizon
	}
	p := simulationPlan{mode: spec.Mode, speed: spec.Speed, completion: s.Completion.Mode}
	if p.mode == "" {
		p.mode = "realtime"
	}
	switch p.mode {
	case "virtual":
		return p, fmt.Errorf("virtual time needs a shared clock in Core, Server and participating apps; use accelerated for scenario-owned durations")
	case "realtime":
		if p.speed != 0 && p.speed != 1 {
			return p, fmt.Errorf("speed requires accelerated mode")
		}
		p.speed = 1
	case "accelerated":
		if p.speed <= 1 || math.IsNaN(p.speed) || math.IsInf(p.speed, 0) {
			return p, fmt.Errorf("accelerated mode requires a finite speed greater than 1")
		}
	default:
		return p, fmt.Errorf("unknown time mode %q", p.mode)
	}
	if s.Budget.Scope != "" && s.Budget.Scope != "runner" && s.Budget.Scope != "project" {
		return p, fmt.Errorf("budget.scope must be runner or project")
	}
	if len(s.Setup.Topology.Nodes) > 0 && (s.Budget.Scope == "project" || len(s.Timeline) > 0 || len(s.Setup.Driver) > 0) {
		return p, fmt.Errorf("topology does not support project budgets, timelines or drivers")
	}
	timeout := opts.timeout
	if s.Timeout != "" {
		parsed, err := time.ParseDuration(s.Timeout)
		if err != nil || parsed <= 0 {
			return p, fmt.Errorf("invalid wall timeout %q", s.Timeout)
		}
		timeout = parsed
	}
	if spec.Horizon != "" {
		d, err := p.scale(spec.Horizon)
		if err != nil {
			return p, fmt.Errorf("horizon: %w", err)
		}
		p.wallHorizon = d
		p.horizon, _ = scenarioDuration(spec.Horizon)
		if timeout > 0 && d >= timeout {
			return p, fmt.Errorf("wall timeout %s must exceed the %s effective horizon plus startup time", timeout, d)
		}
		if p.completion == "" {
			p.completion = "horizon"
		}
	}
	switch p.completion {
	case "", "assertions":
		p.completion = "assertions"
		if p.horizon > 0 {
			return p, fmt.Errorf("a horizon requires completion.mode horizon")
		}
	case "driver":
		if len(s.Setup.Driver) == 0 || p.horizon > 0 || s.SettleFor != "" {
			return p, fmt.Errorf("driver completion requires setup.driver without horizon or settle_for")
		}
	case "horizon":
		if p.horizon == 0 {
			return p, fmt.Errorf("horizon completion requires a horizon")
		}
		if s.SettleFor != "" {
			return p, fmt.Errorf("settle_for applies to assertion completion only")
		}
	default:
		return p, fmt.Errorf("unknown completion.mode %q", p.completion)
	}
	if len(s.Timeline) > 0 && s.Setup.App.ReuseExisting {
		return p, fmt.Errorf("timeline requires local sidecars")
	}
	var prev time.Duration
	for i, e := range s.Timeline {
		at, err := scenarioDuration(e.At)
		if err != nil || at < prev || (p.horizon > 0 && at > p.horizon) {
			return p, fmt.Errorf("timeline entry %d must be in chronological order within the horizon", i+1)
		}
		if strings.TrimSpace(e.Event) == "" || strings.TrimSpace(e.App) == "" || strings.TrimSpace(e.Tool) == "" {
			return p, fmt.Errorf("timeline entry %d requires event, app and tool", i+1)
		}
		prev = at
		var offset time.Duration
		if at > 0 {
			offset, err = p.scale(e.At)
			if err != nil {
				return p, err
			}
		}
		if timeout > 0 && offset >= timeout {
			return p, fmt.Errorf("timeline entry %d must precede the wall timeout", i+1)
		}
		p.offsets = append(p.offsets, offset)
	}
	if p.speed > 1 && s.Setup.InitialWake != nil {
		wake := s.Setup.InitialWake
		for _, field := range []*string{&wake.After, &wake.Sleep} {
			if *field == "" && field == &wake.Sleep {
				continue
			}
			d, err := p.scale(*field)
			if err != nil || d < 500*time.Millisecond || d > 24*time.Hour {
				return p, fmt.Errorf("accelerated initial_wake must be between 500ms and 24h after scaling")
			}
			*field = d.String()
		}
	}
	if s.Operator != nil {
		if len(s.Setup.Driver) == 0 {
			return p, fmt.Errorf("operator requires setup.driver")
		}
		pol, err := parseOperator(*s.Operator)
		if err != nil {
			return p, err
		}
		p.operator = pol
	}
	if p.operator == nil && spec.Mode == "" && spec.Horizon == "" && len(spec.Intervals) == 0 && len(s.Timeline) == 0 && s.Completion.Mode == "" {
		return p, nil
	}
	p.env = map[string]string{"APTEVA_TEST_TIME_MODE": p.mode, "APTEVA_TEST_SPEED": strconv.FormatFloat(p.speed, 'g', -1, 64)}
	if p.horizon > 0 {
		p.env["APTEVA_TEST_HORIZON"] = p.horizon.String()
		p.env["APTEVA_TEST_WALL_HORIZON"] = p.wallHorizon.String()
	}
	for k, v := range spec.Intervals {
		key := "APTEVA_TEST_INTERVAL_" + strings.ToUpper(k)
		if !intervalName.MatchString(k) || p.env[key] != "" {
			return p, fmt.Errorf("invalid or duplicate interval name %q", k)
		}
		d, err := p.scale(v)
		if err != nil {
			return p, fmt.Errorf("interval %s: %w", k, err)
		}
		p.env[key] = d.String()
	}
	expandScenarioRuntime(s, p.env)
	applyApp := func(app *AppSetup) {
		if app.ReuseExisting {
			return
		}
		if app.Env == nil {
			app.Env = map[string]string{}
		}
		for _, values := range []map[string]string{app.Config, app.Env} {
			for key, val := range values {
				for name, value := range p.env {
					val = strings.ReplaceAll(val, "${"+name+"}", value)
				}
				values[key] = val
			}
		}
		for k, v := range p.env {
			app.Env[k] = v
		}
	}
	applyApp(&s.Setup.App)
	for i := range s.Setup.Apps {
		applyApp(&s.Setup.Apps[i])
	}
	return p, nil
}

// Deliver fixture changes directly to a local sidecar. The runner never
// synthesizes an agent wake or impersonates an agent to make the change.
func deliverTimelineEvent(ctx context.Context, e TimelineEvent, sidecars map[string]string, project string) error {
	url := sidecars[e.App]
	if url == "" {
		return fmt.Errorf("no local sidecar for %q", e.App)
	}
	headers := http.Header{}
	headers.Set("X-Apteva-Project-ID", project)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return callPeerMCPContext(ctx, url, e.Tool, e.Args, headers)
}

// A preview includes resolved timings only. Exclude credentials, driver
// arguments, directives and fixture payloads even when supplied via env.
type simulationPreview struct {
	Note        string            `json:"note,omitempty"`
	Scenario    string            `json:"scenario"`
	Mode        string            `json:"mode"`
	Speed       float64           `json:"speed"`
	Completion  string            `json:"completion"`
	Horizon     string            `json:"horizon,omitempty"`
	WallHorizon string            `json:"wall_horizon,omitempty"`
	Timeout     string            `json:"wall_timeout"`
	Intervals   map[string]string `json:"wall_intervals,omitempty"`
	InitialWake string            `json:"wall_initial_wake,omitempty"`
	Timeline    []previewEvent    `json:"timeline,omitempty"`
	Operator    bool              `json:"operator,omitempty"`
	UsageScope  string            `json:"usage_scope"`
}
type previewEvent struct {
	Event  string `json:"event"`
	At     string `json:"at"`
	WallAt string `json:"wall_at"`
}

func (p simulationPlan) preview(s Scenario, opts testOpts) simulationPreview {
	result := simulationPreview{Scenario: s.Name, Mode: p.mode, Speed: p.speed, Completion: p.completion, Timeout: s.Timeout, Operator: p.operator != nil, UsageScope: s.Budget.Scope}
	if p.speed > 1 {
		result.Note = "App and driver timers change only when they use the scaled intervals. Core runs on wall time."
	}
	if result.Timeout == "" {
		result.Timeout = opts.timeout.String()
	}
	if result.UsageScope == "" {
		result.UsageScope = "runner"
		if p.env != nil && opts.projectID == "" && len(s.Setup.Topology.Nodes) == 0 {
			result.UsageScope = "project"
		}
	}
	if p.horizon > 0 {
		result.Horizon = p.horizon.String()
		result.WallHorizon = p.wallHorizon.String()
	}
	if s.Setup.InitialWake != nil {
		result.InitialWake = s.Setup.InitialWake.After
	}
	result.Intervals = map[string]string{}
	for name := range s.Simulation.Intervals {
		result.Intervals[name] = p.env["APTEVA_TEST_INTERVAL_"+strings.ToUpper(name)]
	}
	for i, e := range s.Timeline {
		result.Timeline = append(result.Timeline, previewEvent{e.Event, e.At, p.offsets[i].String()})
	}
	return result
}
