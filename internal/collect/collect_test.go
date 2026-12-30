package collect

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/brennerm/ci-profiler/internal/model"
)

func TestAdd(t *testing.T) {
	var s tagState
	s.add(1, model.Slice{10, 0, 0, 0, 500})
	s.add(1, model.Slice{5, 0, 0, 0, 400}) // early: joins the last one
	s.add(4, model.Slice{8, 0, 0, 3, 600}) // two samples were missed
	want := []model.Slice{{15, 0, 0, 0, 500}, {2, 0, 0, 1, 600}, {3, 0, 0, 1, 600}, {3, 0, 0, 1, 600}}
	if len(s.Slices) != len(want) {
		t.Fatalf("got %v", s.Slices)
	}
	for i := range want {
		if s.Slices[i] != want[i] {
			t.Errorf("%d: got %v, want %v", i, s.Slices[i], want[i])
		}
	}
}

func TestCheckInterval(t *testing.T) {
	for d, ok := range map[time.Duration]bool{10 * time.Millisecond: true, 10 * time.Second: true, 0: false, 9 * time.Millisecond: false, time.Minute: false, 10500 * time.Microsecond: false} {
		if (CheckInterval(d) == nil) != ok {
			t.Errorf("%s: want ok=%v", d, ok)
		}
	}
}

func TestTicks(t *testing.T) {
	r := &recorder{slice: 10 * time.Millisecond, begin: 5e6}
	for ts, want := range map[uint64]int{4e6: -1, 5e6: 0, 14.9e6: 0, 15e6: 1, 24e6: 1, 25.1e6: 2} {
		if got := r.ticks(ts); got != want {
			t.Errorf("%d: got %d, want %d", ts, got, want)
		}
	}
	for ts, want := range map[uint64]float64{4e6: 1, 5e6: 0, 7e6: 8, 15e6: 0, 32.5e6: 2.5} {
		if got := r.offset(ts); got != want {
			t.Errorf("offset %d: got %v, want %v", ts, got, want)
		}
	}
}

// decode must agree with encoding/binary, which has no use for the layout in memory.
func TestDecode(t *testing.T) {
	testDecode[bpfEvFork](t)
	testDecode[bpfEvExec](t)
	testDecode[bpfEvExit](t)
	testDecode[bpfEvDns](t)
	testDecode[bpfEvOom](t)
	testDecode[bpfEvPull](t)
	testDecode[bpfMem](t)
	testDecode[bpfCpuCur](t)
}

func testDecode[T any](t *testing.T) {
	var got, want T
	b := make([]byte, binary.Size(want)+8) // records in the queue may be padded
	for i := range b {
		b[i] = byte(i*7 + 1)
	}
	if err := binary.Read(bytes.NewReader(b), binary.LittleEndian, &want); err != nil {
		t.Fatal(err)
	}
	if !decode(b, &got) || !reflect.DeepEqual(got, want) {
		t.Errorf("%T: got %+v, want %+v", got, got, want)
	}
	if decode(b[:binary.Size(want)-1], &got) {
		t.Errorf("%T: accepted a record that is too short", got)
	}
}

func TestDiskStats(t *testing.T) {
	const stats = `   7       0 loop0 11 0 28 0 0 0 0 0 0 1 0 0 0 0 0 0 0
 259       0 nvme0n1 100 5 2000 30 40 6 800 50 0 70 80 0 0 0 0 9 10
 259       1 nvme0n1p1 90 5 1900 30 40 6 800 50 0 70 80 0 0 0 0 0 0
   8       0 sda 1 2 3
`
	got := diskStats([]byte(stats), func(dev string) bool { return dev == "nvme0n1" || dev == "sda" })
	want := map[string]diskStat{"nvme0n1": {read: 2000 * 512, written: 800 * 512, ops: 140, busyMS: 70}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestMachineMemory(t *testing.T) {
	total, avail := machineMemory([]byte("MemTotal:       65536 kB\nMemFree:         1024 kB\nMemAvailable:   32768 kB\nBuffers: 1 kB\n"))
	if total != 64<<20 || avail != 32<<20 {
		t.Errorf("got %d and %d", total, avail)
	}
	if total, avail = machineMemory([]byte("MemTotal: 65536 kB\n")); total != 0 || avail != 0 {
		t.Errorf("without MemAvailable: got %d and %d", total, avail)
	}
}

func TestSwapped(t *testing.T) {
	page := uint64(os.Getpagesize())
	if got := swapped([]byte("pgpgin 5\npswpin 2\npswpout 3\npswpout_zero 9\n")); got != [2]uint64{2 * page, 3 * page} {
		t.Errorf("got %d", got)
	}
}

func TestProcFile(t *testing.T) {
	name := filepath.Join(t.TempDir(), "f")
	p := procFile{name: name}
	defer p.close()
	if b := p.read(); b != nil {
		t.Errorf("missing file: got %q", b)
	}
	// Its contents change in place, and may outgrow the buffer.
	for _, want := range []string{"one", strings.Repeat("x", 8<<10), strings.Repeat("long", 10_000), "short"} {
		if err := os.WriteFile(name, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := string(p.read()); got != want {
			t.Errorf("got %d bytes, want %d", len(got), len(want))
		}
	}
	real := procFile{name: "/proc/meminfo"}
	defer real.close()
	for range 2 {
		if total, avail := machineMemory(real.read()); total == 0 || avail == 0 || avail > total {
			t.Errorf("meminfo: got %d and %d", total, avail)
		}
	}
}

// A program that replaces itself while its variables are read must not look like one with fewer of them.
func TestJobEnvDuringExec(t *testing.T) {
	const again = `[ "$1" = 0 ] || exec sh -c "$0" "$0" $(($1 - 1))`
	cmd := exec.Command("sh", "-c", again, again, "1000")
	cmd.Env = []string{"FIRST=1"}
	for i := range 100 {
		cmd.Env = append(cmd.Env, fmt.Sprintf("FILLER%d=%s", i, strings.Repeat("x", 1000)))
	}
	cmd.Env = append(cmd.Env, "LAST=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for complete, partial := 0, 0; ; {
		select {
		case err := <-done:
			if err != nil || complete == 0 || partial > 0 {
				t.Errorf("%d complete, %d partial, %v", complete, partial, err)
			}
			return
		default:
		}
		// The shell passes them on in another order, so either one can be missing.
		if env, ok := jobEnv(cmd.Process.Pid, []string{"FIRST", "LAST"}); ok {
			if len(env) == 2 {
				complete++
			} else {
				partial++
			}
		}
	}
}
