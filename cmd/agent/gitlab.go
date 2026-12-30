package main

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/brennerm/ci-profiler/internal/collect"
	"github.com/brennerm/ci-profiler/internal/model"
	"github.com/brennerm/ci-profiler/internal/otlp"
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
	artifact := fs.Bool("artifact", true, "hand the full report to the job, for its artifacts")
	page := fs.Bool("html", true, "hand the summary to the job as a web page, for its artifacts and a link on the job's page")
	if err := parse(fs, args); err != nil {
		return err
	}
	if err := collect.CheckInterval(*interval); err != nil {
		return err
	}
	builds, id := os.Getenv("CI_BUILDS_DIR"), os.Getenv("CI_JOB_ID")
	if builds == "" || id == "" {
		return errors.New("CI_BUILDS_DIR and CI_JOB_ID must be set, as GitLab does for the services of a job")
	}
	dir := filepath.Join(builds, ".ci-profiler")
	var outs []output
	if *artifact || *page {
		// Volumes can outlive jobs, so this also deletes reports of earlier ones.
		outs = append(outs, &files{dir: dir, full: *artifact, html: *page, maxAge: 24 * time.Hour})
	}
	// For the job's log, because nobody sees this one.
	var messages strings.Builder
	exporter, err := otlp.FromEnv(otlpEnv(os.Getenv))
	switch {
	case err != nil && len(outs) == 0:
		return err
	case err != nil:
		fmt.Fprintln(&messages, "ci-profiler: nothing was sent to OpenTelemetry:", err)
	case exporter != nil:
		outs = append(outs, backend{exporter})
	case len(outs) == 0:
		return errors.New(`no output is on: set "html", "artifact" or "otlp-endpoint"`)
	}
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
		slog.Info("recording", "job", id)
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
	rep := buildGitLab(rec)
	for _, o := range outs {
		if err := o.put(ctx, rep); err != nil {
			fmt.Fprintf(&messages, "ci-profiler: the profile didn't get to %s completely: %v\n", o, err)
		} else if _, ok := o.(backend); ok { // the script says it for the files
			fmt.Fprintf(&messages, "ci-profiler: sent the profile to %s\n", o)
		}
	}
	return writeFile(filepath.Join(dir, "done-"+id), []byte(messages.String()))
}

// otlpEnv takes the template's inputs, or OpenTelemetry's standard variables if no input has an
// endpoint. It never mixes them, because a token for one backend must not get to another.
func otlpEnv(env func(string) string) func(string) string {
	input := func(name string) string { return env(strings.Replace(name, "OTEL_EXPORTER", "CI_PROFILER", 1)) }
	for _, name := range []string{"ENDPOINT", "TRACES_ENDPOINT", "METRICS_ENDPOINT"} {
		if input("OTEL_EXPORTER_OTLP_"+name) != "" {
			return input
		}
	}
	return env
}

// buildGitLab needs nothing but the recording.
func buildGitLab(rec *model.Recording) *report.Report {
	rep := report.Build(rec, nil, rec.GitLab["CI_JOB_ID"], "")
	rep.Run = report.RunFromGitLab(rec.GitLab)
	rep.JobName = cmp.Or(rec.GitLab["CI_JOB_NAME"], "unknown job")
	return rep
}
