package main

import (
	"os"
	"testing"
	"time"

	"github.com/brennerm/ci-profiler/internal/github"
	"github.com/brennerm/ci-profiler/internal/model"
)

func TestSaveKeepsUnknownJobsApart(t *testing.T) {
	out, at := t.TempDir(), time.Now().UTC().Truncate(time.Millisecond)
	for i := range 2 {
		rec := &model.Recording{StartedAt: at.Add(time.Duration(i) * time.Microsecond)}
		if _, err := save(t.Context(), &github.Client{}, out, rec); err != nil {
			t.Fatal(err)
		}
	}
	if dirs, _ := os.ReadDir(out); len(dirs) != 2 {
		t.Errorf("got %d reports, want 2", len(dirs))
	}
}
