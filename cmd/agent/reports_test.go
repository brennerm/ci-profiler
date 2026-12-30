package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/brennerm/ci-profiler/internal/model"
	"github.com/brennerm/ci-profiler/internal/report"
)

const day = 24 * time.Hour

// put creates a directory with files of 500 bytes each.
func put(t *testing.T, dir, name string, days int, files ...string) {
	t.Helper()
	d := filepath.Join(dir, name)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-time.Duration(days)*day - time.Minute)
	for _, f := range files {
		f = filepath.Join(d, f)
		if err := os.WriteFile(f, make([]byte, 500), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(f, when, when); err != nil {
			t.Fatal(err)
		}
	}
}

func names(t *testing.T, dir string) (res []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		res = append(res, e.Name())
	}
	return res
}

func TestPrune(t *testing.T) {
	for name, c := range map[string]struct {
		maxAge   time.Duration
		maxBytes int64
		want     []string
	}{
		"no limits":              {0, 0, []string{"1", "2", "3", "4"}},
		"age":                    {10 * day, 0, []string{"1", "2"}},
		"size":                   {0, 3000, []string{"1", "2", "3"}},
		"both":                   {10 * day, 1500, []string{"1"}},
		"newest is too large":    {0, 10, []string{"1"}},
		"even the newest is old": {time.Second, 0, nil},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for id, days := range map[string]int{"1": 0, "2": 5, "3": 20, "4": 30} {
				put(t, dir, id, days, "report.json", "summary.md")
			}
			(&files{dir: dir, maxAge: c.maxAge, maxBytes: c.maxBytes}).prune()
			if got := names(t, dir); !slices.Equal(got, c.want) {
				t.Errorf("left %v, want %v", got, c.want)
			}
		})
	}
}

func TestPruneOnlyDeletesReports(t *testing.T) {
	dir, elsewhere := t.TempDir(), t.TempDir()
	put(t, dir, "1", 90, "report.json", "summary.md", "notes.txt")
	put(t, dir, "2", 90) // empty
	put(t, dir, "3/report.json", 90, "x")
	put(t, dir, "backup", 90, "report.json")
	put(t, elsewhere, "4", 90, "report.json")
	if err := os.Symlink(filepath.Join(elsewhere, "4"), filepath.Join(dir, "4")); err != nil {
		t.Fatal(err)
	}
	// These two are the agent's.
	put(t, dir, "unknown-20260101-100000.000", 90, "report.json", "summary.html", "summary.md")
	put(t, dir, ".new-123", 0, "report.json.tmp")

	(&files{dir: dir, maxAge: time.Hour, maxBytes: 1}).prune()
	if got, want := names(t, dir), []string{"1", "2", "3", "4", "backup"}; !slices.Equal(got, want) {
		t.Errorf("left %v, want %v", got, want)
	}
	if got := names(t, filepath.Join(dir, "1")); len(got) != 3 {
		t.Errorf("deleted files beside notes.txt, only %v left", got)
	}
	if got := names(t, filepath.Join(elsewhere, "4")); len(got) != 1 {
		t.Error("followed a link")
	}
}

func TestPut(t *testing.T) {
	for _, c := range []struct {
		full, html bool
		want       []string
	}{{true, true, []string{"report.json", "summary.html", "summary.md"}}, {true, false, []string{"report.json", "summary.md"}}, {false, true, []string{"summary.html"}}} {
		f := &files{dir: t.TempDir(), full: c.full, html: c.html, maxAge: time.Hour, maxBytes: 1}
		if err := f.put(t.Context(), report.Build(&model.Recording{}, nil, "7", "")); err != nil {
			t.Fatal(err)
		}
		if got := names(t, filepath.Join(f.dir, "7")); !slices.Equal(got, c.want) {
			t.Errorf("got %v, want %v", got, c.want)
		}
	}
}
