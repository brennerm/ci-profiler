package main

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/brennerm/ci-profiler/internal/collect"
	"github.com/brennerm/ci-profiler/internal/github"
	"github.com/brennerm/ci-profiler/internal/model"
	"github.com/brennerm/ci-profiler/internal/otlp"
	"github.com/brennerm/ci-profiler/internal/report"
	"github.com/brennerm/ci-profiler/internal/steps"
)

// daemon runs next to self-hosted runners and writes one report per job, so
// workflows don't have to change.
func daemon(args []string) error {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	out := fs.String("out", "/var/lib/ci-profiler", "directory for the reports, one directory per job")
	api := fs.String("api", "https://api.github.com", "GitHub API to read step names from")
	tokenFile := fs.String("token-file", "", "file with a token that may read Actions, needed for private repositories (default: $GITHUB_TOKEN)")
	ready := fs.String("ready", "", "file that gets this process's PID once it can see jobs")
	interval := fs.Duration("interval", 100*time.Millisecond, "time between samples: shorter gives finer graphs, but larger reports")
	_ = fs.Parse(args)
	if err := collect.CheckInterval(*interval); err != nil {
		return err
	}

	client := &github.Client{API: *api, Token: strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))}
	if *tokenFile != "" {
		b, err := os.ReadFile(*tokenFile)
		if err != nil {
			return err
		}
		client.Token = strings.TrimSpace(string(b))
	}
	// From the daemon's own environment, never from a job's.
	exporter, err := otlp.FromEnv(os.Getenv)
	if err != nil {
		return err
	}
	if exporter != nil {
		log.Println("reports are also sent to", exporter)
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	var wg sync.WaitGroup
	err = collect.Daemon(ctx, *interval, func() error {
		log.Println("waiting for jobs")
		if *ready == "" {
			return nil
		}
		return writeFile(*ready, []byte(strconv.Itoa(os.Getpid())))
	}, func(rec *model.Recording) {
		wg.Go(func() {
			dir, rep, err := save(ctx, client, *out, rec)
			if err != nil {
				log.Println("job lost:", err)
				return
			}
			log.Printf("wrote %s (%s, run %s)", dir, rec.GitHub["GITHUB_REPOSITORY"], rec.GitHub["GITHUB_RUN_ID"])
			if exporter == nil {
				return
			}
			ctx, cancel := context.WithTimeout(ctx, exportTimeout)
			defer cancel()
			if err := exporter.Export(ctx, rep); err != nil {
				log.Printf("%s wasn't sent completely: %v", dir, err)
			}
		})
	})
	wg.Wait()
	return err
}

func save(ctx context.Context, client *github.Client, out string, rec *model.Recording) (string, *report.Report, error) {
	id := "unknown-" + rec.StartedAt.Format("20060102-150405.000")
	var job *steps.Job
	if rec.GitHub != nil {
		found, err := client.FindJob(ctx, rec.GitHub, rec.StartedAt)
		if err != nil {
			log.Println("steps are shown by ID, because their names couldn't be read:", err)
		} else {
			job, id = found, fmt.Sprint(found.ID)
		}
	}
	rep := report.Build(rec, job, id, "")
	rep.Run = report.RunFromEnv(func(k string) string { return rec.GitHub[k] })
	if job == nil {
		rep.JobName = cmp.Or(rec.GitHub["GITHUB_JOB"], "unknown job")
	}

	// Written elsewhere and renamed, so nobody picks up half a report.
	tmp, err := os.MkdirTemp(out, ".new-")
	if err != nil {
		return "", nil, err
	}
	defer os.RemoveAll(tmp)
	b, err := json.Marshal(rep)
	if err != nil {
		return "", nil, err
	}
	if err := writeFile(filepath.Join(tmp, "report.json"), b); err != nil {
		return "", nil, err
	}
	if err := writeFile(filepath.Join(tmp, "summary.md"), []byte(rep.Markdown())); err != nil {
		return "", nil, err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return "", nil, err
	}
	dir := filepath.Join(out, id)
	return dir, rep, os.Rename(tmp, dir)
}
