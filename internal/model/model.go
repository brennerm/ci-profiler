// Package model is the raw recording passed from `record` to `report`.
// It never contains raw arguments or environment values.
package model

import "time"

type Stat struct {
	CPU     uint64 `json:"cpu_ns"`
	RunQ    uint64 `json:"runq_ns"`
	IO      uint64 `json:"disk_wait_ns"`
	Sleep   uint64 `json:"sleep_ns"`
	RX      uint64 `json:"rx"`
	TX      uint64 `json:"tx"`
	RXLocal uint64 `json:"rx_local"`
	TXLocal uint64 `json:"tx_local"`
	// Reads that the page cache couldn't answer, and writes even if they were saved later.
	DiskRead    uint64 `json:"disk_read"`
	DiskWritten uint64 `json:"disk_written"`
}

func (s *Stat) Add(o Stat) {
	s.CPU += o.CPU
	s.RunQ += o.RunQ
	s.IO += o.IO
	s.Sleep += o.Sleep
	s.RX += o.RX
	s.TX += o.TX
	s.RXLocal += o.RXLocal
	s.TXLocal += o.TXLocal
	s.DiskRead += o.DiskRead
	s.DiskWritten += o.DiskWritten
}

// Proc times are milliseconds since the recording started. Parent is an index
// into Recording.Procs, or -1.
type Proc struct {
	PID     int     `json:"pid"`
	Parent  int     `json:"parent"`
	Tag     int     `json:"tag"`
	Start   float64 `json:"start_ms"`
	End     float64 `json:"end_ms"`
	Label   string  `json:"label"`
	Tool    bool    `json:"tool,omitempty"` // Label is a recognised tool and subcommand
	Exec    bool    `json:"exec"`           // false: forked without running a program of its own
	Running bool    `json:"running,omitempty"`
	Exit    int     `json:"exit"`
	Stat    Stat    `json:"stat"`
	// Peak memory in bytes, with swap and without files: its own, and at one time together with
	// everything it started. Pages shared after a fork count for each process.
	Mem     uint64 `json:"mem_peak"`
	TreeMem uint64 `json:"tree_mem_peak"`
	OOM     bool   `json:"oom_killed,omitempty"`
}

// Tag is one direct child of the runner's worker, or on GitLab one run of a
// container or a stage in a pod, with everything it started.
type Tag struct {
	ID     int     `json:"id"`
	Action string  `json:"action"` // GITHUB_ACTION, empty if it had none or couldn't be read. On GitLab helper, build or service, in a pod the stage, service or pod
	EnvOK  bool    `json:"env_ok"` // whether the environment could be read
	Root   int     `json:"root"`
	Start  float64 `json:"start_ms"`
	End    float64 `json:"end_ms"`
	Stat   Stat    `json:"stat"`
	Slices []Slice `json:"slices"`
}

// Slice is what a tag did in one sampling interval: CPU, run-queue wait and
// disk wait in microseconds, bytes received from other machines, the bytes
// of memory in use at its end, then bytes read from and written to disk.
type Slice [7]uint64

const SliceMem = 4 // the only one that isn't an amount per interval

// Memory is the whole machine's, including containers. Used is what programs
// can't get: the total without what the kernel calls available.
type Memory struct {
	Total   uint64      `json:"total"`
	Peak    uint64      `json:"peak"`
	SwapIn  uint64      `json:"swap_in,omitempty"`  // bytes read back from swap during the job
	SwapOut uint64      `json:"swap_out,omitempty"` // bytes moved there
	Samples [][2]uint64 `json:"samples"`            // milliseconds since the start, bytes used
}

// Disk is what the whole machine's physical disks did, including for containers.
type Disk struct {
	Read    uint64      `json:"read"`
	Written uint64      `json:"written"`
	Ops     uint64      `json:"ops"`
	Busy    float64     `json:"busy_ms"` // of the busiest disk in each interval
	Samples [][4]uint64 `json:"samples"` // milliseconds since the start, then bytes read, bytes written and operations since the last sample
}

// OOMKill is a process that the kernel killed because memory ran out, on the
// machine or in the process's own cgroup.
type OOMKill struct {
	Time  float64 `json:"ms"`
	Label string  `json:"label"`
	Proc  int     `json:"proc"` // -1: not one of the job's
}

type Conn struct {
	Proc  int     `json:"proc"`
	Host  string  `json:"host"` // name from DNS, or the address
	Port  int     `json:"port"`
	RX    uint64  `json:"rx"`
	TX    uint64  `json:"tx"`
	First float64 `json:"first_ms"`
	Last  float64 `json:"last_ms"`
	// The service of Docker that received the data for Proc, if any.
	Via string `json:"via,omitempty"`
}

// Pull is an image that a step waited for, as Docker reported it to the
// client. Times are milliseconds since the recording started.
type Pull struct {
	Tag   int     `json:"tag"`
	Proc  int     `json:"proc"` // the client, or -1
	Image string  `json:"image"`
	Start float64 `json:"start_ms"`
	End   float64 `json:"end_ms"`
	// When Docker knew the layers it needed, and when it had them all. Unpacking
	// can start before. Both are 0 if there was nothing to download.
	Found      float64 `json:"found_ms,omitempty"`
	Downloaded float64 `json:"downloaded_ms,omitempty"`
	Layers     int     `json:"layers"` // downloaded
	Cached     int     `json:"cached"` // layers that were already there
	// Layers that another pull was downloading at that moment. They only count for that one.
	Shared   int    `json:"shared,omitempty"`
	Size     uint64 `json:"size"`  // of the downloaded layers that Docker gave a size for
	Sized    int    `json:"sized"` // how many that were
	UpToDate bool   `json:"up_to_date,omitempty"`
	Failed   bool   `json:"failed,omitempty"`
	Partial  bool   `json:"partial,omitempty"` // some messages were too long to read
}

type Lost struct {
	Events uint64 `json:"events"`
	Procs  uint64 `json:"procs"`
	Conns  uint64 `json:"conns"`
	Tags   uint64 `json:"tags"`
}

type Recording struct {
	Version int `json:"version"`
	// Daemon: recorded from outside the job. Untagged is then everything else on
	// the machine, and Procs has only the job's own processes.
	Daemon bool `json:"daemon,omitempty"`
	// GitHub has the variables that identify the job, only set by the daemon.
	GitHub    map[string]string `json:"github,omitempty"`
	GitLab    map[string]string `json:"gitlab,omitempty"`
	Kernel    string            `json:"kernel"`
	CPUs      int               `json:"cpus"`
	StartedAt time.Time         `json:"started_at"`
	Duration  float64           `json:"duration_ms"`
	SliceMS   float64           `json:"slice_ms"`
	// Samples were taken this long after the job's start, and every SliceMS from
	// there. A tag starts between two of them, so its first interval is shorter.
	SliceOffset float64 `json:"slice_offset_ms"`
	AgentCPU    uint64  `json:"agent_cpu_ns"`
	Untagged    Stat    `json:"untagged"`
	// Commands of image builds left out because steps built at the same time.
	SharedBuilds uint64 `json:"shared_builds,omitempty"`
	// Bytes Docker downloaded or uploaded while it worked for several steps.
	SharedBytes uint64    `json:"shared_bytes,omitempty"`
	Lost        Lost      `json:"lost"`
	Memory      Memory    `json:"memory"`
	Disk        Disk      `json:"disk"`
	OOMKills    []OOMKill `json:"oom_kills,omitempty"`
	Tags        []Tag     `json:"tags"`
	Procs       []Proc    `json:"procs"`
	Conns       []Conn    `json:"conns"`
	Pulls       []Pull    `json:"pulls,omitempty"`
}
