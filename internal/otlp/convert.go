package otlp

import (
	"cmp"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/brennerm/ci-profiler/internal/model"
	"github.com/brennerm/ci-profiler/internal/report"
)

// Grafana's dashboards in viz/ rely on these names. Change them together.

const minSpan = 5 // ms: shorter processes are only counted, to keep traces readable

type attr struct {
	key   string
	value any // string, int, uint64, float64 or bool
}

type span struct {
	id, parent []byte
	name       string
	start, end uint64
	attrs      []attr
	failed     bool
}

// service has the spans of one step, because viewers colour spans by service.
type service struct {
	attrs []attr
	spans []span
}

type point struct {
	time  uint64
	value float64
	attrs []attr
}

type metric struct {
	name   string
	points []point
}

type converter struct {
	rep     *report.Report
	run     report.Run // empty for local tests
	jobID   string
	jobName string
	trace   [16]byte
	// Older reports and kernels lack these.
	hasMemory, hasDisk bool
	stepOf             map[int]int // tag ID → index of its step

	services []service
	byName   map[string]int
	metrics  []metric
}

func convert(rep *report.Report) *converter {
	rec := rep.Recording
	c := &converter{rep: rep, hasMemory: rec.Memory.Total > 0, hasDisk: len(rec.Disk.Samples) > 0, stepOf: map[int]int{}, byName: map[string]int{}}
	if rep.Run != nil {
		c.run = *rep.Run
	}
	c.run.Platform = cmp.Or(c.run.Platform, "github")
	c.jobID = cmp.Or(rep.JobID, "local-"+rec.StartedAt.Local().Format("20060102-150405"))
	c.jobName = cmp.Or(rep.JobName, c.jobID)
	// Always the same IDs, so that sending a report again is harmless.
	c.trace = md5.Sum([]byte("ci-profiler/" + c.jobID))
	for i, s := range rep.Steps {
		for _, t := range s.Tags {
			c.stepOf[rec.Tags[t].ID] = i
		}
	}
	c.traces()
	c.samples()
	if rep.Run != nil {
		c.totals()
	}
	for _, m := range c.metrics {
		slices.SortStableFunc(m.points, func(a, b point) int { return cmp.Compare(a.time, b.time) })
	}
	return c
}

// at turns milliseconds since the start into Unix nanoseconds.
func (c *converter) at(ms float64) uint64 {
	return uint64(c.rep.Recording.StartedAt.UnixMicro()*1000 + int64(ms*1e6))
}

func (c *converter) spanID(key string) []byte {
	h := md5.Sum([]byte(c.jobID + "/" + key))
	return h[:8]
}

// stepLabel is numbered, because names can repeat.
func (c *converter) stepLabel(i int) string { return fmt.Sprintf("%02d %s", i+1, c.rep.Steps[i].Name) }

func (c *converter) span(in, name, key, parent string, start, end float64, failed bool, attrs []attr) {
	i, ok := c.byName[in]
	if !ok {
		i = len(c.services)
		c.byName[in] = i
		// OpenTelemetry's names for these. On every span, so that any search can use them.
		a := []attr{{"service.name", in}, {"job.id", c.jobID}}
		if c.rep.Run != nil {
			a = append(a, attr{"vcs.repository.name", c.run.Repository}, attr{"vcs.ref.head.name", c.run.Branch}, attr{"vcs.ref.head.revision", c.run.Commit},
				attr{"cicd.pipeline.name", c.run.Workflow}, attr{"cicd.pipeline.run.id", c.run.ID}, attr{"cicd.pipeline.run.attempt", c.run.Attempt}, attr{"cicd.pipeline.run.url", c.run.URL})
		}
		c.services = append(c.services, service{attrs: a})
	}
	s := span{id: c.spanID(key), name: name, start: c.at(start), end: c.at(max(end, start+0.001)), attrs: attrs, failed: failed}
	if parent != "" {
		s.parent = c.spanID(parent)
	}
	c.services[i].spans = append(c.services[i].spans, s)
}

func (c *converter) usage(s model.Stat, mem uint64) []attr {
	a := []attr{{"cpu.seconds", float64(s.CPU) / 1e9}, {"cpu.wait_seconds", float64(s.RunQ) / 1e9}, {"disk.wait_seconds", float64(s.IO) / 1e9},
		{"network.received_bytes", s.RX}, {"network.sent_bytes", s.TX}}
	if c.hasDisk {
		a = append(a, attr{"disk.read_bytes", s.DiskRead}, attr{"disk.written_bytes", s.DiskWritten})
	}
	if c.hasMemory {
		a = append(a, attr{"memory.peak_bytes", mem})
	}
	return a
}

func activities(t report.Time) []attr {
	return []attr{{"cpu", t.CPU / 1000}, {"cpu_wait", t.CPUWait / 1000}, {"disk", t.Disk / 1000}, {"network", t.Net / 1000}, {"idle", t.Idle / 1000}}
}

func (c *converter) traces() {
	rec := c.rep.Recording
	c.span("job", c.jobName, "job", "", 0, rec.Duration, false,
		[]attr{{"job.id", c.jobID}, {"cpus", rec.CPUs}, {"kernel", rec.Kernel}, {"cpu.attributed_share", c.rep.Attributed}})
	for i, s := range c.rep.Steps {
		a := append([]attr{{"step.key", s.Key}, {"step.match", s.Match}, {"cpu.avg_cores", s.Cores}}, c.usage(s.Stat, s.Mem)...)
		for _, t := range activities(s.Time) {
			a = append(a, attr{"time." + t.key, t.value})
		}
		c.span(c.stepLabel(i), s.Name, fmt.Sprint("step", i), "job", s.Start, s.End, false, a)
	}

	shown := func(p model.Proc) bool { return p.Exec && p.End-p.Start >= minSpan }
	// up finds the closest process of the same step that has a span, from i upwards.
	up := func(i, tag int) int {
		for i >= 0 && !(shown(rec.Procs[i]) && rec.Procs[i].Tag == tag) {
			i = rec.Procs[i].Parent
		}
		return i
	}
	parent := func(i, step int) string {
		if i >= 0 {
			return fmt.Sprint("proc", i)
		}
		return fmt.Sprint("step", step)
	}
	hosts := map[int][]string{}
	for _, n := range rec.Conns {
		hosts[n.Proc] = append(hosts[n.Proc], n.Host)
	}
	hidden := map[int]int{}
	for _, p := range rec.Procs {
		if _, ok := c.stepOf[p.Tag]; ok && p.Exec && !shown(p) {
			hidden[up(p.Parent, p.Tag)]++
		}
	}
	for i, p := range rec.Procs {
		step, ok := c.stepOf[p.Tag]
		if !ok || !shown(p) {
			continue
		}
		a := append([]attr{{"process.pid", p.PID}, {"process.exit_code", p.Exit}}, c.usage(p.Stat, p.TreeMem)...)
		if p.OOM {
			a = append(a, attr{"oom_killed", true})
		}
		if n := hidden[i]; n > 0 {
			a = append(a, attr{"hidden_short_children", n})
		}
		if h := hosts[i]; len(h) > 0 {
			slices.Sort(h)
			a = append(a, attr{"network.hosts", strings.Join(slices.Compact(h), ", ")})
		}
		c.span(c.stepLabel(step), p.Label, fmt.Sprint("proc", i), parent(up(p.Parent, p.Tag), step), p.Start, p.End, p.Exit != 0, a)
	}

	for n, p := range rec.Pulls {
		step, ok := c.stepOf[p.Tag]
		if !ok {
			continue
		}
		key, in := fmt.Sprint("pull", n), c.stepLabel(step)
		c.span(in, "pull "+p.Image, key, parent(up(p.Proc, p.Tag), step), p.Start, p.End, p.Failed,
			[]attr{{"container.image.name", p.Image}, {"image.layers_downloaded", p.Layers}, {"image.layers_present", p.Cached}, {"image.layers_shared", p.Shared}, {"image.layer_bytes", p.Size}})
		if p.Found > 0 {
			got := max(p.Found, p.Downloaded)
			c.span(in, "find layers", key+"/find layers", key, p.Start, p.Found, false, nil)
			c.span(in, "download", key+"/download", key, p.Found, got, false, nil)
			c.span(in, "unpack the rest", key+"/unpack the rest", key, got, p.End, false, nil)
		}
	}
}

func (c *converter) metric(name string, points []point) {
	if len(points) > 0 {
		c.metrics = append(c.metrics, metric{name, points})
	}
}

// runLabels are only on series that exist once per job. The samples just have the job ID.
func (c *converter) runLabels() []attr {
	rec := c.rep.Recording
	start := float64(rec.StartedAt.UnixMicro()) / 1000
	return []attr{{"platform", c.run.Platform}, {"repository", c.run.Repository}, {"workflow", c.run.Workflow}, {"run_id", c.run.ID}, {"run_attempt", c.run.Attempt},
		{"branch", c.run.Branch}, {"run_url", c.run.URL}, {"job_id", c.jobID}, {"job_name", c.jobName},
		{"from_ms", strconv.FormatInt(int64(start)-1000, 10)}, {"to_ms", strconv.FormatInt(int64(start+rec.Duration)+1000, 10)}}
}

// samples are the graphs over the job's time.
func (c *converter) samples() {
	rec := c.rep.Recording
	// A constant series that links the job to its trace and time range.
	info := append(c.runLabels(), attr{"trace_id", hex.EncodeToString(c.trace[:])}, attr{"slice_ms", strconv.Itoa(int(rec.SliceMS))})
	var points []point
	for ms := 0; ms < int(rec.Duration); ms += 500 {
		points = append(points, point{c.at(float64(ms)), 1, info})
	}
	c.metric("ci_job_info", points)

	perSecond := func(v uint64) float64 { return float64(v) * 1000 / rec.SliceMS }
	var graphs [len(model.Slice{})][]point
	for i, s := range c.rep.Steps {
		sums := map[int]model.Slice{} // by interval, over the step's process trees
		for _, ti := range s.Tags {
			t := rec.Tags[ti]
			for n, sl := range t.Slices {
				at := int(t.Start/rec.SliceMS) + n
				sum := sums[at]
				for k, v := range sl {
					sum[k] += v
				}
				sums[at] = sum
			}
		}
		// Zeros on both sides, so that the graph starts and ends at the axis.
		for _, n := range slices.Collect(maps.Keys(sums)) {
			sums[n-1], sums[n+1] = sums[n-1], sums[n+1]
		}
		labels := []attr{{"job_id", c.jobID}, {"step", c.stepLabel(i)}}
		for n, sum := range sums {
			for k, v := range sum {
				value := float64(v)
				switch {
				case k < 3: // microseconds
					value /= rec.SliceMS * 1000
				case k != model.SliceMem:
					value = perSecond(v)
				}
				graphs[k] = append(graphs[k], point{c.at(float64(n+1) * rec.SliceMS), value, labels})
			}
		}
	}
	for k, name := range [len(graphs)]string{"ci_step_cpu_cores", "ci_step_cpu_waiting_threads", "ci_step_disk_waiting_threads", "ci_step_receive_bytes_per_second",
		"ci_step_memory_bytes", "ci_step_disk_read_bytes_per_second", "ci_step_disk_write_bytes_per_second"} {
		if k < model.SliceMem || k == model.SliceMem && c.hasMemory || k > model.SliceMem && c.hasDisk {
			c.metric(name, graphs[k])
		}
	}

	job := []attr{{"job_id", c.jobID}}
	var memory, read, written []point
	if c.hasMemory {
		for _, s := range rec.Memory.Samples {
			memory = append(memory, point{c.at(float64(s[0])), float64(s[1]), job})
		}
	}
	for _, s := range rec.Disk.Samples {
		read = append(read, point{c.at(float64(s[0])), perSecond(s[1]), job})
		written = append(written, point{c.at(float64(s[0])), perSecond(s[2]), job})
	}
	c.metric("ci_machine_memory_bytes", memory)
	c.metric("ci_machine_disk_read_bytes_per_second", read)
	c.metric("ci_machine_disk_write_bytes_per_second", written)
}

// totals are one sample each at the end of the job, to compare runs.
func (c *converter) totals() {
	rec := c.rep.Recording
	end := c.at(rec.Duration)
	run := attr{"run", c.run.ID + "/" + c.run.Attempt}
	// Without a job or run ID, so that the series stay few and go on from run to run.
	group := []attr{{"platform", c.run.Platform}, {"repository", c.run.Repository}, {"workflow", c.run.Workflow}, {"job_name", c.jobName}}
	with := func(a []attr, more ...attr) []attr { return append(slices.Clip(a), more...) }
	one := func(name string, v float64, a []attr) { c.metric(name, []point{{end, v, a}}) }

	one("ci_job_duration_seconds", rec.Duration/1000, group)
	if c.hasMemory {
		one("ci_job_peak_memory_bytes", float64(rec.Memory.Peak), group)
		one("ci_job_total_memory_bytes", float64(rec.Memory.Total), group)
	}
	var all model.Stat
	var duration, cpus, received, mem, read, written, activity, runDuration, runReceived []point
	seen := map[string]int{}
	for _, s := range c.rep.Steps {
		all.Add(s.Stat)
		name := s.Name
		if seen[s.Name]++; seen[s.Name] > 1 {
			name = fmt.Sprintf("%s (%d)", s.Name, seen[s.Name])
		}
		step := with(group, attr{"step", name})
		add := func(to *[]point, v float64, more ...attr) { *to = append(*to, point{end, v, with(step, more...)}) }
		add(&duration, (s.End-s.Start)/1000)
		add(&cpus, float64(s.Stat.CPU)/1e9)
		add(&received, float64(s.Stat.RX))
		add(&runDuration, (s.End-s.Start)/1000, run)
		add(&runReceived, float64(s.Stat.RX), run)
		if c.hasMemory {
			add(&mem, float64(s.Mem))
		}
		if c.hasDisk {
			add(&read, float64(s.Stat.DiskRead))
			add(&written, float64(s.Stat.DiskWritten))
		}
		for _, t := range activities(s.Time) {
			add(&activity, t.value.(float64), attr{"activity", t.key})
		}
	}
	c.metric("ci_step_duration_seconds", duration)
	c.metric("ci_step_cpu_seconds", cpus)
	c.metric("ci_step_received_bytes", received)
	c.metric("ci_step_peak_memory_bytes", mem)
	c.metric("ci_step_disk_read_bytes", read)
	c.metric("ci_step_disk_written_bytes", written)
	c.metric("ci_step_time_seconds", activity)

	// The same per job of a run, to list runs and compare the jobs in one.
	job := with(c.runLabels(), run)
	start := float64(rec.StartedAt.UnixMicro()) / 1e6
	one("ci_run_job_start_seconds", start, job)
	one("ci_run_job_end_seconds", start+rec.Duration/1000, job)
	one("ci_run_job_cpu_seconds", float64(all.CPU)/1e9, job)
	one("ci_run_job_received_bytes", float64(all.RX), job)
	if c.hasMemory {
		one("ci_run_job_peak_memory_bytes", float64(rec.Memory.Peak), job)
	}
	c.metric("ci_run_step_duration_seconds", runDuration)
	c.metric("ci_run_step_received_bytes", runReceived)
}
