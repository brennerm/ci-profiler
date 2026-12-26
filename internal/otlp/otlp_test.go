package otlp

import (
	"compress/gzip"
	"context"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/brennerm/ci-profiler/internal/model"
	"github.com/brennerm/ci-profiler/internal/report"
	"github.com/brennerm/ci-profiler/internal/steps"
)

func example() *report.Report {
	rec := &model.Recording{StartedAt: time.Unix(1700000000, 0), Duration: 1000, CPUs: 4, SliceMS: 100,
		Procs: []model.Proc{
			{PID: 10, Parent: -1, Tag: 7, End: 900, Label: "bash (step script)", Exec: true},
			{PID: 11, Parent: 0, Tag: 7, Start: 10, End: 13, Label: "true", Exec: true},
			{PID: 12, Parent: 1, Tag: 7, Start: 10, End: 800, Label: "npm ci", Exec: true, Exit: 1, OOM: true, Stat: model.Stat{CPU: 5e8}},
			{PID: 13, Parent: -1, Tag: 0, End: 900, Label: "dockerd", Exec: true},
		},
		Tags:   []model.Tag{{ID: 7, Start: 200, End: 900, Slices: []model.Slice{{50000, 0, 0, 1000, 5e6}}}},
		Conns:  []model.Conn{{Proc: 2, Host: "b"}, {Proc: 2, Host: "a"}, {Proc: 2, Host: "b"}},
		Memory: model.Memory{Total: 16e9, Peak: 1e9, Samples: [][2]uint64{{100, 1e9}}},
	}
	return &report.Report{JobID: "42", JobName: "build", Recording: rec,
		Run:   &report.Run{Platform: "github", Repository: "o/r", Workflow: "CI", ID: "7", Attempt: "2"},
		Steps: []report.Step{{Step: steps.Step{Name: "Install", End: 900, Tags: []int{0}}}, {Step: steps.Step{Name: "Install", Start: 900, End: 1000}}}}
}

func value(attrs []attr, key string) any {
	for _, a := range attrs {
		if a.key == key {
			return a.value
		}
	}
	return nil
}

func TestTrace(t *testing.T) {
	c := convert(example())
	if len(c.services) != 3 || value(c.services[1].attrs, "service.name") != "01 Install" || value(c.services[1].attrs, "cicd.pipeline.run.id") != "7" {
		t.Fatalf("services: %+v", c.services)
	}
	spans := c.services[1].spans
	if len(spans) != 3 { // the step, bash and npm, but not the short one or dockerd
		t.Fatalf("spans: %+v", spans)
	}
	step, bash, npm := spans[0], spans[1], spans[2]
	if string(step.parent) != string(c.services[0].spans[0].id) || string(bash.parent) != string(step.id) || string(npm.parent) != string(bash.id) {
		t.Error("wrong parents")
	}
	if value(bash.attrs, "hidden_short_children") != 1 || !npm.failed || value(npm.attrs, "oom_killed") != true || value(npm.attrs, "network.hosts") != "a, b" || value(npm.attrs, "cpu.seconds") != 0.5 {
		t.Errorf("bash %+v, npm %+v", bash, npm)
	}
	if npm.start != 1700000000010000000 || npm.end != 1700000000800000000 {
		t.Errorf("times: %d to %d", npm.start, npm.end)
	}
}

func TestMetrics(t *testing.T) {
	byName := map[string][]point{}
	for _, m := range convert(example()).metrics {
		byName[m.name] = m.points
	}
	cores := byName["ci_step_cpu_cores"]
	if len(cores) != 3 || cores[0].value != 0 || cores[1].value != 0.5 || cores[2].value != 0 || cores[1].time != 1700000000300000000 {
		t.Errorf("cores: %+v", cores)
	}
	if p := byName["ci_step_receive_bytes_per_second"]; p[1].value != 10000 {
		t.Errorf("received: %+v", p)
	}
	d := byName["ci_step_duration_seconds"]
	if len(d) != 2 || value(d[1].attrs, "step") != "Install (2)" || value(d[0].attrs, "run") != nil || value(byName["ci_run_step_duration_seconds"][0].attrs, "run") != "7/2" {
		t.Errorf("durations: %+v", d)
	}
	if len(byName["ci_job_info"]) != 2 || byName["ci_step_disk_read_bytes"] != nil || byName["ci_job_peak_memory_bytes"][0].value != 1e9 {
		t.Errorf("metrics: %+v", byName)
	}
	local := example()
	local.Run = nil
	for _, m := range convert(local).metrics {
		if m.name == "ci_job_duration_seconds" {
			t.Error("a local test counts as a workflow's run")
		}
	}
}

// get follows a path of field numbers to every match.
func get(m []byte, path ...int) (nums []uint64, bs [][]byte) {
	_ = fields(m, func(field int, v uint64, b []byte) {
		if field != path[0] {
			return
		}
		if len(path) == 1 {
			nums, bs = append(nums, v), append(bs, b)
			return
		}
		n, more := get(b, path[1:]...)
		nums, bs = append(nums, n...), append(bs, more...)
	})
	return
}

func TestEncoding(t *testing.T) {
	c := convert(example())
	tr, me := c.traceRequests(), c.metricRequests()
	if len(tr) != 1 || len(me) != 1 {
		t.Fatalf("%d and %d requests", len(tr), len(me))
	}
	if _, names := get(tr[0], 1, 2, 2, 5); len(names) != 5 || string(names[3]) != "npm ci" {
		t.Errorf("span names: %q", names)
	}
	if codes, _ := get(tr[0], 1, 2, 2, 15, 3); len(codes) != 1 || codes[0] != 2 {
		t.Errorf("status: %v", codes)
	}
	if v, _ := get(me[0], 1, 2, 2, 5, 1, 4); math.Float64frombits(v[0]) != 1 {
		t.Errorf("values: %v", v)
	}
	for _, bad := range [][]byte{{0x0a}, {0x0a, 5, 1}, {0x09, 1}, {0x0b}, {0x80}} {
		if fields(bad, func(int, uint64, []byte) {}) == nil {
			t.Errorf("%x was accepted", bad)
		}
	}
}

func TestBatches(t *testing.T) {
	sizes := []int{maxItems - 1, 0, 2*maxItems + 3, 1}
	got := make([]int, len(sizes))
	out := batches(len(sizes), func(i int) int { return sizes[i] }, func(m *message, i, from, to int) {
		if from != got[i] || to <= from {
			t.Errorf("group %d: %d to %d after %d", i, from, to, got[i])
		}
		got[i] = to
		m.uint(1, uint64(to-from))
	})
	for i := range sizes {
		if got[i] != sizes[i] {
			t.Errorf("group %d: %d of %d", i, got[i], sizes[i])
		}
	}
	for _, m := range out {
		sum := uint64(0)
		_ = fields(m, func(_ int, v uint64, _ []byte) { sum += v })
		if sum > maxItems {
			t.Errorf("%d in one request", sum)
		}
	}
	if len(out) != 4 {
		t.Errorf("%d requests", len(out))
	}
}

func TestFromEnv(t *testing.T) {
	const p = "OTEL_EXPORTER_OTLP_"
	from := func(kv ...string) (*Exporter, error) {
		env := map[string]string{}
		for i := 0; i < len(kv); i += 2 {
			env[p+kv[i]] = kv[i+1]
		}
		return FromEnv(func(k string) string { return env[k] })
	}
	if e, err := from("HEADERS", "a=b"); e != nil || err != nil {
		t.Errorf("no endpoint: %v, %v", e, err)
	}
	e, err := from("ENDPOINT", "https://x:4318/otlp/", "METRICS_ENDPOINT", "http://y/api/v1/write", "HEADERS", "Authorization=Basic%20YWI=, x-b=2", "METRICS_HEADERS", "c=d")
	if err != nil {
		t.Fatal(err)
	}
	if e.traces.url != "https://x:4318/otlp/v1/traces" || e.metrics.url != "http://y/api/v1/write" || e.String() != "x:4318 and y" {
		t.Errorf("%+v, %+v", e.traces, e.metrics)
	}
	if h := e.traces.headers; h.Get("Authorization") != "Basic YWI=" || h.Get("X-B") != "2" {
		t.Errorf("headers: %v", h)
	}
	if h := e.metrics.headers; len(h) != 1 || h.Get("C") != "d" {
		t.Errorf("metrics headers: %v", h)
	}
	if e, err := from("TRACES_ENDPOINT", "http://x/t"); err != nil || e.metrics != nil {
		t.Errorf("only traces: %+v, %v", e, err)
	}
	for _, bad := range [][]string{{"ENDPOINT", "secret:4317"}, {"ENDPOINT", "http://x", "PROTOCOL", "grpc"}, {"ENDPOINT", "http://x", "HEADERS", "secret"}, {"ENDPOINT", "http://x", "HEADERS", "a=secret%zz"}} {
		if _, err := from(bad...); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%v: %v", bad, err)
		}
	}
}

func TestExport(t *testing.T) {
	partial := message{}
	partial.sub(1, func(m *message) { m.uint(1, 3); m.bytes(2, []byte("too old")) })
	status := message{}
	status.bytes(2, []byte("bad token"))
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("followed a redirect") }))
	defer elsewhere.Close()
	for name, c := range map[string]struct {
		codes []int // of the traces' tries, the last one repeats
		body  []byte
		tries int
		err   string
	}{
		"accepted":   {[]int{200}, nil, 1, ""},
		"retried":    {[]int{503, 429, 200}, nil, 3, ""},
		"gives up":   {[]int{503}, nil, tries, "HTTP 503"},
		"refused":    {[]int{401}, status, 1, `HTTP 401: "bad token"`},
		"partial":    {[]int{200}, partial, 1, `3 were rejected: "too old"`},
		"redirected": {[]int{307}, nil, 1, "HTTP 307"},
	} {
		t.Run(name, func(t *testing.T) {
			var traces, metrics int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				z, err := gzip.NewReader(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				b, err := io.ReadAll(z)
				if _, names := get(b, 1, 2, 1, 1); err != nil || len(names) == 0 || string(names[0]) != "ci-profiler" || r.Header.Get("Content-Type") != "application/x-protobuf" || r.Header.Get("X-Key") != "k" {
					t.Errorf("%v, %q, %v", err, names, r.Header)
				}
				if r.URL.Path == "/v1/metrics" {
					metrics++
					return
				}
				w.Header().Set("Content-Type", "application/x-protobuf")
				w.Header().Set("Location", elsewhere.URL)
				w.WriteHeader(c.codes[min(traces, len(c.codes)-1)])
				_, _ = w.Write(c.body)
				traces++
			}))
			defer srv.Close()
			e, err := FromEnv(func(k string) string {
				return map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": srv.URL, "OTEL_EXPORTER_OTLP_HEADERS": "x-key=k"}[k]
			})
			if err != nil {
				t.Fatal(err)
			}
			e.wait = time.Millisecond
			err = e.Export(t.Context(), example())
			if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
				t.Errorf("error: %v", err)
			}
			if traces != c.tries || metrics != 1 {
				t.Errorf("%d tries for traces, %d for metrics", traces, metrics)
			}
		})
	}
}

func TestErrorsHideURL(t *testing.T) {
	e, err := FromEnv(func(k string) string {
		return map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "http://u:secret@127.0.0.1:1/?key=secret"}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond) // ends the retries
	defer cancel()
	if err := e.Export(ctx, example()); err == nil || strings.Contains(err.Error()+e.String(), "secret") {
		t.Errorf("%v, %v", err, e)
	}
}
