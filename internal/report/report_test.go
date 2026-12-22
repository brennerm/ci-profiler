package report

import (
	"strings"
	"testing"

	"github.com/brennerm/ci-profiler/internal/model"
)

func TestLabel(t *testing.T) {
	for _, c := range []struct {
		s    model.Slice
		want Time
	}{
		{model.Slice{400000, 100000, 0, 9e6}, Time{CPU: 100}},
		{model.Slice{200000, 300000, 0, 0}, Time{CPUWait: 100}},
		{model.Slice{10000, 0, 90000, 1e6}, Time{Disk: 100}},
		{model.Slice{10000, 0, 0, 1e6}, Time{Net: 100}},
		{model.Slice{10000, 0, 0, 100}, Time{Idle: 100}},
	} {
		var got Time
		if got.label(c.s, 100); got != c.want {
			t.Errorf("%v: got %+v", c.s, got)
		}
	}
}

func TestBuild(t *testing.T) {
	rec := &model.Recording{CPUs: 4, SliceMS: 100, Duration: 5000,
		Procs: []model.Proc{
			{Parent: -1, Tag: 1, Start: 0, End: 3000, Label: "bash (step script)", Exec: true},
			{Parent: 0, Tag: 1, Start: 0, End: 2900, Label: "sudo", Exec: true},
			{Parent: 1, Tag: 1, Start: 10, End: 2900, Label: "npm ci", Tool: true, Exec: true, Stat: model.Stat{CPU: 1e9, RX: 6e6}},
			{Parent: 2, Tag: 1, Start: 100, End: 2000, Label: "node install.js", Exec: true, Stat: model.Stat{CPU: 1e9, RX: 2e6}},
			{Parent: -1, Tag: 0, Start: 0, End: 5000, Label: "dockerd", Stat: model.Stat{CPU: 1e9}},
		},
		Tags:     []model.Tag{{ID: 1, Action: "__run", EnvOK: true, Root: 0, End: 3000, Stat: model.Stat{CPU: 2e9, RX: 8e6}, Slices: []model.Slice{{100000, 0, 0, 8e6}}}},
		Untagged: model.Stat{CPU: 1e9},
		Conns:    []model.Conn{{Proc: 2, Host: "registry.npmjs.org", RX: 6e6}, {Proc: 3, Host: "cdn.example.com", RX: 2e6}},
	}
	r := Build(rec, nil, "42", "")
	if len(r.Steps) != 1 || len(r.Steps[0].Commands) != 1 {
		t.Fatalf("steps: %+v", r.Steps)
	}
	if c := r.Steps[0].Commands[0]; c.Label != "npm ci" || c.Stat.RX != 8e6 {
		t.Errorf("parent total: %+v", c)
	}
	if d := r.Downloads[1]; d.Command != "npm ci" || d.Process != "node install.js" || d.Host != "cdn.example.com" {
		t.Errorf("download: %+v", d)
	}
	if r.Attributed < 0.66 || r.Attributed > 0.67 {
		t.Errorf("attributed: %v", r.Attributed)
	}
	md := r.Markdown()
	for _, want := range []string{"`npm ci`", "8.0 MB", "`dockerd`", "npm ci (2.9 s) :10, 2900"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}
}
