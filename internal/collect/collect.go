// Package collect loads the eBPF programs and turns what they report into a
// model.Recording.
package collect

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/link"
	"github.com/cilium/ebpf/ringbuf"
	"github.com/cilium/ebpf/rlimit"
	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/sys/unix"

	"github.com/brennerm/ci-profiler/internal/detect"
	"github.com/brennerm/ci-profiler/internal/model"
)

const slice = 100 * time.Millisecond

const (
	evFork = iota + 1
	evExec
	evExit
	evDNS
)

type tagState struct {
	model.Tag
	last    bpfStat
	stopped bool
}

type recorder struct {
	objs  bpfObjects
	links []link.Link
	t0    uint64 // CLOCK_MONOTONIC at the start

	mu    sync.Mutex
	procs []model.Proc
	byKey map[bpfPkey]int
	byPID map[uint32]int
	tags  []*tagState
	byTag map[uint32]*tagState
	dns   map[netip.Addr][]dnsName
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
func Record(ctx context.Context, worker int, ready func() error) (*model.Recording, error) {
	_ = rlimit.RemoveMemlock()
	r := &recorder{byKey: map[bpfPkey]int{}, byPID: map[uint32]int{}, byTag: map[uint32]*tagState{}, dns: map[netip.Addr][]dnsName{}}
	if err := r.load(worker); err != nil {
		return nil, err
	}
	defer r.close()
	r.t0 = mono()
	rec := &model.Recording{Version: 1, CPUs: runtime.NumCPU(), StartedAt: time.Now().UTC(), SliceMS: float64(slice.Milliseconds())}
	var u unix.Utsname
	if unix.Uname(&u) == nil {
		rec.Kernel = unix.ByteSliceToString(u.Release[:])
	}

	rd, err := ringbuf.NewReader(r.objs.Events)
	if err != nil {
		return nil, err
	}
	defer rd.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		var rr ringbuf.Record
		for {
			if err := rd.ReadInto(&rr); err != nil {
				return // deadline passed or closed
			}
			r.mu.Lock()
			r.handle(rr.RawSample)
			r.mu.Unlock()
		}
	}()
	if err := ready(); err != nil {
		return nil, err
	}

	tick := time.NewTicker(slice)
	defer tick.Stop()
	for run := true; run; {
		select {
		case <-tick.C:
		case <-ctx.Done():
			run = false
		}
		r.mu.Lock()
		r.sample()
		r.mu.Unlock()
	}
	end := mono()
	// Detach first, so nothing new arrives while the queue drains.
	r.detach()
	for i := 0; i < 100 && rd.AvailableBytes() > 0; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	rd.Close()
	<-done
	return r.finish(rec, end)
}

func (r *recorder) load(worker int) error {
	spec, err := loadBpf()
	if err != nil {
		return err
	}
	if err := spec.Variables[bpfVarWorkerTgid].Set(uint32(worker)); err != nil {
		return err
	}
	if err := spec.LoadAndAssign(&r.objs, nil); err != nil {
		var ve *ebpf.VerifierError
		if errors.As(err, &ve) {
			return fmt.Errorf("load: %+v", ve)
		}
		return fmt.Errorf("load: %w", err)
	}
	for name, p := range map[string]*ebpf.Program{
		"sched_switch": r.objs.OnSwitch, "sched_wakeup": r.objs.OnWakeup,
		"exec": r.objs.OnExec, "exit": r.objs.OnExit,
		"tcp_cleanup_rbuf": r.objs.OnTcpRecv, "tcp_sendmsg": r.objs.OnTcpSend,
		"fork": r.objs.OnFork,
	} {
		l, err := link.AttachTracing(link.TracingOptions{Program: p})
		if err != nil {
			r.close()
			return fmt.Errorf("attach %s: %w", name, err)
		}
		r.links = append(r.links, l)
	}
	// Host names are a convenience, so carry on without them.
	l, err := link.AttachCgroup(link.CgroupOptions{Path: "/sys/fs/cgroup", Attach: ebpf.AttachCGroupInetIngress, Program: r.objs.OnIngress})
	if err != nil {
		fmt.Fprintln(os.Stderr, "no host names, attach cgroup_skb:", err)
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
	r.objs.Close()
}

func (r *recorder) ms(ts uint64) float64 {
	if ts < r.t0 {
		return 0
	}
	return float64((ts-r.t0)/1000) / 1000
}

func (r *recorder) handle(b []byte) {
	switch binary.LittleEndian.Uint32(b) {
	case evFork:
		var e bpfEvFork
		if decode(b, &e) {
			i := r.proc(e.H.P, e.H.Tag, e.H.Ts, int(e.Ppid))
			if e.IsRoot != 0 {
				t := &tagState{Tag: model.Tag{ID: int(e.H.Tag), Root: i, Start: r.ms(e.H.Ts)}}
				r.tags = append(r.tags, t)
				r.byTag[e.H.Tag] = t
			}
		}
	case evExec:
		var e bpfEvExec
		if decode(b, &e) {
			i := r.proc(e.H.P, e.H.Tag, e.H.Ts, -1)
			if t := r.byTag[e.H.Tag]; t != nil && t.Root == i && !t.EnvOK {
				t.Action, t.EnvOK = githubAction(int(e.H.P.Tgid))
			}
			p := &r.procs[i]
			p.Exec = true
			p.Label, p.Tool = detect.Command(cstr(e.File[:]), splitArgs(e.Args[:], e.ArgsLen))
		}
	case evExit:
		var e bpfEvExit
		if decode(b, &e) {
			i := r.proc(e.H.P, e.H.Tag, e.H.Ts, -1)
			p := &r.procs[i]
			p.End, p.Running = r.ms(e.H.Ts), false
			p.Exit = int(e.Code >> 8 & 0xff)
			if s := e.Code & 0x7f; s != 0 {
				p.Exit = 128 + int(s)
			}
			p.Stat = stat(e.S)
			if t := r.byTag[e.H.Tag]; t != nil && t.Root == i {
				t.End, t.stopped = p.End, true
			}
		}
	case evDNS:
		var e bpfEvDns
		if decode(b, &e) && e.Len <= uint32(len(e.Data)) {
			r.answer(e.H.Ts, e.Data[:e.Len])
		}
	}
}

func decode(b []byte, v any) bool {
	return binary.Read(bytes.NewReader(b), binary.LittleEndian, v) == nil
}

// proc returns the index of a process, adding it if it is new.
func (r *recorder) proc(k bpfPkey, tag uint32, ts uint64, ppid int) int {
	if i, ok := r.byKey[k]; ok {
		return i
	}
	p := model.Proc{PID: int(k.Tgid), Parent: -1, Tag: int(tag), Start: r.ms(ts), Running: true}
	if j, ok := r.byPID[uint32(ppid)]; ppid > 0 && ok {
		p.Parent, p.Label, p.Tool = j, r.procs[j].Label, r.procs[j].Tool
	}
	if ppid < 0 || p.Label == "" {
		// Already running when we started.
		if c, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", k.Tgid)); err == nil {
			p.Label, _ = detect.Command(strings.TrimSpace(string(c)), nil)
		}
	}
	i := len(r.procs)
	r.procs = append(r.procs, p)
	r.byKey[k], r.byPID[k.Tgid] = i, i
	return i
}

// githubAction reads one variable and drops the rest, which may hold secrets.
func githubAction(pid int) (string, bool) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil || len(b) == 0 {
		return "", false
	}
	for _, kv := range bytes.Split(b, []byte{0}) {
		if v, ok := bytes.CutPrefix(kv, []byte("GITHUB_ACTION=")); ok {
			return string(v), true
		}
	}
	return "", true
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

func (r *recorder) sample() {
	now := mono()
	running := map[uint32]uint64{}
	for cpu := range uint32(runtime.NumCPU()) {
		var c bpfCpuCur
		if r.objs.Cpus.Lookup(cpu, &c) == nil && c.Pid != 0 && c.Ts < now {
			running[c.Tag] += now - c.Ts
		}
	}
	for _, t := range r.tags {
		var s bpfStat
		if r.objs.Tags.Lookup(uint32(t.ID), &s) != nil {
			continue
		}
		s.Cpu += running[uint32(t.ID)]
		t.Slices = append(t.Slices, model.Slice{
			sub(s.Cpu, t.last.Cpu) / 1000, sub(s.Runq, t.last.Runq) / 1000,
			sub(s.Io, t.last.Io) / 1000, sub(s.Rx, t.last.Rx),
		})
		s.Cpu = max(s.Cpu, t.last.Cpu)
		t.last = s
	}
}

func (r *recorder) finish(rec *model.Recording, end uint64) (*model.Recording, error) {
	rec.Duration = r.ms(end)

	var k bpfPkey
	var s bpfStat
	for it := r.objs.Procs.Iterate(); it.Next(&k, &s); {
		if _, known := r.byKey[k]; !known && s.Cpu < 1e6 && s.Rx == 0 {
			continue // idle processes that were already there
		}
		r.procs[r.proc(k, 0, r.t0, -1)].Stat = stat(s)
	}
	for i := range r.procs {
		if r.procs[i].Running {
			r.procs[i].End = rec.Duration
		}
	}
	for _, t := range r.tags {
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
	if r.objs.Tags.Lookup(uint32(0), &s) == nil {
		rec.Untagged = stat(s)
	}
	var ck bpfCkey
	var c bpfConn
	for it := r.objs.Conns.Iterate(); it.Next(&ck, &c); {
		rec.Conns = append(rec.Conns, model.Conn{
			Proc: r.proc(ck.P, 0, c.First, -1), Host: r.host(ck.Addr, c.First), Port: int(ck.Port),
			RX: c.Rx, TX: c.Tx, First: r.ms(c.First), Last: r.ms(c.Last),
		})
	}
	rec.Procs = r.procs
	_ = r.objs.LostEvents.Get(&rec.Lost.Events)
	_ = r.objs.LostProcs.Get(&rec.Lost.Procs)
	_ = r.objs.LostConns.Get(&rec.Lost.Conns)
	_ = r.objs.LostTags.Get(&rec.Lost.Tags)
	var ru unix.Rusage
	if unix.Getrusage(unix.RUSAGE_SELF, &ru) == nil {
		rec.AgentCPU = uint64(ru.Utime.Nano() + ru.Stime.Nano())
	}
	return rec, nil
}

func stat(s bpfStat) model.Stat {
	return model.Stat{CPU: s.Cpu, RunQ: s.Runq, IO: s.Io, Sleep: s.Sleep, RX: s.Rx, TX: s.Tx, RXLocal: s.RxLocal, TXLocal: s.TxLocal}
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
