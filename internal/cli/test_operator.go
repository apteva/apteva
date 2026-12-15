package cli

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"
)

// A decision is a reply to the local driver. No application, account or
// conversation is modified by this service.
type OperatorSpec struct {
	Start         string `yaml:"start,omitempty"`
	ResponseDelay string `yaml:"response_delay,omitempty"`
	Availability  struct {
		Timezone string   `yaml:"timezone,omitempty"`
		Weekdays []string `yaml:"weekdays,omitempty"`
		Hours    string   `yaml:"hours,omitempty"`
	} `yaml:"availability,omitempty"`
	Decisions []operatorRule `yaml:"decisions"`
}

type operatorRule struct {
	Match   string   `yaml:"match"`
	Action  string   `yaml:"action,omitempty"`
	Maximum *float64 `yaml:"maximum_amount,omitempty"`
}

type operatorPolicy struct {
	start       time.Time
	location    *time.Location
	delay       time.Duration
	days        [7]bool
	open, close int
	rules       map[string]operatorRule
}

func parseOperator(spec OperatorSpec) (*operatorPolicy, error) {
	var err error
	a := spec.Availability
	p := &operatorPolicy{location: time.UTC, close: 24 * 60, rules: map[string]operatorRule{}}
	if spec.Start != "" {
		p.start, err = time.Parse(time.RFC3339, spec.Start)
		if err != nil {
			return nil, fmt.Errorf("operator.start must be RFC3339")
		}
	}
	if spec.ResponseDelay != "" {
		p.delay, err = scenarioDuration(spec.ResponseDelay)
		if err != nil || p.delay < 0 {
			return nil, fmt.Errorf("invalid operator.response_delay")
		}
	}
	if a.Timezone != "" {
		p.location, err = time.LoadLocation(a.Timezone)
		if err != nil {
			return nil, fmt.Errorf("operator timezone: %w", err)
		}
	}
	if a.Hours != "" {
		from, to, _ := strings.Cut(a.Hours, "-")
		start, e1 := time.Parse("15:04", from)
		end, e2 := time.Parse("15:04", to)
		if e1 != nil || e2 != nil || !start.Before(end) {
			return nil, fmt.Errorf("operator hours require a same-day HH:MM-HH:MM range")
		}
		p.open = start.Hour()*60 + start.Minute()
		p.close = end.Hour()*60 + end.Minute()
	}
	for i := range p.days {
		p.days[i] = len(a.Weekdays) == 0
	}
	for _, day := range a.Weekdays {
		found := false
		for i := range p.days {
			if strings.EqualFold(day, time.Weekday(i).String()[:3]) {
				p.days[i] = true
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("invalid operator weekday %q", day)
		}
	}
	for _, r := range spec.Decisions {
		if r.Maximum != nil {
			if *r.Maximum < 0 || math.IsNaN(*r.Maximum) || math.IsInf(*r.Maximum, 0) {
				return nil, fmt.Errorf("invalid operator maximum")
			}
			if r.Action == "" {
				r.Action = "approve"
			}
		}
		if strings.TrimSpace(r.Match) == "" || p.rules[r.Match].Match != "" || (r.Action != "approve" && r.Action != "deny") {
			return nil, fmt.Errorf("invalid or duplicate operator rule %q", r.Match)
		}
		p.rules[r.Match] = r
	}
	return p, nil
}

func (p *operatorPolicy) available(at time.Time) time.Time {
	t := at.Add(p.delay).In(p.location)
	for {
		minute := t.Hour()*60 + t.Minute()
		if p.days[t.Weekday()] && minute < p.close {
			if minute >= p.open {
				return t
			}
			return time.Date(t.Year(), t.Month(), t.Day(), p.open/60, p.open%60, 0, 0, p.location)
		}
		t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, p.location)
	}
}

type operatorRequest struct {
	ID     string   `json:"id"`
	Match  string   `json:"match"`
	Amount *float64 `json:"amount"`
}

type operatorReply struct {
	Action  string    `json:"action"`
	ReadyAt time.Time `json:"ready_at"`
}

type operatorRecord struct {
	request   operatorRequest
	reply     operatorReply
	delivered bool
}

type operatorSummary struct {
	Approved int `json:"approved"`
	Denied   int `json:"denied"`
	Pending  int `json:"pending"`
}

type scenarioOperator struct {
	mu      sync.Mutex
	records map[string]*operatorRecord
	policy  *operatorPolicy
	start   time.Time
	speed   float64
}

func (o *scenarioOperator) decide(req operatorRequest, now time.Time) (operatorReply, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	rec := o.records[req.ID]
	if rec == nil {
		origin := o.policy.start
		if origin.IsZero() {
			origin = o.start
		}
		elapsed := time.Duration(float64(now.Sub(o.start)) * o.speed)
		scenarioNow := origin.Add(elapsed)
		due := o.policy.available(scenarioNow)
		ready := now.Add(time.Duration(math.Ceil(float64(due.Sub(scenarioNow)) / o.speed)))
		action := "deny"
		rule := o.policy.rules[req.Match]
		if rule.Action == "approve" && (rule.Maximum == nil || (req.Amount != nil && *req.Amount <= *rule.Maximum)) {
			action = "approve"
		}
		rec = &operatorRecord{request: req, reply: operatorReply{action, ready}}
		o.records[req.ID] = rec
	} else {
		prev := rec.request
		if prev.Match != req.Match || (prev.Amount == nil) != (req.Amount == nil) || (req.Amount != nil && *prev.Amount != *req.Amount) {
			return operatorReply{}, fmt.Errorf("operator request ID reused with different details")
		}
	}
	if now.Before(rec.reply.ReadyAt) {
		return operatorReply{"pending", rec.reply.ReadyAt}, nil
	}
	rec.delivered = true
	return rec.reply, nil
}

func (o *scenarioOperator) summary() *operatorSummary {
	o.mu.Lock()
	defer o.mu.Unlock()
	r := &operatorSummary{}
	for _, rec := range o.records {
		if !rec.delivered {
			r.Pending++
		} else if rec.reply.Action == "approve" {
			r.Approved++
		} else {
			r.Denied++
		}
	}
	return r
}

func (o *scenarioOperator) serve() (string, func()) {
	path := "/" + rand.Text()
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		var req operatorRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF || strings.TrimSpace(req.ID) == "" || strings.TrimSpace(req.Match) == "" || (req.Amount != nil && *req.Amount < 0) {
			http.Error(w, "invalid operator request", 400)
			return
		}
		reply, err := o.decide(req, time.Now())
		if err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reply)
	}))
	return host.URL + path, host.Close
}
