package report

import (
	"math"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/brennerm/ci-profiler/internal/detect"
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

func TestLabelScales(t *testing.T) {
	for _, ms := range []float64{10, 1000} {
		n := uint64(ms / 10)
		var got Time
		got.label(model.Slice{4000 * n}, ms)
		got.label(model.Slice{0, 0, 0, 4000 * n}, ms)
		got.label(model.Slice{0, 0, 0, 2000 * n}, ms)
		if want := (Time{CPU: ms, Net: ms, Idle: ms}); got != want {
			t.Errorf("%v ms: got %+v", ms, got)
		}
	}
}

func TestBuild(t *testing.T) {
	rec := &model.Recording{CPUs: 4, SliceMS: 100, Duration: 5000,
		Procs: []model.Proc{
			{Parent: -1, Tag: 1, Start: 0, End: 3000, Label: "bash (step script)", Exec: true},
			{Parent: 0, Tag: 1, Start: 0, End: 2900, Label: "sudo", Exec: true},
			{Parent: 1, Tag: 1, Start: 10, End: 2900, Label: "npm ci", Tool: true, Exec: true, TreeMem: 3e8, OOM: true, Stat: model.Stat{CPU: 1e9, RX: 6e6, DiskRead: 7e6, DiskWritten: 9e6}},
			{Parent: 2, Tag: 1, Start: 100, End: 2000, Label: "node install.js", Exec: true, Stat: model.Stat{CPU: 1e9, RX: 2e6, DiskWritten: 2e6}},
			{Parent: -1, Tag: 0, Start: 0, End: 5000, Label: "dockerd", Stat: model.Stat{CPU: 1e9}},
		},
		Tags:     []model.Tag{{ID: 1, Action: "__run", EnvOK: true, Root: 0, End: 3000, Stat: model.Stat{CPU: 2e9, RX: 8e6}, Slices: []model.Slice{{100000, 0, 0, 8e6, 4e8}}}},
		Memory:   model.Memory{Total: 16e9, Peak: 15e9},
		Disk:     model.Disk{Read: 5e6, Written: 3e6, Ops: 42, Busy: 2500, Samples: [][4]uint64{{100, 5e6, 3e6, 42}}},
		OOMKills: []model.OOMKill{{Time: 2900, Label: "npm ci", Proc: 2}, {Label: "java", Proc: -1}},
		Lost:     model.Lost{Procs: 3},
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
	for _, want := range []string{"`npm ci`", "8.0 MB", "`dockerd`", "npm ci (2.9 s, ↓ 8.0 MB) :crit, 10, 2900",
		"400.0 MB |", "300.0 MB | downloaded 8.0 MB |", "up to 15.00 GB of its 16.00 GB", "[!WARNING]", "| 7.0 MB | 11.0 MB |", "read 5.0 MB and wrote 3.0 MB in 42 operations, and were busy 50%", "killed `npm ci` in", "killed `java` outside"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}
	top, _, _ := strings.Cut(md, "```mermaid")
	for _, want := range []string{"Memory was nearly full", "killed `npm ci` in", "killed `java` outside", "lost 0 events, 3 process"} {
		if !strings.Contains(top, want) {
			t.Errorf("missing %q above the timeline in:\n%s", want, md)
		}
	}
}

func TestSwapWarning(t *testing.T) {
	for _, c := range []struct {
		in, out       uint64
		line, warning bool
	}{{0, 0, false, false}, {0, 5e9, true, false}, {swapLimit - 1, 5e9, true, false}, {swapLimit, 5e9, true, true}} {
		md := Build(&model.Recording{Memory: model.Memory{Total: 16e9, Peak: 8e9, SwapIn: c.in, SwapOut: c.out}}, nil, "42", "").Markdown()
		if strings.Contains(md, "to swap and read") != c.line || strings.Contains(md, "back from swap, which slows") != c.warning {
			t.Errorf("%d read, %d written:\n%s", c.in, c.out, md)
		}
	}
}

func TestInstallsAreLabels(t *testing.T) {
	for l := range installs {
		args := strings.Fields(l)
		if got, ok := detect.Command("/usr/bin/"+args[0], args); got != l || !ok {
			t.Errorf("%q shows as %q", l, got)
		}
	}
}

func TestPackageCache(t *testing.T) {
	const limit = warmLimit
	for _, c := range []struct {
		name string
		runs []model.Proc
		want string
	}{
		{"below the limit", []model.Proc{{Label: "npm ci", Stat: model.Stat{RX: limit - 1}}}, "warm"},
		{"at the limit", []model.Proc{{Label: "npm ci", Stat: model.Stat{RX: limit}}}, "downloaded"},
		{"from a local mirror", []model.Proc{{Label: "go mod", Stat: model.Stat{RXLocal: limit}}}, "downloaded"},
		{"each run has its own limit", []model.Proc{{Label: "pip install", Stat: model.Stat{RX: limit - 1}}, {Label: "pip install", Stat: model.Stat{RX: limit - 1}}}, "warm"},
		{"one of two runs", []model.Proc{{Label: "pip install", Stat: model.Stat{RX: limit}}, {Label: "pip install"}}, "downloaded"},
		{"failed before it downloaded", []model.Proc{{Label: "npm ci", Exit: 1}}, ""},
		{"not an install", []model.Proc{{Label: "npm run"}}, ""},
	} {
		rec := &model.Recording{CPUs: 4, SliceMS: 100, Procs: []model.Proc{{Parent: -1, Tag: 1, End: 100, Label: "bash (step script)"}},
			Tags: []model.Tag{{ID: 1, Action: "__run", EnvOK: true, End: 100}}}
		for _, p := range c.runs {
			p.Tag = 1
			rec.Procs = append(rec.Procs, p)
		}
		if got := Build(rec, nil, "42", "").Steps[0].Commands[0].Cache; got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestTimeline(t *testing.T) {
	rec := &model.Recording{CPUs: 4, SliceMS: 100, Duration: 9000,
		Procs: []model.Proc{
			{Parent: -1, Tag: 1, End: 5000, Label: "bash (step script)", Exit: 1},
			{Parent: 0, Tag: 1, End: 2000, Label: "npm ci", Stat: model.Stat{RX: 2e6, TX: 9e5}},
			{Parent: 1, Tag: 1, End: 1000, Label: "node", Stat: model.Stat{RX: 3e6, TX: 6e5}},
			{Parent: 0, Tag: 1, Start: 2000, End: 5000, Label: "npm ci", Exit: 1, Stat: model.Stat{RX: 9e5, TX: 2e6}},
			{Parent: -1, Tag: 2, Start: 6000, End: 6500, Label: "true"},
		},
		Tags: []model.Tag{{ID: 1, Action: "build", EnvOK: true, Root: 0, End: 5000, Stat: model.Stat{RX: 59e5, TX: 35e5}},
			{ID: 2, Action: "short", EnvOK: true, Root: 4, Start: 6000, End: 6500}},
		Pulls: []model.Pull{
			{Tag: 1, Proc: -1, Image: "node:24", Start: 100, End: 1600, Size: 5e7, Layers: 2, Sized: 2},
			{Tag: 1, Proc: -1, Image: "redis", Start: 200, End: 1700, Size: 5e7, Layers: 2, Sized: 1},
			{Tag: 1, Proc: -1, Image: "node:24", Start: 210, End: 1610, Cached: 1, Shared: 2, UpToDate: true},
			{Tag: 1, Proc: -1, Image: "nats", Start: 220, End: 1720, Layers: 1},
			{Tag: 7, Proc: -1, Image: "gone", Start: 7000, End: 8500, Failed: true},
			{Tag: 1, Proc: -1, Image: "quick", Start: 300, End: 400},
		},
		OOMKills: []model.OOMKill{{Time: 4000, Label: "node", Proc: 2}, {Time: 8000, Label: "java", Proc: -1}},
	}
	md := Build(rec, nil, "42", "").Markdown()
	want := "```mermaid\n" + `%%{init: {"gantt": {"leftPadding": 127}}}%%
gantt
    dateFormat x
    axisFormat %M:%S
    section build
    Whole step (5.0 s, ↓ 5.9 MB, ↑ 3.5 MB) :done, crit, 0, 5000
    npm ci (2.0 s, ↓ 5.0 MB, ↑ 1.5 MB) :0, 2000
    Pull node 24 (1.5 s, ↓ 50.0 MB) :100, 1600
    Pull redis (1.5 s, ↓ ≥ 50.0 MB) :200, 1700
    Pull node 24 (1.4 s, shared download) :210, 1610
    Pull nats (1.5 s, ↓ size unknown) :220, 1720
    npm ci (3.0 s, ↑ 2.0 MB) :crit, 2000, 5000
    OOM killed node (after 4.0 s) :milestone, crit, 4000, 4000
    section short
    Whole step (500 ms) :done, 6000, 6500
    section Outside of steps
    Pull gone (1.5 s) :crit, 7000, 8500
    OOM killed java (after 8.0 s) :milestone, crit, 8000, 8000
` + "```"
	if !strings.Contains(md, want) {
		t.Errorf("missing:\n%s\nin:\n%s", want, md)
	}
	for _, want := range []string{"| 0, 1 already there, 2 downloaded by another pull | – | – | partial |", "| 1 | unknown | – | cold |", "| failed | – | – | – |", "| all already there | – | – | warm |"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}
	if shown := regexp.MustCompile(`(?s)<details>.*?</details>`).ReplaceAllString(md, ""); !strings.Contains(shown, want) || strings.Contains(shown, "|") {
		t.Errorf("only the timeline should be visible:\n%s", shown)
	}
	if out := os.Getenv("TIMELINE_OUT"); out != "" {
		os.WriteFile(out, []byte(md), 0o644)
	}
}

func TestSpeed(t *testing.T) {
	rx := model.Slice{0, 0, 0, 1e6}
	rec := &model.Recording{CPUs: 4, SliceMS: 100, Duration: 1000,
		Procs: []model.Proc{{Parent: -1, Tag: 1, End: 1000, Label: "curl"}, {Parent: -1, Tag: 1, End: 1000, Label: "wget"}},
		Tags:  []model.Tag{{ID: 1, Action: "a", EnvOK: true, End: 1000, Slices: []model.Slice{rx, rx, {}, {}, {}, rx, rx}}},
		Conns: []model.Conn{
			{Proc: 0, Host: "idle", RX: 30e6, First: 50, Last: 650}, // nothing came from 200 to 500
			{Proc: 0, Host: "parallel", RX: 10e6, First: 0, Last: 150},
			{Proc: 0, Host: "parallel", RX: 10e6, First: 100, Last: 200},
			{Proc: 1, Host: "late", RX: 5e6, First: 210, Last: 260}, // the sample missed it
			{Proc: 1, Host: "small", RX: 1e6, First: 0, Last: 100},
		},
		Pulls: []model.Pull{
			{Tag: 1, Proc: -1, Image: "all", End: 900, Found: 100, Downloaded: 600, Size: 5e7, Layers: 2, Sized: 2},
			{Tag: 1, Proc: -1, Image: "some", End: 900, Found: 100, Downloaded: 350, Size: 5e7, Layers: 2, Sized: 1},
			{Tag: 1, Proc: -1, Image: "shared", End: 900, Found: 100, Downloaded: 600, Size: 5e7, Layers: 1, Sized: 1, Shared: 1},
		},
	}
	md := Build(rec, nil, "42", "").Markdown()
	for _, want := range []string{"| 30.0 MB | 100.0 MB/s | idle |", "| 20.0 MB | 100.0 MB/s | parallel |", "| 5.0 MB | 100.0 MB/s | late |", "| 1.0 MB | – | small |",
		"| 2 | 50.0 MB | 100.0 MB/s | cold |", "| 2 | ≥ 50.0 MB | ≥ 200.0 MB/s | cold |", "| 1, 1 downloaded by another pull | 50.0 MB | – | cold |"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}
}

func TestTimelineLabels(t *testing.T) {
	rec := &model.Recording{CPUs: 4, SliceMS: 100, Duration: 7000,
		Pulls: []model.Pull{{Tag: 1, Proc: -1, Image: "registry.example.com/group/app:1.2", End: 1500}}}
	for i, name := range []string{"Run actions/upload-artifact@v7", "Check that all commits have a semantic message", "Run actions/upload-artifact@v7", "Check that all commits have a signature"} {
		start := float64(1500 * i)
		rec.Procs = append(rec.Procs, model.Proc{Parent: -1, Tag: i + 1, Start: start, End: start + 1500, Label: "bash (step script)"})
		rec.Tags = append(rec.Tags, model.Tag{ID: i + 1, Action: name, EnvOK: true, Root: i, Start: start, End: start + 1500})
	}
	md := Build(rec, nil, "42", "").Markdown()
	for _, want := range []string{"axisFormat %M:%S.%L\n", "    Pull app 1.2 (1.5 s) ", "section Run actions/upload-artifact@v7\n", "section Check that all commits have a…\n",
		"section Run actions/upload-artifact@v7 (2)\n", "section Check that all commits have a… (2)\n"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}
}

// A step that keeps one core busy uses one core, wherever it starts and ends between two samples.
func TestStepEdges(t *testing.T) {
	for _, c := range []struct {
		offset, start, end float64
		background         bool // that goes on after the step
	}{
		{0, 0, 1000, false}, {0, 37, 1037, false}, {0, 90, 1080, false}, {0, 10, 30, false}, {43, 20, 1250, false}, {43, 43, 1143, false},
		{0, 37, 1037, true}, {43, 90, 1120, true},
	} {
		tag := model.Tag{ID: 1, Action: "__run", EnvOK: true, Start: c.start, End: c.end}
		busyUntil := c.end
		if c.background {
			busyUntil += 500
		}
		for at, next := c.start, c.offset; at < busyUntil; next += 100 {
			if next <= at {
				continue
			}
			tag.Slices = append(tag.Slices, model.Slice{uint64(1000 * (min(next, busyUntil) - at))})
			at = next
		}
		rec := &model.Recording{CPUs: 4, SliceMS: 100, SliceOffset: c.offset, Duration: 5000, Tags: []model.Tag{tag},
			Procs: []model.Proc{{Parent: -1, Tag: 1, Start: c.start, End: c.end, Label: "bash (step script)", Exec: true}}}
		s := Build(rec, nil, "42", "").Steps[0]
		if math.Abs(s.Cores-1) > 1e-6 || math.Abs(s.Time.CPU-(c.end-c.start)) > 1e-6 {
			t.Errorf("%+v: got %.3f cores, %+v", c, s.Cores, s.Time)
		}
	}
}

func TestRunFromEnv(t *testing.T) {
	env := map[string]string{
		"GITHUB_SERVER_URL": "https://github.com", "GITHUB_REPOSITORY": "o/r", "GITHUB_WORKFLOW": "Test", "GITHUB_RUN_ID": "7",
		"GITHUB_RUN_ATTEMPT": "2", "GITHUB_REF_NAME": "12/merge", "GITHUB_HEAD_REF": "feature",
	}
	get := func(k string) string { return env[k] }
	if r := RunFromEnv(get); r.Branch != "feature" || r.URL != "https://github.com/o/r/actions/runs/7/attempts/2" {
		t.Errorf("pull request: %+v", r)
	}
	env["GITHUB_HEAD_REF"], env["GITHUB_REF_NAME"] = "", "main"
	if r := RunFromEnv(get); r.Branch != "main" {
		t.Errorf("push: %+v", r)
	}
	env["GITHUB_RUN_ID"] = ""
	if r := RunFromEnv(get); r != nil {
		t.Errorf("outside a workflow: %+v", r)
	}
}
