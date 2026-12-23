package collect

import (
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
}
