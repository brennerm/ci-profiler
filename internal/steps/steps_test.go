package steps

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/brennerm/ci-profiler/internal/model"
)

var t0 = time.Date(2026, 12, 22, 10, 0, 0, 400e6, time.UTC)

// job builds steps from "name|start|end" in seconds, truncated like the API's.
func job(t *testing.T, list ...string) *Job {
	var s []string
	for i, l := range list {
		var a, b float64
		f := strings.Split(l, "|")
		fmt.Sscan(f[1], &a)
		fmt.Sscan(f[2], &b)
		at := func(x float64) string {
			return t0.Add(time.Duration(x * 1e9)).Truncate(time.Second).Format(time.RFC3339)
		}
		s = append(s, fmt.Sprintf(`{"name":%q,"number":%d,"status":"completed","conclusion":"success","started_at":%q,"completed_at":%q}`, f[0], i+1, at(a), at(b)))
	}
	var j Job
	if err := json.Unmarshal([]byte(`{"steps":[`+strings.Join(s, ",")+`]}`), &j); err != nil {
		t.Fatal(err)
	}
	return &j
}

func rec(tags ...string) *model.Recording {
	r := &model.Recording{StartedAt: t0}
	for i, l := range tags {
		var a, b float64
		f := strings.Split(l, "|")
		fmt.Sscan(f[1], &a)
		fmt.Sscan(f[2], &b)
		r.Tags = append(r.Tags, model.Tag{ID: i + 1, Action: f[0], EnvOK: f[0] != "?", Start: a * 1000, End: b * 1000})
		if f[0] == "?" {
			r.Tags[i].Action = ""
		}
	}
	return r
}

func names(s []Step) string {
	var n []string
	for _, x := range s {
		n = append(n, fmt.Sprintf("%s:%d:%s", x.Name, len(x.Tags), x.Match))
	}
	return strings.Join(n, ", ")
}

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		name string
		rec  *model.Recording
		job  *Job
		want string
	}{
		{"fast steps within one second",
			rec("__actions_checkout|0.1|0.3", "__run|0.31|0.35", "__run_2|0.4|0.45", "__actions_checkout|0.5|0.55"),
			job(t, "Set up job|-5|-1", "Run brennerm/ci-profiler@v1|-1|0", "Run actions/checkout@v5|0.05|0.3", "Run a|0.3|0.35", "Run b|0.38|0.45", "Post Run actions/checkout@v5|0.5|0.55"),
			"Run actions/checkout@v5:1:exact, Run a:1:exact, Run b:1:exact, Post Run actions/checkout@v5:1:exact"},
		{"composite action, then its neighbour",
			rec("__self_2|1|2", "__self_2|2|5", "__run|6|9"),
			job(t, "Run ./composite|1|5", "Test|6|9"),
			"Run ./composite:2:exact, Test:1:exact"},
		{"main and post of the last action share a key",
			rec("__a_b|1|4", "__a_b|8|9"),
			job(t, "Run a/b@v1|1|4", "Post Run a/b@v1|8|9"),
			"Run a/b@v1:1:exact, Post Run a/b@v1:1:exact"},
		{"unreadable environment", rec("__run|1|4", "?|5|6", "__run_3|7|9"),
			job(t, "A|1|4", "B|5|6", "C|7|9"),
			"A:1:exact, B:1:estimated, C:1:exact"},
		{"the profiler's own post step",
			rec("my-step|0.2|2.2", "__run|2.3|4.3", "__run_2|4.4|6.4", "__self|6.5|7"),
			job(t, "Run actions/download-artifact@v7|-2|-1", "Run ./|-1|0.1", "Named|0.2|2.2", "Run a|2.3|4.3", "Run b|4.4|6.4"),
			"Named:1:exact, Run a:1:exact, Run b:1:exact"},
		{"setup steps end in the same second",
			rec("my-step|0.06|2", "__run|2.1|4"),
			job(t, "Run actions/checkout@v7|-0.3|-0.2", "Run actions/download-artifact@v7|-0.2|-0.1", "Run ./|-0.1|0.05", "Named|0.06|2", "Run a|2.1|4"),
			"Named:1:exact, Run a:1:exact"},
		{"a step the API doesn't list yet",
			rec("my-step|0.2|2.2", "__run|2.3|4.3", "__run_2|4.4|6.4", "__a_b|6.5|7"),
			job(t, "Run actions/download-artifact@v7|-2|-1", "Run ./|-1|0.1", "Named|0.2|2.2", "Run a|2.3|4.3", "Run b|4.4|6.4"),
			"Named:1:exact, Run a:1:exact, Run b:1:exact, __a_b:1:key"},
		{"no API data", rec("__run|1|4", "|4|4.1", "named|5|6"), nil, "__run:1:key, named:1:key"},
	} {
		if got := names(Match(c.rec, c.job, "__self")); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}
