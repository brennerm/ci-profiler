package main

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"flag"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/brennerm/ci-profiler/internal/collect"
	"github.com/brennerm/ci-profiler/internal/model"
	"github.com/brennerm/ci-profiler/internal/report"
)

//go:embed gitlab-finish.sh
var finishScript []byte

// gitlab runs as a service container of one GitLab job. The job's containers
// only share the volume with the builds, so everything goes through there: the
// job runs the script "finish", which asks for the report and waits for it.
func gitlab(args []string) error {
	fs := flag.NewFlagSet("gitlab", flag.ExitOnError)
	interval := fs.Duration("interval", 100*time.Millisecond, "time between samples: shorter gives finer graphs, but larger reports")
	_ = fs.Parse(args)
	if err := collect.CheckInterval(*interval); err != nil {
		return err
	}
	builds, id := os.Getenv("CI_BUILDS_DIR"), os.Getenv("CI_JOB_ID")
	if builds == "" || id == "" {
		return errors.New("CI_BUILDS_DIR and CI_JOB_ID must be set, as GitLab does for the services of a job")
	}
	dir := filepath.Join(builds, ".ci-profiler")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o777); err != nil { // the job may run as any user
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	rec, err := collect.GitLabJob(ctx, *interval, os.Getenv, func() error {
		if err := writeFile(filepath.Join(dir, "finish"), finishScript); err != nil {
			return err
		}
		// GitLab Runner starts the job once it can connect.
		l, err := net.Listen("tcp", ":7071")
		if err != nil {
			return err
		}
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				c.Close()
			}
		}()
		log.Println("recording job", id)
		go func() {
			asked := filepath.Join(dir, "finish-"+id)
			for {
				if os.Remove(asked) == nil {
					stop()
					return
				}
				time.Sleep(50 * time.Millisecond)
			}
		}()
		return nil
	})
	if err != nil {
		return err
	}
	// Volumes can outlive jobs, so this also deletes reports of earlier ones.
	f := &files{dir: dir, maxAge: 24 * time.Hour}
	return f.put(ctx, buildGitLab(rec))
}

// buildGitLab needs nothing but the recording.
func buildGitLab(rec *model.Recording) *report.Report {
	rep := report.Build(rec, nil, rec.GitLab["CI_JOB_ID"], "")
	rep.Run = report.RunFromGitLab(rec.GitLab)
	rep.JobName = cmp.Or(rec.GitLab["CI_JOB_NAME"], "unknown job")
	return rep
}
