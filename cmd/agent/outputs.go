package main

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/brennerm/ci-profiler/internal/otlp"
	"github.com/brennerm/ci-profiler/internal/report"
)

// output is one place where the daemon puts finished reports. Each has its own
// settings, is off without them, and doesn't depend on the others.
type output interface {
	String() string
	put(ctx context.Context, rep *report.Report) error
}

type settings struct {
	dir              string
	keepDays, keepMB uint
	env              func(string) string // for OpenTelemetry's standard variables
}

func outputs(s settings) ([]output, error) {
	var res []output
	exporter, err := otlp.FromEnv(s.env)
	if err != nil {
		return nil, err
	}
	if s.dir != "" {
		if err := os.MkdirAll(s.dir, 0o755); err != nil {
			return nil, err
		}
		f := &files{dir: s.dir, maxAge: time.Duration(s.keepDays) * 24 * time.Hour, maxBytes: int64(s.keepMB) * 1e6}
		f.prune()
		res = append(res, f)
	}
	if exporter != nil {
		res = append(res, backend{exporter})
	}
	if len(res) == 0 {
		return nil, errors.New("no output is configured: set CI_PROFILER_OUT to a directory for reports, or OTEL_EXPORTER_OTLP_ENDPOINT to send them, or both")
	}
	return res, nil
}

// backend is an OpenTelemetry one.
type backend struct{ *otlp.Exporter }

// stopTimeout is how long sending may go on once the daemon has to stop.
// Kubernetes kills it after 30 seconds.
const stopTimeout = 20 * time.Second

// put doesn't end with ctx right away, because there may be no other copy of the report.
func (b backend) put(ctx context.Context, rep *report.Report) error {
	sending, cancel := context.WithTimeout(context.WithoutCancel(ctx), exportTimeout)
	defer cancel()
	defer context.AfterFunc(ctx, func() {
		select {
		case <-time.After(stopTimeout):
			cancel()
		case <-sending.Done():
		}
	})()
	return b.Export(sending, rep)
}
