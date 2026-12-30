package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/brennerm/ci-profiler/internal/report"
)

// files is a directory with one directory per job.
type files struct {
	dir      string
	full     bool          // report.json and summary.md
	html     bool          // summary.html
	maxAge   time.Duration // 0: no limit
	maxBytes int64         // 0: no limit
	mu       sync.Mutex    // held while writing, so prune never sees half a report
}

func (r *files) String() string { return r.dir }

func (r *files) put(_ context.Context, rep *report.Report) error {
	defer r.prune()
	return r.write(rep)
}

const unfinished = ".new-"

// jobDir matches the names that write gives, so nothing else is ever deleted.
var jobDir = regexp.MustCompile(`^(\d+|unknown-\d{8}-\d{6}\.\d{3}|\.new-\d+)$`)

func (r *files) write(rep *report.Report) error {
	content := map[string][]byte{}
	if r.full {
		b, err := json.Marshal(rep)
		if err != nil {
			return err
		}
		content["report.json"], content["summary.md"] = b, []byte(rep.Markdown())
	}
	if r.html {
		b, err := rep.HTML()
		if err != nil {
			return err
		}
		content["summary.html"] = b
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// Written elsewhere and renamed, so nobody picks up half a report.
	tmp, err := os.MkdirTemp(r.dir, unfinished)
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for name, b := range content {
		if err := writeFile(filepath.Join(tmp, name), b); err != nil {
			return err
		}
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(r.dir, rep.JobID))
}

// prune deletes reports that are too old, and then the oldest ones until the
// rest fits. The size limit never deletes the newest one.
func (r *files) prune() {
	r.mu.Lock()
	defer r.mu.Unlock()
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		slog.Warn("old reports weren't deleted", "err", err)
		return
	}
	type job struct {
		dir   string
		files []string
		time  time.Time
		size  int64
	}
	var jobs []job
	for _, e := range entries {
		if !e.IsDir() || !jobDir.MatchString(e.Name()) {
			continue
		}
		j := job{dir: filepath.Join(r.dir, e.Name())}
		files, err := os.ReadDir(j.dir)
		ours := err == nil
		for _, f := range files {
			info, err := f.Info()
			name := strings.TrimSuffix(f.Name(), ".tmp")
			if err != nil || !info.Mode().IsRegular() || !slices.Contains([]string{"report.json", "summary.md", "summary.html"}, name) {
				ours = false // somebody keeps something here
				break
			}
			j.files = append(j.files, f.Name())
			j.size += info.Size()
			if info.ModTime().After(j.time) {
				j.time = info.ModTime()
			}
		}
		switch {
		case !ours:
		case strings.HasPrefix(e.Name(), unfinished): // from an agent that was killed
			remove(j.dir, j.files)
		case len(j.files) > 0:
			jobs = append(jobs, j)
		}
	}
	slices.SortFunc(jobs, func(a, b job) int { return b.time.Compare(a.time) })
	var size int64
	deleted := 0
	for i, j := range jobs {
		tooOld := r.maxAge > 0 && time.Since(j.time) > r.maxAge
		tooMuch := r.maxBytes > 0 && size+j.size > r.maxBytes && i > 0
		if (tooOld || tooMuch) && remove(j.dir, j.files) {
			deleted++
			continue
		}
		size += j.size
	}
	if deleted > 0 {
		slog.Info("deleted old reports", "count", deleted)
	}
}

// remove never deletes files it wasn't told about: the directory has to be empty.
func remove(dir string, files []string) bool {
	var errs []error
	for _, f := range files {
		if err := os.Remove(filepath.Join(dir, f)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(append(errs, os.Remove(dir))...); err != nil {
		slog.Warn("an old report wasn't deleted", "err", err)
		return false
	}
	return true
}
