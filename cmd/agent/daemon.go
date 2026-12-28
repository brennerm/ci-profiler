package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/brennerm/ci-profiler/internal/collect"
	"github.com/brennerm/ci-profiler/internal/github"
	"github.com/brennerm/ci-profiler/internal/model"
	"github.com/brennerm/ci-profiler/internal/report"
	"github.com/brennerm/ci-profiler/internal/steps"
)

// daemon runs next to self-hosted runners and writes or sends one report per
// job, so workflows don't have to change.
func daemon(args []string) error {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	out := fs.String("out", "", "directory for the reports, one directory per job. Without it, none are written (default: $CI_PROFILER_OUT)")
	keepDays := fs.Uint("keep-days", 30, "delete reports in that directory after this many days, 0: never ($CI_PROFILER_KEEP_DAYS)")
	keepMB := fs.Uint("keep-mb", 5000, "delete the oldest reports there once all together are larger than this, 0: never ($CI_PROFILER_KEEP_MB)")
	api := fs.String("api", "https://api.github.com", "GitHub API to read step names from")
	tokenFile := fs.String("token-file", "", "file with a token that may read Actions, needed for private repositories (default: $GITHUB_TOKEN)")
	ready := fs.String("ready", "", "file that gets this process's PID once it can see jobs, or right away without any output")
	interval := fs.Duration("interval", 100*time.Millisecond, "time between samples: shorter gives finer graphs, but larger reports")
	for name, env := range map[string]string{"out": "CI_PROFILER_OUT", "keep-days": "CI_PROFILER_KEEP_DAYS", "keep-mb": "CI_PROFILER_KEEP_MB"} {
		if v := os.Getenv(env); v != "" {
			if err := fs.Set(name, v); err != nil {
				return fmt.Errorf("%s is %q: %w", env, v, err)
			}
		}
	}
	_ = fs.Parse(args) // flags win over variables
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
	outs, err := outputs(settings{dir: *out, keepDays: *keepDays, keepMB: *keepMB, env: os.Getenv})
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	isReady := func() error {
		if *ready == "" {
			return nil
		}
		return writeFile(*ready, []byte(strconv.Itoa(os.Getpid())))
	}
	if len(outs) == 0 {
		log.Println("warning: no output is configured, so jobs aren't recorded. Set CI_PROFILER_OUT to a directory for reports, or OTEL_EXPORTER_OTLP_ENDPOINT to send them, or both")
		if err := isReady(); err != nil {
			return err
		}
		<-ctx.Done()
		return nil
	}
	log.Println("reports go to", outs)

	var wg sync.WaitGroup
	err = collect.Daemon(ctx, *interval, func() error {
		log.Println("waiting for jobs")
		return isReady()
	}, func(rec *model.Recording) {
		wg.Go(func() {
			rep := build(ctx, client, rec)
			name := "job " + rep.JobID
			if rep.Run != nil {
				name += fmt.Sprintf(" (%s, run %s)", rep.Run.Repository, rep.Run.ID)
			}
			for _, o := range outs {
				if err := o.put(ctx, rep); err != nil {
					log.Printf("%s didn't get to %s completely: %v", name, o, err)
				} else {
					log.Printf("%s is in %s", name, o)
				}
			}
		})
	})
	wg.Wait()
	return err
}

// build asks GitHub for the names of the job and its steps, but works without
// them too. For GitLab, everything is in the recording.
func build(ctx context.Context, client *github.Client, rec *model.Recording) *report.Report {
	if rec.GitLab != nil {
		return buildGitLab(rec)
	}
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
	return rep
}
