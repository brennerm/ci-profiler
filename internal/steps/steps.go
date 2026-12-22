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
	// "key" (no API data, so Name is the key).
	Match string `json:"match"`
	Tags  []int  `json:"tags"` // indexes into Recording.Tags
}

const (
	costSkip = 0.1 // passing over a step without any process
	costName = 0.5 // default step name says it is another action
)

// Match assigns every tag that belongs to a step. Tags without a GITHUB_ACTION
// are the runner's own helpers and are left out.
func Match(rec *model.Recording, job *Job) []Step {
	var tags []int
	for i, t := range rec.Tags {
		if t.Action != "" || !t.EnvOK {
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
	dist := func(i, j int) float64 {
		at := rec.Tags[tags[i]].Start / 1000
		return max(cands[j].start-at, at-cands[j].end, 0)
	}
	n, m := len(tags), len(cands)
	cost := make([][]float64, n)
	from := make([][]int, n)
	for i := range n {
		cost[i], from[i] = make([]float64, m), make([]int, m)
		key := rec.Tags[tags[i]].Action
		sameKey := i > 0 && key != "" && key == rec.Tags[tags[i-1]].Action
		best, bestK := math.Inf(1), -1 // cheapest previous step before j
		for j := range m {
			prev, k := best, bestK
			if i == 0 {
				prev, k = costSkip*float64(j), -1
			} else if sameKey && cost[i-1][j] <= prev {
				prev, k = cost[i-1][j], j
			}
			c := dist(i, j)
			if !nameFits(key, cands[j].name) {
				c += costName
			}
			cost[i][j], from[i][j] = prev+c, k
			best += costSkip
			if i > 0 && cost[i-1][j] < best {
				best, bestK = cost[i-1][j], j
			}
		}
	}
	end, low := -1, math.Inf(1)
	for j := range m {
		if c := cost[n-1][j] + costSkip*float64(m-1-j); c < low {
			low, end = c, j
		}
	}
	if end < 0 { // more process trees than steps: order can't be kept
		return byKey(rec, tags)
	}
	assigned := make([]int, n)
	for i, j := n-1, end; i >= 0; i-- {
		assigned[i] = j
		j = from[i][j]
	}

	var out []Step
	for i, ti := range tags {
		t := rec.Tags[ti]
		if i == 0 || assigned[i] != assigned[i-1] {
			out = append(out, Step{Name: cands[assigned[i]].name, Key: t.Action, Start: t.Start, Match: "exact"})
		}
		s := &out[len(out)-1]
		s.Tags, s.End = append(s.Tags, ti), max(s.End, t.End)
		if t.Action == "" || dist(i, assigned[i]) > 1 {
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
