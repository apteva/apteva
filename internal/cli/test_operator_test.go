package cli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestOperatorCalendar(t *testing.T) {
	var s Scenario
	err := yaml.Unmarshal([]byte(`
setup:
  driver: [test-client]
simulation: {mode: accelerated, speed: 60}
operator:
  start: 2026-03-27T16:30:00Z
  availability:
    timezone: Europe/Madrid
    hours: "09:00-18:00"
    weekdays: [mon,tue,wed,thu,fri]
  response_delay: 2h
  decisions:
    - {match: advertising, maximum_amount: 500}
    - {match: acquisition, action: deny}
`), &s)
	if err != nil {
		t.Fatal(err)
	}
	p, err := prepareSimulation(&s, testOpts{})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	o := &scenarioOperator{policy: p.operator, start: start, speed: p.speed, records: map[string]*operatorRecord{}}
	amount := 500.
	request := operatorRequest{"1", "advertising", &amount}
	pending, err := o.decide(request, start)
	// Friday 17:30 CET plus two hours lands after close. The next opening
	// is Monday 09:00 CEST, 62.5 hours later across the DST transition.
	if err != nil || pending.Action != "pending" || pending.ReadyAt.Sub(start) != 62*time.Minute+30*time.Second {
		t.Fatalf("pending %+v %v", pending, err)
	}
	if r, _ := o.decide(request, start.Add(time.Minute)); r != pending {
		t.Fatal("poll reset response timer")
	}
	if r, _ := o.decide(request, pending.ReadyAt); r.Action != "approve" {
		t.Fatal("approval missing")
	}
	if _, err := o.decide(operatorRequest{"1", "acquisition", nil}, start); err == nil {
		t.Fatal("allowed changed request")
	}
	high := 501.
	for _, r := range []operatorRequest{{"2", "advertising", &high}, {"3", "advertising", nil}, {"4", "acquisition", nil}, {"5", "other", nil}} {
		a, err := o.decide(r, start)
		if err != nil {
			t.Fatal(err)
		}
		if result, _ := o.decide(r, a.ReadyAt); result.Action != "deny" {
			t.Errorf("approved %+v", r)
		}
	}
	if *o.summary() != (operatorSummary{Approved: 1, Denied: 4}) {
		t.Fatal("incorrect decision totals")
	}
}

func TestOperatorEndpoint(t *testing.T) {
	policy, err := parseOperator(OperatorSpec{Decisions: []operatorRule{{Match: "review", Action: "approve"}}})
	if err != nil {
		t.Fatal(err)
	}
	o := &scenarioOperator{policy: policy, records: map[string]*operatorRecord{}, start: time.Now(), speed: 1}
	url, closeServer := o.serve()
	defer closeServer()
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"id":"one","match":"review","amount":-1}`, 400},
		{`{"id":"one","match":"review"}`, 200},
		{`{"id":"one","match":"review"}`, 200},
		{`{"id":"one","match":"other"}`, 409},
	} {
		r, err := http.Post(url, "application/json", strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		if r.StatusCode != tc.status {
			t.Errorf("status %d for %s", r.StatusCode, tc.body)
		}
		if r.StatusCode == 200 {
			var reply operatorReply
			if err := json.NewDecoder(r.Body).Decode(&reply); err != nil || reply.Action != "approve" {
				t.Fatal("wrong reply")
			}
		}
		r.Body.Close()
	}
	if o.summary().Approved != 1 {
		t.Fatal("duplicate decisions")
	}
}

func TestOperatorValidation(t *testing.T) {
	for _, body := range []string{"response_delay: -1s", "start: yesterday", "availability: {hours: '22:00-10:00'}", "availability: {weekdays: [mo]}", "decisions: [{match: a, action: maybe}]", "decisions: [{match: a, maximum_amount: -1}]"} {
		var spec OperatorSpec
		if err := yaml.Unmarshal([]byte(body), &spec); err != nil {
			t.Fatal(err)
		}
		if _, err := parseOperator(spec); err == nil {
			t.Errorf("invalid policy accepted: %s", body)
		}
	}
}
