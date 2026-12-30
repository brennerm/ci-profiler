// Package collect loads the eBPF programs and turns what they report into a
// model.Recording.
package collect

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/netip"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/btf"
	"github.com/cilium/ebpf/link"
	"github.com/cilium/ebpf/ringbuf"
	"github.com/cilium/ebpf/rlimit"
	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/sys/unix"

	"github.com/brennerm/ci-profiler/internal/detect"
	"github.com/brennerm/ci-profiler/internal/model"
)

// CheckInterval says whether the sampling interval is sensible. Totals don't
// depend on it, only how fine graphs and peaks are.
func CheckInterval(d time.Duration) error {
	if d < 10*time.Millisecond || d > 10*time.Second || d%time.Millisecond != 0 {
		return fmt.Errorf("the sampling interval must be whole milliseconds between 10ms and 10s, not %s", d)
	}
	return nil
}

const (
	evFork = iota + 1
	evExec
	evExit
	evDNS
	evOOM
	evPull
)

type tagState struct {
	model.Tag
	last    bpfStat
	stopped bool
}

// job is what has been recorded for one worker, or for the containers of one GitLab job.
type job struct {
	rec     model.Recording
	helper  string  // how GitLab's helper container was started, to tell it from the script's. In a pod, just "pod"
	ended   uint64  // when the last of a GitLab job's containers ended, 0 while one runs
	rest    bpfStat // tag 0 at that time
	worker  uint32
	t0      uint64  // CLOCK_MONOTONIC at the start
	base    bpfStat // tag 0 at the start
	lost0   model.Lost
	shared0 [2]uint64
	pulls   []*pull
	open    map[uint64]*pull    // by socket
	disks   map[string]diskStat // at the last sample
	swap0   [2]uint64           // read from and written to swap before the start
	cpu0    uint64              // the agent's own CPU time at the start
	procs   []model.Proc
	byKey   map[bpfPkey]int
	byPID   map[uint32]int
	tags    []*tagState
}

// add stores what happened since the last sample as the tag's first n intervals.
func (t *tagState) add(n int, s model.Slice) {
	have := len(t.Slices)
	if n <= have && have > 0 { // the timer was early, or this is the last sample
		l := &t.Slices[have-1]
		for i, v := range s {
			if i == model.SliceMem {
				l[i] = max(l[i], v)
			} else {
				l[i] += v
			}
		}
		return
	}
	// After missed samples, share it out so that later ones stay in place.
	for left := uint64(max(1, n-have)); left > 0; left-- {
		part := s
		for i := range s {
			if i != model.SliceMem {
				part[i] = s[i] / left
				s[i] -= part[i]
			}
		}
		t.Slices = append(t.Slices, part)
	}
}

type recorder struct {
	slice time.Duration
	begin uint64 // when the timer started
	objs  bpfObjects
	links []link.Link
	mem   *link.Iter
	cpus  *ebpf.Memory // the map of the same name

	meminfo, vmstat, diskstats procFile
	// Room for the whole map of tags, so that one system call reads it.
	tagIDs   []uint32
	tagStats []bpfStat

	mu     sync.Mutex
	only   *job              // when recording a single job from inside
	jobs   map[uint32]*job   // by worker, in daemon mode
	gitlab map[uint64]*job   // by GitLab's job ID. nil: to be ignored
	own    map[string]string // in a service container: the variables of its job, the only one to record
	byTag  map[uint32]*job
	dns    map[netip.Addr][]dnsName
	onDone func(*model.Recording)
}

type dnsName struct {
	at   uint64
	name string
}

func mono() uint64 {
	var ts unix.Timespec
	_ = unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts)
	return uint64(ts.Nano())
}

// Record profiles the children of worker until ctx ends. ready is called once
// every program is attached.
func Record(ctx context.Context, worker int, slice time.Duration, ready func() error) (*model.Recording, error) {
	r := newRecorder(slice)
	if err := r.load(false); err != nil {
		return nil, err
	}
	defer r.close()
	r.only = r.newJob(uint32(worker), mono())
	if err := r.objs.Workers.Put(uint32(worker), uint8(1)); err != nil {
		return nil, err
	}
	if err := r.attach(); err != nil {
		return nil, err
	}
	end, err := r.run(ctx, ready)
	if err != nil {
		return nil, err
	}
	return r.finish(r.only, end), nil
}

// Daemon records every job of every runner on this machine until ctx ends.
// done gets each recording when its job has finished, and must not block.
// Jobs that were already running are left out.
func Daemon(ctx context.Context, slice time.Duration, ready func() error, done func(*model.Recording)) error {
	r := newRecorder(slice)
	if err := r.load(true); err != nil {
		return err
	}
	defer r.close()
	r.onDone = done
	r.skipRunning()
	if err := r.attach(); err != nil {
		return err
	}
	_, err := r.run(ctx, ready)
	r.finishGitLab(math.MaxUint64)
	return err
}

func newRecorder(slice time.Duration) *recorder {
	return &recorder{slice: slice, meminfo: procFile{name: "/proc/meminfo"}, vmstat: procFile{name: "/proc/vmstat"}, diskstats: procFile{name: "/proc/diskstats"}, jobs: map[uint32]*job{}, gitlab: map[uint64]*job{}, byTag: map[uint32]*job{}, dns: map[netip.Addr][]dnsName{}}
}

func (r *recorder) newJob(worker uint32, t0 uint64) *job {
	j := &job{worker: worker, t0: t0, disks: r.diskStats(), swap0: swapped(r.vmstat.read()), cpu0: ownCPU(), lost0: r.lost(), byKey: map[bpfPkey]int{}, byPID: map[uint32]int{}, open: map[uint64]*pull{}}
	started := time.Now().Add(-time.Duration(mono() - t0)).UTC()
	j.rec = model.Recording{Version: 1, CPUs: runtime.NumCPU(), StartedAt: started, SliceMS: float64(r.slice.Milliseconds())}
	var u unix.Utsname
	if unix.Uname(&u) == nil {
		j.rec.Kernel = unix.ByteSliceToString(u.Release[:])
	}
	_ = r.objs.Tags.Lookup(uint32(0), &j.base)
	_ = r.objs.SharedBuilds.Get(&j.shared0[0])
	_ = r.objs.SharedBytes.Get(&j.shared0[1])
	return j
}

func (r *recorder) lost() (l model.Lost) {
	_ = r.objs.LostEvents.Get(&l.Events)
	_ = r.objs.LostProcs.Get(&l.Procs)
	_ = r.objs.LostConns.Get(&l.Conns)
	_ = r.objs.LostTags.Get(&l.Tags)
	return l
}

func ownCPU() uint64 {
	var ru unix.Rusage
	if unix.Getrusage(unix.RUSAGE_SELF, &ru) != nil {
		return 0
	}
	return uint64(ru.Utime.Nano() + ru.Stime.Nano())
}

// run collects until ctx ends, and returns when that was.
func (r *recorder) run(ctx context.Context, ready func() error) (uint64, error) {
	rd, err := ringbuf.NewReader(r.objs.Events)
	if err != nil {
		return 0, err
	}
	defer rd.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		var rr ringbuf.Record
		for {
			if err := rd.ReadInto(&rr); err != nil {
				return // closed
			}
			r.mu.Lock()
			r.handle(rr.RawSample)
			r.mu.Unlock()
		}
	}()
	if err := ready(); err != nil {
		return 0, err
	}

	r.begin = mono()
	tick := time.NewTicker(r.slice)
	defer tick.Stop()
	for run := true; run; {
		select {
		case <-tick.C:
		case <-ctx.Done():
			run = false
		}
		r.mu.Lock()
		r.sample()
		r.finishGitLab(mono())
		r.mu.Unlock()
	}
	// Detach first, so nothing comes after the end or arrives while the queue drains.
	r.detach()
	end := mono()
	for i := 0; i < 100 && rd.AvailableBytes() > 0; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	rd.Close()
	<-done
	return end, nil
}

func (r *recorder) load(daemon bool) error {
	_ = rlimit.RemoveMemlock()
	spec, err := loadBpf()
	if err != nil {
		return err
	}
	if err := spec.Variables[bpfVarDaemonMode].Set(daemon); err != nil {
		return err
	}
	if err := spec.Variables[bpfVarInContainer].Set(inContainer); err != nil {
		return err
	}
	if err := spec.Variables[bpfVarHasPrevState].Set(hasPrevState()); err != nil {
		return err
	}
	args, err := recvArgs()
	if err != nil {
		return err
	}
	if err := spec.Variables[bpfVarRecvArgs].Set(args); err != nil {
		return err
	}
	if err := spec.LoadAndAssign(&r.objs, nil); err != nil {
		var ve *ebpf.VerifierError
		if errors.As(err, &ve) {
			return fmt.Errorf("load: %+v", ve)
		}
		return fmt.Errorf("load: %w", err)
	}
	if r.cpus, err = r.objs.Cpus.Memory(); err != nil {
		return fmt.Errorf("map the CPUs: %w", err)
	}
	r.tagIDs = make([]uint32, r.objs.Tags.MaxEntries())
	r.tagStats = make([]bpfStat, len(r.tagIDs))
	return r.objs.Tags.Put(uint32(0), bpfStat{})
}

func (r *recorder) attach() error {
	for name, p := range map[string]*ebpf.Program{
		"sched_switch": r.objs.OnSwitch, "sched_wakeup": r.objs.OnWakeup,
		"exec": r.objs.OnExec, "exit": r.objs.OnExit, "taskstats_exit": r.objs.OnExitMem,
		"tcp_recvmsg": r.objs.OnTcpRecv, "tcp_splice_read": r.objs.OnTcpSplice, "tcp_sendmsg": r.objs.OnTcpSend,
		"fork":                r.objs.OnFork,
		"unix_stream_sendmsg": r.objs.OnUnixSend, "unix_release_sock": r.objs.OnUnixClose,
	} {
		l, err := link.AttachTracing(link.TracingOptions{Program: p})
		if err != nil {
			return fmt.Errorf("attach %s: %w", name, err)
		}
		r.links = append(r.links, l)
	}
	l, err := link.AttachRawTracepoint(link.RawTracepointOptions{Name: "mark_victim", Program: r.objs.OnOom})
	if err != nil {
		return fmt.Errorf("attach mark_victim: %w", err)
	}
	r.links = append(r.links, l)
	if r.mem, err = link.AttachIter(link.IterOptions{Program: r.objs.OnMem}); err != nil {
		return fmt.Errorf("attach memory iterator: %w", err)
	}
	// Host names are a convenience, so carry on without them.
	cgroup, err := topCgroup()
	if err == nil {
		defer cgroup.Close()
		l, err = link.AttachCgroup(link.CgroupOptions{Path: fmt.Sprintf("/proc/self/fd/%d", cgroup.Fd()), Attach: ebpf.AttachCGroupInetIngress, Program: r.objs.OnIngress})
	}
	if err != nil {
		slog.Warn("no host names, because cgroup_skb couldn't be attached", "err", err)
	} else {
		r.links = append(r.links, l)
	}
	return nil
}

func (r *recorder) detach() {
	var wg sync.WaitGroup
	for _, l := range r.links {
		wg.Go(func() { l.Close() }) // each waits for the kernel, so do it at once
	}
	wg.Wait()
	r.links = nil
}

func (r *recorder) close() {
	r.detach()
	if r.mem != nil {
		r.mem.Close()
	}
	r.objs.Close()
	r.meminfo.close()
	r.vmstat.close()
	r.diskstats.close()
}

func (r *job) ms(ts uint64) float64 {
	if ts < r.t0 {
		return 0
	}
	return float64((ts-r.t0)/1000) / 1000
}

func (r *recorder) handle(b []byte) {
	switch binary.LittleEndian.Uint32(b) {
	case evFork:
		var e bpfEvFork
		if !decode(b, &e) {
			return
		}
		if e.IsRoot != 0 {
			j := r.only
			if j == nil {
				j = r.jobs[e.Ppid]
			}
			if j == nil { // the worker's own event got lost
				_ = r.objs.Tags.Delete(e.H.Tag)
				return
			}
			r.byTag[e.H.Tag] = j
			i := j.proc(e.H.P, e.H.Tag, e.H.Ts, int(e.Ppid))
			j.tags = append(j.tags, &tagState{Tag: model.Tag{ID: int(e.H.Tag), Root: i, Start: j.ms(e.H.Ts)}})
		} else if j := r.jobOf(e.H.Tag); j != nil {
			j.proc(e.H.P, e.H.Tag, e.H.Ts, int(e.Ppid))
		}
	case evExec:
		var e bpfEvExec
		if !decode(b, &e) {
			return
		}
		if e.IsWorker != 0 {
			r.jobs[e.H.P.Tgid] = r.newJob(e.H.P.Tgid, e.H.Ts)
			return
		}
		if e.Job[0] != 0 {
			r.container(&e)
		} else if e.IsStage != 0 {
			r.stage(&e)
		}
		j := r.jobOf(e.H.Tag)
		if j == nil {
			return
		}
		i := j.proc(e.H.P, e.H.Tag, e.H.Ts, -1)
		if e.Client.Tgid != 0 { // a container, so it has no parent in the step yet
			j.procs[i].Tag = int(e.H.Tag)
			if c, ok := j.byKey[e.Client]; ok && c < i {
				j.procs[i].Parent = c
			} else if t := j.tag(e.H.Tag); t != nil {
				j.procs[i].Parent = t.Root
			}
		}
		if e.Left != 0 {
			j.procs[i].Tag, j.procs[i].Parent = 0, -1
		}
		if t := j.tag(e.H.Tag); t != nil && t.Root == i && !t.EnvOK && j.rec.GitLab == nil {
			var env map[string]string
			env, t.EnvOK = jobEnv(int(e.H.P.Tgid), githubNames)
			t.Action = env["GITHUB_ACTION"]
			if r.only == nil && j.rec.GitHub == nil && env["GITHUB_RUN_ID"] != "" {
				delete(env, "GITHUB_ACTION")
				j.rec.GitHub = env
			}
		}
		p := &j.procs[i]
		label, tool := detect.Command(cstr(e.File[:]), splitArgs(e.Args[:], e.ArgsLen))
		// "cargo run" turns into the program it built. It's still that command.
		if tool || !p.Tool || !p.Exec {
			p.Label, p.Tool = label, tool
		}
		if j.rec.GitLab != nil && (p.Label == "bash" || p.Label == "sh") {
			if t := j.tag(e.H.Tag); t != nil && (t.Action == "helper" || t.Action != "service" && t.Root == i) {
				p.Label += " (step script)"
			}
		}
		p.Exec = true
	case evExit:
		var e bpfEvExit
		if !decode(b, &e) {
			return
		}
		if j := r.jobs[e.H.P.Tgid]; j != nil && e.H.Tag == 0 {
			r.sample()
			delete(r.jobs, j.worker)
			r.onDone(r.finish(j, e.H.Ts))
			return
		}
		j := r.jobOf(e.H.Tag)
		if j == nil {
			return
		}
		i := j.proc(e.H.P, e.H.Tag, e.H.Ts, -1)
		p := &j.procs[i]
		p.End, p.Running = j.ms(e.H.Ts), false
		p.Exit = int(e.Code >> 8 & 0xff)
		if s := e.Code & 0x7f; s != 0 {
			p.Exit = 128 + int(s)
		}
		p.Stat = stat(e.S)
		if p.Exec { // otherwise it may have used its parent's memory
			p.Mem = max(p.Mem, e.S.Peak*pageSize)
		}
		if t := j.tag(e.H.Tag); t != nil && t.Root == i {
			t.End, t.stopped = p.End, true
			if t.Action == lastStage && r.own == nil { // the pod's services still run
				r.sample()
				r.finishJob(j, e.H.Ts)
				return
			}
			if j.rec.GitLab != nil && !slices.ContainsFunc(j.tags, func(t *tagState) bool { return !t.stopped }) {
				r.sample()
				j.ended = e.H.Ts
				_ = r.objs.Tags.Lookup(uint32(0), &j.rest)
			}
		}
	case evOOM:
		var e bpfEvOom
		if !decode(b, &e) {
			return
		}
		r.each(func(j *job) { j.oomKill(e.Pid, e.H.Ts) })
	case evPull:
		var e bpfEvPull
		if !decode(b, &e) {
			return
		}
		if j := r.jobOf(e.H.Tag); j != nil {
			j.pull(&e)
		}
	case evDNS:
		var e bpfEvDns
		if decode(b, &e) && e.Len <= uint32(len(e.Data)) {
			r.answer(e.H.Ts, e.Data[:e.Len])
		}
	}
}

// jobOf returns the job a tag belongs to. A single recording also takes
// everything untagged.
func (r *recorder) jobOf(tag uint32) *job {
	if r.only != nil {
		return r.only
	}
	return r.byTag[tag]
}

func (j *job) tag(id uint32) *tagState {
	for _, t := range j.tags {
		if t.ID == int(id) {
			return t
		}
	}
	return nil
}

func (j *job) oomKill(pid uint32, ts uint64) {
	k := model.OOMKill{Time: j.ms(ts), Proc: -1, Label: "unknown"}
	if i, ok := j.byPID[pid]; ok {
		k.Proc, k.Label = i, j.procs[i].Label
		j.procs[i].OOM = true
	} else if l := comm(pid); l != "" {
		k.Label = l
	}
	j.rec.OOMKills = append(j.rec.OOMKills, k)
}

// decode copies what the kernel wrote into the struct generated for it, which
// has the same layout. encoding/binary would look at each field every time.
func decode[T any](b []byte, v *T) bool {
	to := unsafe.Slice((*byte)(unsafe.Pointer(v)), unsafe.Sizeof(*v))
	return copy(to, b) == len(to)
}

// proc returns the index of a process, adding it if it is new.
func (r *job) proc(k bpfPkey, tag uint32, ts uint64, ppid int) int {
	if i, ok := r.byKey[k]; ok {
		return i
	}
	p := model.Proc{PID: int(k.Tgid), Parent: -1, Tag: int(tag), Start: r.ms(ts), Running: true}
	if j, ok := r.byPID[uint32(ppid)]; ppid > 0 && ok {
		p.Parent, p.Label, p.Tool = j, r.procs[j].Label, r.procs[j].Tool
	}
	if ppid < 0 || p.Label == "" {
		// Already running when we started.
		p.Label = comm(k.Tgid)
	}
	i := len(r.procs)
	r.procs = append(r.procs, p)
	r.byKey[k], r.byPID[k.Tgid] = i, i
	return i
}

// The only variables that are kept. The runner sets them, and none is secret.
var githubNames = []string{
	"GITHUB_ACTION", "GITHUB_SERVER_URL", "GITHUB_REPOSITORY", "GITHUB_WORKFLOW", "GITHUB_JOB", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT",
	"GITHUB_EVENT_NAME", "GITHUB_HEAD_REF", "GITHUB_REF_NAME", "GITHUB_SHA", "RUNNER_NAME",
}

// inContainer: this process has its own process IDs, so /proc doesn't have those
// that eBPF reports, or has others under the same number.
var inContainer = func() bool {
	const machine = "pid:[4026531836]" // the same on every Linux
	ns, err := os.Readlink("/proc/self/ns/pid")
	return err == nil && ns != machine
}()

// comm returns the label of a process that didn't start under our eyes.
func comm(pid uint32) string {
	if inContainer {
		return ""
	}
	c, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return ""
	}
	label, _ := detect.Command(strings.TrimSpace(string(c)), nil)
	return label
}

// topCgroup opens the cgroup that all others are in. Containers only see their
// own, but the machine's always has this ID.
func topCgroup() (*os.File, error) {
	dir, err := os.Open("/sys/fs/cgroup")
	if err != nil || !inContainer {
		return dir, err
	}
	defer dir.Close()
	const kernfs = 0xfe
	fd, err := unix.OpenByHandleAt(int(dir.Fd()), unix.NewFileHandle(kernfs, []byte{1, 0, 0, 0, 0, 0, 0, 0}), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "cgroup"), nil
}

// jobEnv reads those variables and drops the rest, which may hold secrets.
func jobEnv(pid int, names []string) (map[string]string, bool) {
	if inContainer {
		return nil, false
	}
	f, err := os.Open(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		return nil, false
	}
	defer f.Close()
	// In one read, because the file seems to end as soon as the process runs
	// another program. shortcut: 2 MB is the usual limit for variables and
	// arguments, read more if someone raises it with ulimit -s.
	b := make([]byte, 2<<20)
	n, err := f.Read(b)
	if err != nil {
		return nil, false
	}
	env := map[string]string{}
	for _, kv := range bytes.Split(b[:n], []byte{0}) {
		k, v, _ := bytes.Cut(kv, []byte{'='})
		if slices.Contains(names, string(k)) {
			env[string(k)] = string(v)
		}
	}
	return env, true
}

func (r *recorder) answer(ts uint64, b []byte) {
	var p dnsmessage.Parser
	h, err := p.Start(b)
	if err != nil || !h.Response {
		return
	}
	qs, err := p.AllQuestions()
	if err != nil || len(qs) == 0 {
		return
	}
	name := strings.ToLower(strings.TrimSuffix(qs[0].Name.String(), "."))
	for {
		a, err := p.Answer()
		if err != nil {
			return
		}
		var ip netip.Addr
		switch d := a.Body.(type) {
		case *dnsmessage.AResource:
			ip = netip.AddrFrom4(d.A)
		case *dnsmessage.AAAAResource:
			ip = netip.AddrFrom16(d.AAAA)
		default:
			continue
		}
		if l := r.dns[ip]; len(l) == 0 || l[len(l)-1].name != name {
			r.dns[ip] = append(l, dnsName{ts, name})
		}
	}
}

// host picks the last name that resolved to the address before it was used.
func (r *recorder) host(raw [4]uint32, first uint64) string {
	var b [16]byte
	for i, v := range raw {
		binary.LittleEndian.PutUint32(b[i*4:], v)
	}
	ip := netip.AddrFrom16(b).Unmap()
	host := ip.String()
	for i, n := range r.dns[ip] {
		if i == 0 || n.at <= first {
			host = n.name
		}
	}
	return host
}

// ticks returns how often the timer has fired by then. Samples follow shortly
// after, so counting this way is safe from small delays.
func (r *recorder) ticks(ts uint64) int {
	return int(math.Floor(float64(int64(ts-r.begin)) / float64(r.slice)))
}

// offset returns how many milliseconds after ts the timer fired next.
func (r *recorder) offset(ts uint64) float64 {
	ns := int64(r.begin-ts) % int64(r.slice)
	if ns < 0 {
		ns += int64(r.slice)
	}
	return float64(ns) / 1e6
}

// each calls f for every job that runs now.
func (r *recorder) each(f func(*job)) {
	if r.only != nil {
		f(r.only)
	}
	for _, j := range r.jobs {
		f(j)
	}
	for _, j := range r.gitlab {
		if j != nil && j.ended == 0 {
			f(j)
		}
	}
}

func (r *recorder) sample() {
	waiting := true
	r.each(func(*job) { waiting = false })
	if waiting {
		return
	}
	// These can take a moment, so read the clock after them, right before the counters.
	mem := r.memory(mono())
	total, avail := machineMemory(r.meminfo.read())
	swap := swapped(r.vmstat.read())
	disks := r.diskStats()
	now := mono()
	running := r.running(now)
	tags := r.tags()
	r.each(func(j *job) {
		j.disk(disks, uint64(j.ms(now)))
		if total > 0 {
			m := &j.rec.Memory
			m.Total, m.Peak = total, max(m.Peak, total-avail)
			m.SwapIn, m.SwapOut = sub(swap[0], j.swap0[0]), sub(swap[1], j.swap0[1])
			m.Samples = append(m.Samples, [2]uint64{uint64(j.ms(now)), total - avail})
		}
		for _, t := range j.tags {
			s, ok := tags[uint32(t.ID)]
			if !ok {
				continue
			}
			s.Cpu += running[uint32(t.ID)]
			n := r.ticks(now) - r.ticks(j.t0+uint64(t.Start*1e6))
			t.add(n, model.Slice{
				sub(s.Cpu, t.last.Cpu) / 1000, sub(s.Runq, t.last.Runq) / 1000,
				sub(s.Io, t.last.Io) / 1000, sub(s.Rx, t.last.Rx), mem[uint32(t.ID)],
				sub(s.DiskRead, t.last.DiskRead), sub(s.DiskWritten, t.last.DiskWritten),
			})
			s.Cpu = max(s.Cpu, t.last.Cpu)
			t.last = s
		}
	})
}

// running returns for how long the current threads of each tag have been on a
// CPU. The kernel only adds that to the tag when they leave it.
func (r *recorder) running(now uint64) map[uint32]uint64 {
	res := map[uint32]uint64{}
	var b [unsafe.Sizeof(bpfCpuCur{})]byte
	for cpu := range runtime.NumCPU() {
		var c bpfCpuCur
		if _, err := r.cpus.ReadAt(b[:], int64(cpu*len(b))); err == nil && decode(b[:], &c) && c.Pid != 0 && c.Ts < now {
			res[c.Tag] += now - c.Ts
		}
	}
	return res
}

// tags reads the counters of all tags at once.
func (r *recorder) tags() map[uint32]bpfStat {
	var all ebpf.MapBatchCursor
	n, err := r.objs.Tags.BatchLookup(&all, r.tagIDs, r.tagStats, nil)
	if err != nil && !errors.Is(err, ebpf.ErrKeyNotExist) { // which means that there are no more
		return nil
	}
	res := make(map[uint32]bpfStat, n)
	for i, id := range r.tagIDs[:n] {
		res[id] = r.tagStats[i]
	}
	return res
}

var pageSize = uint64(os.Getpagesize())

// memory updates the peaks of every process and what each has done on disk, and returns the bytes in use per tag.
func (r *recorder) memory(now uint64) map[uint32]uint64 {
	use := map[uint32]uint64{}
	f, err := r.mem.Open()
	if err != nil {
		return use
	}
	defer f.Close()
	b, _ := io.ReadAll(f)
	type tree struct {
		j *job
		i int
	}
	trees := map[tree]uint64{}
	var m bpfMem
	for size := binary.Size(m); len(b) >= size; b = b[size:] {
		if !decode(b[:size], &m) {
			break
		}
		j := r.jobOf(m.Tag)
		if j == nil {
			continue
		}
		i, ok := j.byKey[m.P]
		if !ok {
			continue
		}
		p := &j.procs[i]
		// Until a new process runs its own program, it only has its parent's memory.
		// Those that never do are workers of their own once they live on.
		if !p.Exec && j.ms(now)-p.Start < 200 {
			continue
		}
		n := m.Pages * pageSize
		p.Mem = max(p.Mem, n)
		use[m.Tag] += n
		for ; i >= 0 && j.procs[i].Tag == int(m.Tag); i = j.procs[i].Parent {
			trees[tree{j, i}] += n
		}
	}
	for t, n := range trees {
		p := &t.j.procs[t.i]
		p.TreeMem = max(p.TreeMem, n)
	}
	return use
}

// procFile is a file in /proc that stays open, because it is read for every
// sample. Reading it from the start again gives new contents.
type procFile struct {
	name string
	f    *os.File
	buf  []byte
}

// read returns the contents, or nothing if that fails. They are valid until the next call.
func (p *procFile) read() []byte {
	if p.f == nil {
		f, err := os.Open(p.name)
		if err != nil {
			return nil
		}
		p.f, p.buf = f, make([]byte, 8<<10)
	}
	for {
		n, err := p.f.ReadAt(p.buf, 0)
		if err == io.EOF {
			return p.buf[:n]
		} else if err != nil {
			return nil
		}
		p.buf = make([]byte, 2*len(p.buf)) // there may be more
	}
}

func (p *procFile) close() {
	if p.f != nil {
		p.f.Close()
		p.f = nil
	}
}

type diskStat struct{ read, written, ops, busyMS uint64 }

func (r *recorder) diskStats() map[string]diskStat {
	return diskStats(r.diskstats.read(), physical)
}

// diskStats reads the counters of physical disks. Partitions, loop devices and
// the like would count the same data again.
func diskStats(b []byte, physical func(dev string) bool) map[string]diskStat {
	res := map[string]diskStat{}
	for l := range bytes.Lines(b) {
		var f [13][]byte
		n := 0
		for w := range bytes.FieldsSeq(l) {
			f[n] = w
			if n++; n == len(f) || n == 3 && !physical(string(w)) {
				break
			}
		}
		if n < len(f) {
			continue
		}
		v := func(i int) uint64 { v, _ := strconv.ParseUint(string(f[i]), 10, 64); return v }
		res[string(f[2])] = diskStat{read: v(5) * 512, written: v(9) * 512, ops: v(3) + v(7), busyMS: v(12)}
	}
	return res
}

var isPhysical = map[string]bool{}

func physical(dev string) bool {
	yes, known := isPhysical[dev]
	if !known {
		_, err := os.Stat("/sys/block/" + dev + "/device")
		yes = err == nil
		isPhysical[dev] = yes
	}
	return yes
}

func (j *job) disk(now map[string]diskStat, ms uint64) {
	var d diskStat
	for name, n := range now {
		o, ok := j.disks[name]
		if !ok {
			continue // just plugged in
		}
		d.read += sub(n.read, o.read)
		d.written += sub(n.written, o.written)
		d.ops += sub(n.ops, o.ops)
		d.busyMS = max(d.busyMS, sub(n.busyMS, o.busyMS))
	}
	j.disks = now
	if len(now) == 0 {
		return
	}
	r := &j.rec.Disk
	r.Read += d.read
	r.Written += d.written
	r.Ops += d.ops
	r.Busy += float64(d.busyMS)
	r.Samples = append(r.Samples, [4]uint64{ms, d.read, d.written, d.ops})
}

// machineMemory reads /proc/meminfo, which starts with these.
func machineMemory(b []byte) (total, avail uint64) {
	for l := range bytes.Lines(b) {
		name, rest, _ := bytes.Cut(l, []byte(":"))
		if string(name) != "MemTotal" && string(name) != "MemAvailable" {
			continue
		}
		kb, err := strconv.ParseUint(string(bytes.TrimSpace(bytes.TrimSuffix(bytes.TrimSpace(rest), []byte("kB")))), 10, 64)
		if err != nil {
			return 0, 0
		}
		if string(name) == "MemAvailable" {
			return total, kb << 10
		}
		total = kb << 10
	}
	return 0, 0
}

// swapped reads from /proc/vmstat how many bytes the machine has read from swap
// and written to it since it started.
func swapped(b []byte) (res [2]uint64) {
	for l := range bytes.Lines(b) {
		name, n, _ := bytes.Cut(bytes.TrimSpace(l), []byte(" "))
		for i, want := range [...]string{"pswpin", "pswpout"} {
			if string(name) == want {
				pages, _ := strconv.ParseUint(string(n), 10, 64)
				res[i] = pages * uint64(os.Getpagesize())
			}
		}
	}
	return res
}

// finish completes a job's recording and frees what the kernel kept for it.
func (r *recorder) finish(j *job, end uint64) *model.Recording {
	rec := &j.rec
	rec.Daemon = r.only == nil
	rec.Duration = j.ms(end)
	rec.SliceOffset = r.offset(j.t0)

	var k bpfPkey
	var s bpfStat
	if rec.Daemon {
		for k, i := range j.byKey {
			if j.procs[i].Running { // outlived the job
				if r.objs.Procs.Lookup(k, &s) == nil {
					j.procs[i].Stat = stat(s)
				}
				_ = r.objs.Procs.Delete(k)
			}
		}
	} else {
		for it := r.objs.Procs.Iterate(); it.Next(&k, &s); {
			if _, known := j.byKey[k]; !known && s.Cpu < 1e6 && s.Rx == 0 {
				continue // idle processes that were already there
			}
			j.procs[j.proc(k, 0, j.t0, -1)].Stat = stat(s)
		}
	}
	for i := len(j.procs) - 1; i >= 0; i-- { // parents come before their children
		p := &j.procs[i]
		if p.Running {
			p.End = rec.Duration
		}
		p.TreeMem = max(p.TreeMem, p.Mem)
		if p.Parent >= 0 && j.procs[p.Parent].Tag == p.Tag {
			up := &j.procs[p.Parent]
			up.TreeMem = max(up.TreeMem, p.TreeMem)
		}
	}
	for _, t := range j.tags {
		if r.objs.Tags.Lookup(uint32(t.ID), &s) == nil {
			t.Stat = stat(s)
		}
		if !t.stopped {
			t.End = rec.Duration
		}
		// Every tag is sampled to the end, for background processes. Most have none.
		for n := len(t.Slices); n > 0 && t.Slices[n-1] == (model.Slice{}); n-- {
			t.Slices = t.Slices[:n-1]
		}
		rec.Tags = append(rec.Tags, t.Tag)
	}
	if s = j.rest; j.ended != 0 || r.objs.Tags.Lookup(uint32(0), &s) == nil {
		rec.Untagged = model.Stat{CPU: sub(s.Cpu, j.base.Cpu), RX: sub(s.Rx, j.base.Rx), TX: sub(s.Tx, j.base.Tx),
			RXLocal: sub(s.RxLocal, j.base.RxLocal), TXLocal: sub(s.TxLocal, j.base.TxLocal)}
	}
	var ck bpfCkey
	var c bpfConn
	var used []bpfCkey
	for it := r.objs.Conns.Iterate(); it.Next(&ck, &c); {
		i, known := j.byKey[ck.P]
		if ck.P.Tgid == 0 && ck.Via != 0 { // for several commands of one step
			if t := j.tag(ck.P.Pad); t != nil {
				i, known = t.Root, true
			}
		}
		if !known {
			if rec.Daemon {
				continue // another job's
			}
			i = j.proc(ck.P, 0, c.First, -1)
		}
		used = append(used, ck)
		rec.Conns = append(rec.Conns, model.Conn{
			Proc: i, Host: r.host(ck.Addr, c.First), Port: int(ck.Port),
			RX: c.Rx, TX: c.Tx, First: j.ms(c.First), Last: j.ms(c.Last), Via: [...]string{"", "dockerd", "buildkitd"}[min(ck.Via, 2)],
		})
	}
	rec.Procs = j.procs
	_ = r.objs.SharedBuilds.Get(&rec.SharedBuilds)
	rec.SharedBuilds -= j.shared0[0]
	_ = r.objs.SharedBytes.Get(&rec.SharedBytes)
	rec.SharedBytes -= j.shared0[1]
	for _, p := range j.pulls {
		if p.End == 0 {
			p.End = rec.Duration
		}
	}
	share(j.pulls)
	for _, p := range j.pulls {
		rec.Pulls = append(rec.Pulls, p.Pull)
	}
	now := r.lost()
	rec.Lost = model.Lost{Events: now.Events - j.lost0.Events, Procs: now.Procs - j.lost0.Procs, Conns: now.Conns - j.lost0.Conns, Tags: now.Tags - j.lost0.Tags}
	rec.AgentCPU = sub(ownCPU(), j.cpu0)

	if rec.Daemon {
		for _, t := range j.tags {
			_ = r.objs.Tags.Delete(uint32(t.ID))
			delete(r.byTag, uint32(t.ID))
		}
		for _, ck := range used {
			_ = r.objs.Conns.Delete(ck)
		}
		for ip, l := range r.dns { // programs look names up again within an hour
			if l[len(l)-1].at+uint64(time.Hour) < end {
				delete(r.dns, ip)
			}
		}
	}
	return rec
}

func stat(s bpfStat) model.Stat {
	return model.Stat{CPU: s.Cpu, RunQ: s.Runq, IO: s.Io, Sleep: s.Sleep, RX: s.Rx, TX: s.Tx, RXLocal: s.RxLocal, TXLocal: s.TxLocal, DiskRead: s.DiskRead, DiskWritten: s.DiskWritten}
}

func sub(a, b uint64) uint64 {
	if a < b {
		return 0
	}
	return a - b
}

func cstr(c []int8) string {
	var b []byte
	for _, x := range c {
		if x == 0 {
			break
		}
		b = append(b, byte(x))
	}
	return string(b)
}

func splitArgs(c []int8, n uint32) []string {
	b := make([]byte, 0, len(c))
	for _, x := range c[:min(int(n), len(c))] {
		b = append(b, byte(x))
	}
	return strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
}

// FindWorker returns the runner's worker: the closest ancestor of this process
// called name, or else the only process with that name.
func FindWorker(name string) (int, error) {
	for pid := os.Getppid(); pid > 1; {
		comm, ppid := procInfo(pid)
		if comm == name {
			return pid, nil
		}
		pid = ppid
	}
	var found []int
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil {
			if comm, _ := procInfo(pid); comm == name {
				found = append(found, pid)
			}
		}
	}
	if len(found) != 1 {
		return 0, fmt.Errorf("found %d processes called %s, need exactly one", len(found), name)
	}
	return found[0], nil
}

func procInfo(pid int) (comm string, ppid int) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", 0
	}
	s := string(b)
	open, end := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if open < 0 || end < open {
		return "", 0
	}
	if f := strings.Fields(s[end+1:]); len(f) > 1 {
		ppid, _ = strconv.Atoi(f[1])
	}
	return s[open+1 : end], ppid
}

// hasPrevState says whether sched_switch passes the previous state, as it does since Linux 5.18 or so.
func hasPrevState() bool {
	k, err := btf.LoadKernelSpec()
	if err != nil {
		return true
	}
	var t *btf.Typedef
	if k.TypeByName("btf_trace_sched_switch", &t) != nil {
		return true
	}
	p, ok := t.Type.(*btf.Pointer)
	if !ok {
		return true
	}
	f, ok := p.Target.(*btf.FuncProto)
	return !ok || len(f.Params) > 4
}

// recvArgs returns how many arguments the kernel's tcp_recvmsg has.
func recvArgs() (uint32, error) {
	k, err := btf.LoadKernelSpec()
	if err != nil {
		return 0, err
	}
	var f *btf.Func
	if err := k.TypeByName("tcp_recvmsg", &f); err != nil {
		return 0, err
	}
	p, ok := f.Type.(*btf.FuncProto)
	if !ok || len(p.Params) < 4 || len(p.Params) > 6 {
		return 0, fmt.Errorf("this kernel's tcp_recvmsg is unknown: %v", f.Type)
	}
	return uint32(len(p.Params)), nil
}
