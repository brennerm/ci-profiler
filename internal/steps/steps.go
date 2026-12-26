// Package steps matches recorded process trees to the steps of a job.
package steps

import (
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/brennerm/ci-profiler/internal/model"
)

// Job is the part we need of GitHub's "get a job" response.
type Job struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Steps []struct {
		Name        string     `json:"name"`
		Number      int        `json:"number"`
		Status      string     `json:"status"`
		Conclusion  string     `json:"conclusion"`
		StartedAt   *time.Time `json:"started_at"`
		CompletedAt *time.Time `json:"completed_at"`
	} `json:"steps"`
}

type Step struct {
	Name  string  `json:"name"`
	Key   string  `json:"key"` // GITHUB_ACTION
	Start float64 `json:"start_ms"`
	End   float64 `json:"end_ms"`
	// Match is "exact" (known key, times agree), "estimated" (by time only) or
	// "key" (no step found, so Name is the key).
	Match string `json:"match"`
	Tags  []int  `json:"tags"` // indexes into Recording.Tags
}

const (
	costSkip = 0.1 // passing over a step without any process
	costName = 0.5 // default step name says it is another action
	// Leaving a process tree without a step. It must cost less than shifting
	// the trees around it to the wrong steps.
	costUnmatched = 2
	// The API truncates start times to seconds, plus some time to start a process.
	startSlack = 1.3
)

// Match assigns every tag that belongs to a step. Tags without a GITHUB_ACTION
// are the runner's own helpers and are left out. self is the profiler's own
// GITHUB_ACTION: its post step is still running, so the API can't describe it.
func Match(rec *model.Recording, job *Job, self string) []Step {
	if rec.GitLab != nil {
		return gitlab(rec)
	}
	var tags []int
	for i, t := range rec.Tags {
		if (t.Action != "" || !t.EnvOK) && (self == "" || t.Action != self) {
			tags = append(tags, i)
		}
	}
	if len(tags) == 0 {
		return nil
	}
	type cand struct {
		name       string
		start, end float64 // seconds since the recording started
	}
	var cands []cand
	if job != nil {
		for _, s := range job.Steps {
			if s.StartedAt == nil || s.Conclusion == "skipped" || s.Status != "completed" {
				continue
			}
			c := cand{name: s.Name, start: s.StartedAt.Sub(rec.StartedAt).Seconds(), end: math.Inf(1)}
			if s.CompletedAt != nil {
				c.end = s.CompletedAt.Sub(rec.StartedAt).Seconds() + 1 // the API truncates to seconds
			}
			cands = append(cands, c)
		}
	}
	if len(cands) == 0 {
		return byKey(rec, tags)
	}

	// Both lists are in order, so find the cheapest order-preserving assignment.
	// State 0 means nothing is assigned yet, state j+1 that step j was the last.
	n, m := len(tags), len(cands)
	dist := func(i, j int, first bool) float64 {
		at, c := rec.Tags[tags[i]].Start/1000, cands[j]
		if first { // the runner starts a step's first process right away
			return max(c.start-at, at-c.start-startSlack, 0)
		}
		return max(c.start-at, at-c.end, 0)
	}
	type choice struct {
		from   int
		assign bool
	}
	cost := make([]float64, m+1)
	for j := range cost {
		cost[j] = math.Inf(1)
	}
	cost[0] = 0
	choices := make([][]choice, n)
	for i := range n {
		key := rec.Tags[tags[i]].Action
		sameKey := i > 0 && key != "" && key == rec.Tags[tags[i-1]].Action
		next := make([]float64, m+1)
		choices[i] = make([]choice, m+1)
		next[0] = cost[0] + costUnmatched
		best, from := cost[0], 0 // cheapest earlier state
		for j := range m {
			next[j+1], choices[i][j+1] = cost[j+1]+costUnmatched, choice{from: j + 1}
			name := 0.0
			if !nameFits(key, cands[j].name) {
				name = costName
			}
			if c := best + dist(i, j, true) + name; c < next[j+1] {
				next[j+1], choices[i][j+1] = c, choice{from, true}
			}
			if c := cost[j+1] + dist(i, j, false) + name; sameKey && c <= next[j+1] {
				next[j+1], choices[i][j+1] = c, choice{j + 1, true}
			}
			if from > 0 { // steps before the first process ran before the profiler
				best += costSkip
			}
			if cost[j+1] < best {
				best, from = cost[j+1], j+1
			}
		}
		cost = next
	}
	end := 0
	for j := range cost {
		if cost[j]+costSkip*float64(m-j) < cost[end]+costSkip*float64(m-end) {
			end = j
		}
	}
	assigned := make([]int, n) // index into cands, or -1
	for i, j := n-1, end; i >= 0; i-- {
		c := choices[i][j]
		assigned[i] = -1
		if c.assign {
			assigned[i] = j - 1
		}
		j = c.from
	}

	var out []Step
	for i, ti := range tags {
		j := assigned[i]
		if j < 0 {
			out = append(out, byKey(rec, tags[i:i+1])...)
			continue
		}
		t := rec.Tags[ti]
		first := i == 0 || j != assigned[i-1]
		if first {
			out = append(out, Step{Name: cands[j].name, Key: t.Action, Start: t.Start, Match: "exact"})
		}
		s := &out[len(out)-1]
		s.Tags, s.End = append(s.Tags, ti), max(s.End, t.End)
		if t.Action == "" || dist(i, j, first) > 0 {
			s.Match = "estimated"
		}
	}
	return out
}

func byKey(rec *model.Recording, tags []int) []Step {
	var out []Step
	for i, ti := range tags {
		t := rec.Tags[ti]
		if i == 0 || t.Action != out[len(out)-1].Key {
			name := t.Action
			if name == "" {
				name = "(unknown step)"
			}
			out = append(out, Step{Name: name, Key: t.Action, Start: t.Start, Match: "key"})
		}
		s := &out[len(out)-1]
		s.Tags, s.End = append(s.Tags, ti), max(s.End, t.End)
	}
	return out
}

var suffix = regexp.MustCompile(`_\d+$`)
var actionRef = regexp.MustCompile(`^(?:Post |Pre )?Run ([\w.-]+/[\w./-]+)@`)

// nameFits reports false only if a step has a default name for something else.
func nameFits(key, name string) bool {
	m := actionRef.FindStringSubmatch(name)
	if m == nil || !strings.HasPrefix(key, "__") {
		return true
	}
	return suffix.ReplaceAllString(key, "") == "__"+strings.ReplaceAll(m[1], "/", "_")
}
