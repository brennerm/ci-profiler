// Package report turns a recording into the job summary and the JSON artifact.
package report

import (
	"cmp"
	"fmt"
	"math"
	"path"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/brennerm/ci-profiler/internal/model"
	"github.com/brennerm/ci-profiler/internal/steps"
)

// Time is how a step's wall time divides up, in milliseconds. The labels are
// heuristics: each sampling interval gets exactly one.
type Time struct {
	CPU     float64 `json:"cpu_ms"`
	CPUWait float64 `json:"cpu_wait_ms"`
	Disk    float64 `json:"disk_ms"`
	Net     float64 `json:"network_ms"`
	Idle    float64 `json:"idle_ms"`
}

type Step struct {
	steps.Step
	Stat      model.Stat `json:"stat"`
	Cores     float64    `json:"avg_cores"`
	Time      Time       `json:"time"`
	NetActive float64    `json:"network_active_ms"` // any interval with received data
	Mem       uint64     `json:"mem_peak"`
	Commands  []Command  `json:"commands"`
}

// Command is a program a step ran, with everything it started. Runs with the
// same label are added up.
type Command struct {
	Label string     `json:"label"`
	Count int        `json:"count"`
	Wall  float64    `json:"wall_ms"`
	Stat  model.Stat `json:"stat"`
	Mem   uint64     `json:"mem_peak"`        // of the run that needed most
	Cache string     `json:"cache,omitempty"` // of install commands: "warm", or "downloaded" if any run had to
	procs []int
}

// installs are the commands that get their packages from a cache if they can. Not gem install and
// helm dependency: these download an index of 0.7 and 7 MB each time.
var installs = map[string]bool{
	"npm ci": true, "npm clean-install": true, "npm install": true, "npm install-test": true, "npm i": true, "npm add": true,
	"pnpm ci": true, "pnpm install": true, "pnpm i": true, "pnpm add": true, "pnpm fetch": true,
	"yarn install": true, "yarn add": true, "bun install": true, "bun i": true, "bun add": true, "bun ci": true,
	"deno install": true, "deno ci": true, "playwright install": true,
	"pip install": true, "pip download": true, "pip wheel": true, "pipenv install": true, "pipenv sync": true,
	"poetry install": true, "poetry add": true, "poetry sync": true, "pre-commit install-hooks": true,
	"uv sync": true, "uv pip": true, "uv add": true, "uv tool": true,
	"go mod": true, "go get": true, "go install": true, "cargo fetch": true, "rustup toolchain": true, "rustup target": true, "rustup component": true,
	"bundle install": true, "composer install": true, "dotnet restore": true, "flutter pub": true, "terraform init": true,
	"mvn dependency:go-offline": true, "mvn dependency:resolve": true, "gradle dependencies": true,
	"apt-get install": true, "apt install": true, "apk add": true, "dnf install": true,
}

// shortcut: a cold install of less than this counts as warm, use file opens in the cache if that matters.
// It is this high because some ask the registry about each package even with a full cache: pip took
// 114 kB for 95 packages, uv pip 306 kB, and npm install without a lockfile 261 kB for 394.
const warmLimit = 500_000

type Download struct {
	Step    string  `json:"step"`
	Command string  `json:"command"`
	Process string  `json:"process"`
	Host    string  `json:"host"`
	RX      uint64  `json:"rx"`
	Active  float64 `json:"active_ms"` // for how long data came in
}

type Usage struct {
	Label string  `json:"label"`
	CPU   float64 `json:"cpu_ms"`
	RX    uint64  `json:"rx"`
}

// Run says which workflow run the job belongs to. All jobs of a run share it.
type Run struct {
	Platform   string `json:"platform"`
	Repository string `json:"repository"`
	Workflow   string `json:"workflow"`
	ID         string `json:"id"`
	Attempt    string `json:"attempt"`
	Event      string `json:"event"`
	Branch     string `json:"branch"`
	Commit     string `json:"commit"`
	URL        string `json:"url"`
}

// RunFromEnv reads the variables that GitHub sets for every step.
func RunFromEnv(env func(string) string) *Run {
	r := &Run{
		Platform: "github", Repository: env("GITHUB_REPOSITORY"), Workflow: env("GITHUB_WORKFLOW"), ID: env("GITHUB_RUN_ID"), Attempt: env("GITHUB_RUN_ATTEMPT"),
		Event: env("GITHUB_EVENT_NAME"), Branch: env("GITHUB_HEAD_REF"), Commit: env("GITHUB_SHA"),
	}
	if r.ID == "" {
		return nil // not in a workflow
	}
	if r.Branch == "" { // only pull requests have a head ref
		r.Branch = env("GITHUB_REF_NAME")
	}
	r.URL = fmt.Sprintf("%s/%s/actions/runs/%s/attempts/%s", env("GITHUB_SERVER_URL"), r.Repository, r.ID, r.Attempt)
	return r
}

// RunFromGitLab does the same with GitLab's variables.
func RunFromGitLab(env map[string]string) *Run {
	return &Run{
		Platform: "gitlab", Repository: env["CI_PROJECT_PATH"], Workflow: env["CI_CONFIG_PATH"], ID: env["CI_PIPELINE_ID"], Attempt: "1", // a retried job gets a new ID
		Event: env["CI_PIPELINE_SOURCE"], Branch: cmp.Or(env["CI_MERGE_REQUEST_SOURCE_BRANCH_NAME"], env["CI_COMMIT_REF_NAME"]), Commit: env["CI_COMMIT_SHA"],
		URL: env["CI_PIPELINE_URL"],
	}
}

type Report struct {
	Run        *Run             `json:"run,omitempty"`
	JobID      string           `json:"job_id"`
	JobName    string           `json:"job_name"`
	Attributed float64          `json:"attributed_cpu_share"`
	Steps      []Step           `json:"steps"`
	Downloads  []Download       `json:"downloads"`
	Untagged   []Usage          `json:"unattributed"`
	Recording  *model.Recording `json:"recording"`
}

// label classifies one interval.
func (t *Time) label(s model.Slice, ms float64) {
	limit := uint64(ms * 1000 * 0.3)
	cpu, runq, io, rx := s[0], s[1], s[2], s[3]
	switch {
	case runq >= limit && runq > cpu:
		t.CPUWait += ms
	case cpu >= limit:
		t.CPU += ms
	case io >= limit:
		t.Disk += ms
	case float64(rx) >= 32<<10*ms/100:
		t.Net += ms
	default:
		t.Idle += ms
	}
}

// firstInterval returns when the sampling interval ends in which a tag started.
func firstInterval(rec *model.Recording, start float64) float64 {
	n := math.Floor((start-rec.SliceOffset)/rec.SliceMS) + 1
	return rec.SliceOffset + n*rec.SliceMS
}

var wrappers = map[string]bool{"sudo": true, "env": true, "timeout": true, "nice": true, "time": true, "xvfb-run": true, "bash (step script)": true, "sh (step script)": true,
	"dumb-init": true, "entrypoint": true, "gitlab-runner-build": true} // the last three start GitLab's helper container

func Build(rec *model.Recording, job *steps.Job, jobID, self string) *Report {
	r := &Report{JobID: jobID, Recording: rec}
	if job != nil {
		r.JobName = job.Name
	}
	kids := make([][]int, len(rec.Procs))
	for i, p := range rec.Procs {
		if p.Parent >= 0 {
			kids[p.Parent] = append(kids[p.Parent], i)
		}
	}
	type owner struct{ step, cmd string }
	owners := map[int]owner{}

	for _, s := range steps.Match(rec, job, self) {
		st := Step{Step: s}
		var roots []int
		var cpuUS float64
		mem := map[int]uint64{} // by interval, over all of the step's process trees
		for _, ti := range s.Tags {
			t := rec.Tags[ti]
			st.Stat.Add(t.Stat)
			roots = append(roots, t.Root)
			st.Mem = max(st.Mem, rec.Procs[t.Root].TreeMem)
			for n, sl := range t.Slices {
				at := int(t.Start/rec.SliceMS) + n
				mem[at] += sl[model.SliceMem]
				st.Mem = max(st.Mem, mem[at])
			}
			at, next := t.Start, firstInterval(rec, t.Start)
			for n, sl := range t.Slices {
				if at >= t.End {
					break // only background processes from here on
				}
				ms := min(t.End, next) - at
				st.Time.label(sl, ms)
				cpu := float64(sl[0])
				if next > t.End && n < len(t.Slices)-1 {
					cpu *= ms / (next - at) // background processes did some of it after the end
				}
				cpuUS += cpu
				if sl[3] > 0 {
					st.NetActive += ms
				}
				at, next = next, next+rec.SliceMS
			}
			if at < t.End { // trailing samples without any activity are left out
				st.Time.Idle += t.End - at
			}
		}
		if w := st.End - st.Start; w > 0 {
			st.Cores = cpuUS / 1000 / w
		}
		st.Commands = commands(rec, kids, roots)
		for _, root := range roots {
			owners[root] = owner{s.Name, rec.Procs[root].Label}
			walk(kids, root, func(i int) { owners[i] = owner{s.Name, rec.Procs[root].Label} })
		}
		for _, c := range st.Commands {
			for _, i := range c.procs {
				owners[i] = owner{s.Name, c.Label}
			}
		}
		r.Steps = append(r.Steps, st)
	}

	tags := map[int]*model.Tag{}
	for i := range rec.Tags {
		tags[rec.Tags[i].ID] = &rec.Tags[i]
	}
	down := map[Download]uint64{}
	active := map[Download][][2]float64{}
	for _, c := range rec.Conns {
		if c.RX == 0 {
			continue
		}
		o, ok := owners[c.Proc]
		if !ok {
			o = owner{"(unattributed)", ""}
		}
		process := rec.Procs[c.Proc].Label
		if c.Via != "" {
			process = c.Via
		}
		d := Download{Step: o.step, Command: o.cmd, Process: process, Host: c.Host}
		down[d] += c.RX
		active[d] = append(active[d], receiving(rec, c, tags[rec.Procs[c.Proc].Tag])...)
	}
	for d, n := range down {
		d.RX, d.Active = n, covered(active[d])
		r.Downloads = append(r.Downloads, d)
	}
	sort.Slice(r.Downloads, func(i, j int) bool {
		a, b := r.Downloads[i], r.Downloads[j]
		if a.RX != b.RX {
			return a.RX > b.RX
		}
		return a.Step+a.Process+a.Host < b.Step+b.Process+b.Host
	})

	var tagged uint64
	for _, t := range rec.Tags {
		tagged += t.Stat.CPU
	}
	if all := tagged + rec.Untagged.CPU; all > 0 {
		r.Attributed = float64(tagged) / float64(all)
	}
	un := map[string]*Usage{}
	for _, p := range rec.Procs {
		if p.Tag != 0 {
			continue
		}
		u := un[p.Label]
		if u == nil {
			u = &Usage{Label: p.Label}
			un[p.Label] = u
		}
		u.CPU += float64(p.Stat.CPU) / 1e6
		u.RX += p.Stat.RX
	}
	for _, u := range un {
		if u.CPU >= 10 || u.RX >= 1<<20 {
			r.Untagged = append(r.Untagged, *u)
		}
	}
	sort.Slice(r.Untagged, func(i, j int) bool { return r.Untagged[i].CPU > r.Untagged[j].CPU })
	return r
}

func walk(kids [][]int, i int, f func(int)) {
	for _, k := range kids[i] {
		f(k)
		walk(kids, k, f)
	}
}

// commands looks through the step's shell and wrappers such as sudo to find
// what the step actually ran.
func commands(rec *model.Recording, kids [][]int, roots []int) []Command {
	byLabel := map[string]*Command{}
	var out []*Command
	var visit func(i int)
	visit = func(i int) {
		p := rec.Procs[i]
		if wrappers[p.Label] {
			for _, k := range kids[i] {
				visit(k)
			}
			return
		}
		c := byLabel[p.Label]
		if c == nil {
			c = &Command{Label: p.Label}
			byLabel[p.Label] = c
			out = append(out, c)
		}
		c.Count++
		c.Wall += p.End - p.Start
		c.Mem = max(c.Mem, p.TreeMem)
		var got uint64 // in this run, also from a mirror on this machine
		add := func(j int) {
			s := rec.Procs[j].Stat
			c.Stat.Add(s)
			got += s.RX + s.RXLocal
			c.procs = append(c.procs, j)
		}
		add(i)
		walk(kids, i, add)
		switch {
		case !installs[p.Label]:
		case got >= warmLimit:
			c.Cache = "downloaded"
		case c.Cache == "" && p.Exit == 0 && !p.Running: // a failed one may not have got to it
			c.Cache = "warm"
		}
	}
	for _, r := range roots {
		visit(r)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Wall > out[j].Wall })
	res := make([]Command, len(out))
	for i, c := range out {
		res[i] = *c
	}
	return res
}

// receiving returns when c received data: between its first and last use, without the
// intervals in which its tag got nothing, such as when a kept connection was idle.
func receiving(rec *model.Recording, c model.Conn, t *model.Tag) [][2]float64 {
	var res [][2]float64
	if t != nil {
		at, next := t.Start, firstInterval(rec, t.Start)
		for _, sl := range t.Slices {
			if at >= c.Last {
				break
			}
			if from, to := max(at, c.First), min(next, c.Last); sl[3] > 0 && from < to {
				res = append(res, [2]float64{from, to})
			}
			at, next = next, next+rec.SliceMS
		}
	}
	if res == nil { // no tag, or its sample was a little late
		return [][2]float64{{c.First, c.Last}}
	}
	return res
}

// covered adds up the times, but those that overlap only once.
func covered(l [][2]float64) float64 {
	sort.Slice(l, func(i, j int) bool { return l[i][0] < l[j][0] })
	sum, end := 0.0, 0.0
	for _, x := range l {
		sum += max(0, x[1]-max(x[0], end))
		end = max(end, x[1])
	}
	return sum
}

func (r *Report) Markdown() string {
	var b strings.Builder
	p := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	title := "CI profile"
	if r.JobName != "" {
		title += ": " + cell(r.JobName)
	}
	p("## %s", title)
	r.warnings(p)
	r.timeline(p)
	p("\n<details><summary>Details</summary>")
	r.details(p)
	p("\n</details>")
	return b.String()
}

// details are the tables and notes below the timeline.
func (r *Report) details(p func(string, ...any)) {
	rec := r.Recording
	p("\n### Steps\n")
	p("| Step | Time | Avg. cores (of %d) | Busy | Waiting for CPU | Waiting for disk | Network | Idle / other | Downloaded | Active rate | Disk read | Disk written | Peak memory |", rec.CPUs)
	p("|---|--:|--:|--:|--:|--:|--:|--:|--:|--:|--:|--:|--:|")
	for _, s := range r.Steps {
		w := s.End - s.Start
		pct := func(x float64) string {
			if w <= 0 || x/w < 0.005 {
				return "–"
			}
			return fmt.Sprintf("%.0f%%", 100*x/w)
		}
		name := cell(s.Name)
		if s.Match == "estimated" {
			name += " *(estimated)*"
		}
		p("| %s | %s | %.1f | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s |", name, dur(w), s.Cores,
			pct(s.Time.CPU), pct(s.Time.CPUWait), pct(s.Time.Disk), pct(s.Time.Net), pct(s.Time.Idle), size(float64(s.Stat.RX)), speed(s.Stat.RX, s.NetActive),
			size(float64(s.Stat.DiskRead)), size(float64(s.Stat.DiskWritten)), memSize(s.Mem))
	}
	r.memory(p)

	type row struct {
		step string
		c    Command
	}
	var rows []row
	for _, s := range r.Steps {
		for _, c := range s.Commands {
			if c.Wall >= 500 || c.Stat.RX >= 1<<20 || c.Stat.DiskRead+c.Stat.DiskWritten >= 10<<20 || c.Cache != "" {
				rows = append(rows, row{s.Name, c})
			}
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].c.Wall > rows[j].c.Wall })
	if len(rows) > 0 {
		p("\n### Longest commands\n\nEach includes everything it started.\n")
		p("| Command | Step | Runs | Time | CPU time | Disk wait | Disk read | Disk written | Downloaded | Peak memory | Package cache |\n|---|---|--:|--:|--:|--:|--:|--:|--:|--:|---|")
		for _, x := range rows[:min(15, len(rows))] {
			cache := cmp.Or(x.c.Cache, "–")
			if cache == "downloaded" {
				cache += " " + size(float64(x.c.Stat.RX+x.c.Stat.RXLocal))
			}
			p("| `%s` | %s | %d | %s | %s | %s | %s | %s | %s | %s | %s |", x.c.Label, cell(x.step), x.c.Count, dur(x.c.Wall),
				dur(float64(x.c.Stat.CPU)/1e6), dur(float64(x.c.Stat.IO)/1e6),
				size(float64(x.c.Stat.DiskRead)), size(float64(x.c.Stat.DiskWritten)), size(float64(x.c.Stat.RX)), memSize(x.c.Mem), cache)
		}
	}

	if len(r.Downloads) > 0 {
		p("\n### Downloads\n")
		p("| Size | Speed | From | Process | Command | Step |\n|--:|--:|---|---|---|---|")
		for _, d := range r.Downloads[:min(15, len(r.Downloads))] {
			cmd := "–"
			if d.Command != "" {
				cmd = "`" + d.Command + "`"
			}
			p("| %s | %s | %s | `%s` | %s | %s |", size(float64(d.RX)), speed(d.RX, d.Active), cell(d.Host), d.Process, cmd, cell(d.Step))
		}
	}
	r.pulls(p)

	p("\n### Data quality\n")
	if rec.Daemon {
		p("- Meanwhile, everything else on the machine used %s of CPU. That includes Docker's services and the runner itself.", dur(float64(rec.Untagged.CPU)/1e6))
	} else {
		p("- %.1f%% of the job's CPU time was matched to a step's processes.", 100*r.Attributed)
	}
	if len(r.Untagged) > 0 {
		var l []string
		for _, u := range r.Untagged[:min(6, len(r.Untagged))] {
			l = append(l, fmt.Sprintf("`%s` %s", u.Label, dur(u.CPU)))
		}
		p("- Not matched, CPU time: %s. The CPU time for pulling and unpacking images is here, because Docker's own services do that.", strings.Join(l, ", "))
	}
	p("- The profiler used %s of CPU over %s.", dur(float64(rec.AgentCPU)/1e6), dur(rec.Duration))
	if rec.SharedBuilds > 0 {
		p("- **Not matched:** %d commands of image builds, because several steps or jobs were building at the same time.", rec.SharedBuilds)
	}
	if rec.SharedBytes > 0 {
		p("- **Not matched:** %s that Docker downloaded or uploaded, because it was working for several steps or jobs at the same time.", size(float64(rec.SharedBytes)))
	}
	for _, l := range r.excess() {
		p("- **Uncertain:** %s", l)
	}
	p("- Each %.0f ms of a step gets one label for what mostly happened in it, so the percentages are estimates.", rec.SliceMS)
	p("- Downloads and uploads count TCP data including TLS and HTTP overhead, without local connections and HTTP/3.")
	p("- Disk reads don't include what was already in memory. Writes count when a program makes them, and reach the disk later or, for deleted files, never.")
	p("- Memory of steps and commands is what processes hold themselves, in memory or in swap, without files. Pages that forked processes share count for each of them.")
}

// memory says how full the machine was, and how busy its disks.
func (r *Report) memory(p func(string, ...any)) {
	rec := r.Recording
	m := rec.Memory
	if m.Total == 0 {
		return // recorded before the profiler could do this
	}
	p("\nThe whole machine used up to %s of its %s memory, including containers.", size(float64(m.Peak)), size(float64(m.Total)))
	if m.SwapIn+m.SwapOut > 0 {
		p("It moved %s of memory to swap and read %s back.", size(float64(m.SwapOut)), size(float64(m.SwapIn)))
	}
	if d := rec.Disk; len(d.Samples) > 0 && rec.Duration > 0 {
		p("Its disks read %s and wrote %s in %d operations, and were busy %.0f%% of the time.", size(float64(d.Read)), size(float64(d.Written)), d.Ops, min(100, 100*d.Busy/rec.Duration))
	}
}

// swapLimit is from how many bytes read back from swap there is a warning. A
// little is normal, such as when an idle service wakes up.
const swapLimit = 100e6

// warnings are always visible, unlike the details.
func (r *Report) warnings(p func(string, ...any)) {
	rec := r.Recording
	if l := rec.Lost; l != (model.Lost{}) {
		p("\n> [!WARNING]\n> This profile is incomplete: it lost %d events, %d process, %d connection and %d step records.", l.Events, l.Procs, l.Conns, l.Tags)
	}
	if m := rec.Memory; float64(m.Peak) > 0.9*float64(m.Total) {
		p("\n> [!WARNING]\n> Memory was nearly full, which can slow down a job or get processes killed.")
	}
	// Not what was moved there: that can be memory nobody needs again.
	if in := rec.Memory.SwapIn; in >= swapLimit {
		p("\n> [!WARNING]\n> The machine read %s of memory back from swap, which slows down a job. More memory or fewer things at once can avoid that.", size(float64(in)))
	}
	for _, k := range rec.OOMKills {
		where := "outside the job's steps"
		if k.Proc >= 0 {
			for _, s := range r.Steps {
				for _, t := range s.Tags {
					if rec.Tags[t].ID == rec.Procs[k.Proc].Tag {
						where = "in " + cell(s.Name)
					}
				}
			}
		}
		p("\n> [!CAUTION]\n> The kernel killed `%s` %s after %s, because memory ran out.", k.Label, where, dur(k.Time))
	}
}

// pulls lists the images that steps waited for.
func (r *Report) pulls(p func(string, ...any)) {
	rec := r.Recording
	if len(rec.Pulls) == 0 {
		return
	}
	step := map[int]string{}
	for _, s := range r.Steps {
		for _, t := range s.Tags {
			step[rec.Tags[t].ID] = s.Name
		}
	}
	l := append([]model.Pull(nil), rec.Pulls...)
	sort.SliceStable(l, func(i, j int) bool { return l[i].End-l[i].Start > l[j].End-l[j].Start })
	p("\n### Image pulls\n")
	p("| Image | Step | Waited | Finding layers | Downloading | Unpacking the rest | Layers | Size | Speed | Cache |\n|---|---|--:|--:|--:|--:|---|--:|--:|---|")
	for _, x := range l[:min(15, len(l))] {
		find, down, unpack, bytes, rate := dur(x.End-x.Start), "–", "–", "–", "–"
		if x.Found > 0 {
			got := x.Downloaded
			if got < x.Found {
				got = x.Found // everything arrived before Docker reported it
			}
			find, down, unpack = dur(x.Found-x.Start), dur(got-x.Found), dur(x.End-got)
			if x.Shared == 0 && !x.Partial { // else some of the time was for layers that aren't in the size
				rate = speed(x.Size, got-x.Found)
			}
		}
		if x.Size > 0 {
			bytes = size(float64(x.Size))
			if x.Sized < x.Layers {
				bytes = "≥ " + bytes
				if rate != "–" {
					rate = "≥ " + rate
				}
			}
		} else if x.Layers > 0 {
			bytes = "unknown"
		}
		layers := fmt.Sprintf("%d", x.Layers)
		if x.Cached > 0 {
			layers += fmt.Sprintf(", %d already there", x.Cached)
		}
		if x.Shared > 0 {
			layers += fmt.Sprintf(", %d downloaded by another pull", x.Shared)
		}
		cache := "–"
		switch {
		case x.Cached > 0:
			cache = "partial"
		case x.Layers+x.Shared > 0 && !x.Partial:
			cache = "cold"
		}
		switch {
		case x.Failed:
			layers, cache = "failed", "–"
		case x.Shared == 0 && (x.UpToDate || x.Layers == 0 && x.End > x.Start): // Docker also says so after another pull got it
			layers, cache = "all already there", "warm"
		case x.Partial:
			layers = "at least " + layers
		}
		p("| %s | %s | %s | %s | %s | %s | %s | %s | %s | %s |", cell(x.Image), cell(step[x.Tag]), dur(x.End-x.Start), find, down, unpack, layers, bytes, rate, cache)
	}
}

// excess compares what Docker received for a command with the sizes of the
// layers it reported. Much more means that somebody else's request, which
// can't be seen, was counted too.
func (r *Report) excess() (res []string) {
	rec := r.Recording
	sizes, skip := map[int]uint64{}, map[int]bool{}
	for _, x := range rec.Pulls {
		sizes[x.Proc] += x.Size
		if x.Sized < x.Layers || x.Shared > 0 || x.Failed || x.Partial || x.Proc < 0 || strings.Contains(rec.Procs[x.Proc].Label, "compose") { // Compose also builds
			skip[x.Proc] = true
		}
	}
	got := map[int]uint64{}
	for _, c := range rec.Conns {
		if c.Via == "dockerd" {
			got[c.Proc] += c.RX
		}
	}
	for i, n := range sizes {
		if !skip[i] && float64(got[i]) > 1.1*float64(n)+2e6 {
			res = append(res, fmt.Sprintf("Docker downloaded %s during `%s`, but its layers have only %s.", size(float64(got[i])), rec.Procs[i].Label, size(float64(n))))
		}
	}
	sort.Strings(res)
	return res
}

// bar is one line of the timeline.
type bar struct {
	step       int // len(Steps): outside of them
	kind       int
	failed     bool // or killed
	name       string
	start, end float64
	rx, tx     uint64
	atLeast    bool // Docker gave no size for some layers
	note       string
}

const (
	command = iota // or an image pull
	wholeStep
	oomKill // a moment
)

// detail says how long it took and what it transferred.
func (x bar) detail() string {
	res := dur(x.end - x.start)
	if x.kind == oomKill {
		res = "after " + dur(x.start)
	}
	if x.rx >= 1e6 {
		res += ", ↓ "
		if x.atLeast {
			res += "≥ "
		}
		res += size(float64(x.rx))
	}
	if x.tx >= 1e6 {
		res += ", ↑ " + size(float64(x.tx))
	}
	return res + x.note
}

// bars returns each step with its longest commands and image pulls, in the order of the timeline.
func (r *Report) bars() []bar {
	rec := r.Recording
	rx := make([]uint64, len(rec.Procs)) // with everything the process started
	tx := make([]uint64, len(rec.Procs))
	for i := len(rec.Procs) - 1; i >= 0; i-- { // parents come before their children
		rx[i] += rec.Procs[i].Stat.RX
		tx[i] += rec.Procs[i].Stat.TX
		if up := rec.Procs[i].Parent; up >= 0 {
			rx[up] += rx[i]
			tx[up] += tx[i]
		}
	}
	var all, bars []bar
	stepOf := map[int]int{} // by tag
	for si, s := range r.Steps {
		failed := false
		for _, t := range s.Tags {
			stepOf[rec.Tags[t].ID] = si
			failed = failed || rec.Procs[rec.Tags[t].Root].Exit != 0
		}
		all = append(all, bar{si, wholeStep, failed, "Whole step", s.Start, s.End, s.Stat.RX, s.Stat.TX, false, ""})
		for _, c := range s.Commands {
			// Only the command itself, not its descendants.
			for _, i := range c.procs {
				if q := rec.Procs[i]; q.Label == c.Label && q.End-q.Start >= 1000 && (q.Parent < 0 || rec.Procs[q.Parent].Label != c.Label) {
					bars = append(bars, bar{si, command, q.Exit != 0 || q.OOM, c.Label, q.Start, q.End, rx[i], tx[i], false, ""})
				}
			}
		}
	}
	step := func(tag int) int {
		if si, ok := stepOf[tag]; ok {
			return si
		}
		return len(r.Steps) // outside of them, drawn last
	}
	for _, x := range rec.Pulls {
		if x.End-x.Start >= 1000 { // without the registry, because long labels run over the step names
			note := ""
			switch {
			case x.Failed || x.Size >= 1e6:
			case x.Sized < x.Layers:
				note = ", ↓ size unknown"
			case x.Layers == 0 && x.Shared > 0:
				note = ", shared download"
			}
			bars = append(bars, bar{step(x.Tag), command, x.Failed, "Pull " + path.Base(x.Image), x.Start, x.End, x.Size, 0, x.Sized < x.Layers, note})
		}
	}
	sort.SliceStable(bars, func(i, j int) bool { return bars[i].end-bars[i].start > bars[j].end-bars[j].start })
	all = append(all, bars[:min(25, len(bars))]...)
	for _, k := range rec.OOMKills {
		tag := 0
		if k.Proc >= 0 {
			tag = rec.Procs[k.Proc].Tag
		}
		all = append(all, bar{step(tag), oomKill, true, "OOM killed " + k.Label, k.Time, k.Time, 0, 0, false, ""})
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].step != all[j].step {
			return all[i].step < all[j].step
		}
		return all[i].start < all[j].start
	})
	return all
}

func (r *Report) stepName(i int) string {
	if i < len(r.Steps) {
		return r.Steps[i].Name
	}
	return "Outside of steps"
}

// timeline draws the bars with Mermaid. The tags only pick styles, whose colors
// depend on its version. Not "active": in the dark theme, its labels are
// unreadable next to a bar.
func (r *Report) timeline(p func(string, ...any)) {
	all := r.bars()
	if len(all) == 0 {
		return
	}
	clean := strings.NewReplacer(":", " ", ";", " ", "#", " ", ",", " ", "`", "", "\n", " ").Replace
	pad := 75 // Mermaid's default, in pixels. Longer names would run into the bars.
	end := 0.0
	section, count := map[int]string{}, map[string]int{}
	for _, x := range all {
		end = max(end, x.end)
		if section[x.step] != "" {
			continue
		}
		name := clean(r.stepName(x.step))
		if c := []rune(name); len(c) > 30 {
			name = string(c[:29]) + "…"
		}
		count[name]++
		if n := count[name]; n > 1 { // Mermaid mixes up the bars of sections with the same name
			name += fmt.Sprintf(" (%d)", n)
		}
		section[x.step] = name
		pad = max(pad, 15+7*utf8.RuneCountInString(name))
	}
	axis := "%M:%S"
	if end-all[0].start < 7500 { // Mermaid then draws several lines per second
		axis += ".%L"
	}
	p("\n```mermaid\n%%%%{init: {\"gantt\": {\"leftPadding\": %d}}}%%%%\ngantt\n    dateFormat x\n    axisFormat %s", pad, axis)
	last := -1
	for _, x := range all {
		if x.step != last {
			p("    section %s", section[x.step])
			last = x.step
		}
		tags := [...]string{command: "", wholeStep: "done, ", oomKill: "milestone, "}[x.kind]
		if x.failed {
			tags += "crit, "
		}
		p("    %s (%s) :%s%.0f, %.0f", clean(x.name), x.detail(), tags, x.start, x.end)
	}
	p("```\n\n<p align=\"right\"><sub>Red, or a red border, means that it failed or was killed. ↓ is what it downloaded, ↑ what it uploaded.</sub></p>")
}

func cell(s string) string {
	return strings.NewReplacer("|", "\\|", "\n", " ", "<", "&lt;", "`", "'").Replace(s)
}

func dur(ms float64) string {
	switch {
	case ms < 1000:
		return fmt.Sprintf("%.0f ms", ms)
	case ms < 60000:
		return fmt.Sprintf("%.1f s", ms/1000)
	}
	return fmt.Sprintf("%dm %02ds", int(ms/60000), int(ms/1000)%60)
}

// memSize hides small amounts, because the kernel's counters aren't that exact.
func memSize(b uint64) string {
	if b == 0 {
		return "–"
	}
	if b < 1e6 {
		return "< 1 MB"
	}
	return size(float64(b))
}

// speed leaves out small amounts, which mostly measure the wait for the server.
func speed(bytes uint64, ms float64) string {
	if ms <= 0 || bytes < 1<<20 {
		return "–"
	}
	return size(float64(bytes)/(ms/1000)) + "/s"
}

func size(b float64) string {
	switch {
	case b < 1000:
		return fmt.Sprintf("%.0f B", b)
	case b < 1e6:
		return fmt.Sprintf("%.0f kB", b/1e3)
	case b < 1e9:
		return fmt.Sprintf("%.1f MB", b/1e6)
	}
	return fmt.Sprintf("%.2f GB", b/1e9)
}
