package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/brennerm/ci-profiler/internal/collect"
	"github.com/brennerm/ci-profiler/internal/model"
	"github.com/brennerm/ci-profiler/internal/otlp"
	"github.com/brennerm/ci-profiler/internal/report"
	"github.com/brennerm/ci-profiler/internal/steps"
)

func main() {
	if len(os.Args) < 2 {
		fail(fmt.Errorf("usage: agent record|report|export|daemon|gitlab [flags]"))
	}
	switch os.Args[1] {
	case "record":
		fail(record(os.Args[2:]))
	case "report":
		fail(makeReport(os.Args[2:]))
	case "export":
		fail(export(os.Args[2:]))
	case "gitlab":
		fail(gitlab(os.Args[2:]))
	case "daemon":
		fail(daemon(os.Args[2:]))
	default:
		fail(fmt.Errorf("unknown command %q", os.Args[1]))
	}
}

func fail(err error) {
	if err != nil {
		if _, ok := slog.Default().Handler().(*slog.JSONHandler); ok {
			slog.Error(err.Error())
		} else {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}

// parse adds the flags for the agent's log, reads all flags, and sets up the log.
func parse(fs *flag.FlagSet, args []string) error {
	var level slog.Level
	fs.TextVar(&level, "log-level", slog.LevelInfo, "least important messages to log: debug, info, warn or error ($CI_PROFILER_LOG_LEVEL)")
	asJSON := fs.Bool("log-json", false, "log one JSON object per line ($CI_PROFILER_LOG_JSON)")
	if err := fromEnv(fs, map[string]string{"log-level": "CI_PROFILER_LOG_LEVEL", "log-json": "CI_PROFILER_LOG_JSON"}); err != nil {
		return err
	}
	if err := fs.Parse(args); err != nil { // flags win over variables
		return err
	}
	slog.SetLogLoggerLevel(level) // only for text
	if *asJSON {
		slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level})))
	}
	return nil
}

// fromEnv sets flags from environment variables.
func fromEnv(fs *flag.FlagSet, vars map[string]string) error {
	for name, env := range vars {
		if v := os.Getenv(env); v != "" {
			if err := fs.Set(name, v); err != nil {
				return fmt.Errorf("%s is %q: %w", env, v, err)
			}
		}
	}
	return nil
}

func record(args []string) error {
	fs := flag.NewFlagSet("record", flag.ExitOnError)
	out := fs.String("out", "recording.json", "where to write the recording")
	ready := fs.String("ready", "", "file that gets this process's PID once recording has started")
	worker := fs.Int("worker-pid", 0, "PID of the runner's worker (default: find it)")
	interval := fs.Duration("interval", 100*time.Millisecond, "time between samples: shorter gives finer graphs, but larger reports")
	if err := parse(fs, args); err != nil {
		return err
	}
	if err := collect.CheckInterval(*interval); err != nil {
		return err
	}

	if *worker == 0 {
		pid, err := collect.FindWorker("Runner.Worker")
		if err != nil {
			return err
		}
		*worker = pid
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	// The terminal or parent step going away must not end the recording.
	signal.Ignore(syscall.SIGHUP, syscall.SIGPIPE)

	rec, err := collect.Record(ctx, *worker, *interval, func() error {
		if *ready == "" {
			return nil
		}
		return writeFile(*ready, []byte(strconv.Itoa(os.Getpid())))
	})
	if err != nil {
		return err
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return writeFile(*out, b)
}

// exportTimeout covers all requests for one job, with retries.
const exportTimeout = time.Minute

// export sends a finished report to OpenTelemetry backends.
func export(args []string) error {
	fs := flag.NewFlagSet("export", flag.ExitOnError)
	in := fs.String("in", "report.json", "report to send")
	_ = fs.Parse(args)

	b, err := os.ReadFile(*in)
	if err != nil {
		return err
	}
	var rep report.Report
	if err := json.Unmarshal(b, &rep); err != nil {
		return err
	}
	if rep.Recording == nil {
		return fmt.Errorf("%s isn't a report", *in)
	}
	return sendReport(&rep)
}

func sendReport(rep *report.Report) error {
	exporter, err := otlp.FromEnv(os.Getenv)
	if err != nil {
		return err
	}
	if exporter == nil {
		return errors.New("OTEL_EXPORTER_OTLP_ENDPOINT isn't set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), exportTimeout)
	defer cancel()
	return exporter.Export(ctx, rep)
}

// writeFile writes to a new file and renames it, so a reader never sees half.
func writeFile(name string, b []byte) error {
	tmp := name + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, name)
}

func makeReport(args []string) error {
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	in := fs.String("in", "recording.json", "recording to read")
	stepsFile := fs.String("steps", "", "job from GitHub's API (optional)")
	jobID := fs.String("job-id", "", "job ID")
	self := fs.String("self", "", "GITHUB_ACTION of the profiler itself, to leave it out")
	md := fs.String("md", "", "where to write the Markdown summary")
	page := fs.String("html", "", "where to write the summary as a web page")
	out := fs.String("json", "", "where to write the full report")
	send := fs.Bool("send", false, "send the report to OpenTelemetry, as export does, instead of printing the summary")
	_ = fs.Parse(args)

	b, err := os.ReadFile(*in)
	if err != nil {
		return err
	}
	var rec model.Recording
	if err := json.Unmarshal(b, &rec); err != nil {
		return err
	}
	var job *steps.Job
	if *stepsFile != "" {
		b, err := os.ReadFile(*stepsFile)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &job); err != nil {
			return err
		}
	}
	rep := report.Build(&rec, job, *jobID, *self)
	rep.Run = report.RunFromEnv(os.Getenv)
	if *out != "" {
		b, err := json.Marshal(rep)
		if err != nil {
			return err
		}
		if err := writeFile(*out, b); err != nil {
			return err
		}
	}
	if *page != "" {
		b, err := rep.HTML()
		if err != nil {
			return err
		}
		if err := writeFile(*page, b); err != nil {
			return err
		}
	}
	if *md != "" {
		if err := writeFile(*md, []byte(rep.Markdown())); err != nil {
			return err
		}
	} else if !*send {
		fmt.Print(rep.Markdown())
	}
	if *send {
		return sendReport(rep)
	}
	return nil
}
