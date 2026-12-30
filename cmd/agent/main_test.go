package main

import (
	"context"
	"flag"
	"io"
	"log"
	"log/slog"
	"os"
	"testing"
)

func TestLogFlags(t *testing.T) {
	text, flags := slog.Default(), log.Flags()
	for name, c := range map[string]struct {
		level, json string // variables
		args        []string
		want        slog.Level
		wantJSON    bool
		ok          bool
	}{
		"default":     {"", "", nil, slog.LevelInfo, false, true},
		"variables":   {"warn", "true", nil, slog.LevelWarn, true, true},
		"flags":       {"", "", []string{"-log-level", "debug", "-log-json"}, slog.LevelDebug, true, true},
		"flags win":   {"error", "true", []string{"-log-json=false", "-log-level=debug"}, slog.LevelDebug, false, true},
		"wrong level": {"loud", "", nil, 0, false, false},
		"wrong JSON":  {"", "maybe", nil, 0, false, false},
		"wrong flag":  {"", "", []string{"-log-level=loud"}, 0, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() { // slog also redirects log, but doesn't undo that
				slog.SetDefault(text)
				slog.SetLogLoggerLevel(slog.LevelInfo)
				log.SetOutput(os.Stderr)
				log.SetFlags(flags)
			}()
			t.Setenv("CI_PROFILER_LOG_LEVEL", c.level)
			t.Setenv("CI_PROFILER_LOG_JSON", c.json)
			fs := flag.NewFlagSet("", flag.ContinueOnError)
			fs.SetOutput(io.Discard)
			if err := parse(fs, c.args); (err == nil) != c.ok {
				t.Fatalf("error %v", err)
			}
			if !c.ok {
				return
			}
			h, ctx := slog.Default().Handler(), context.Background()
			if !h.Enabled(ctx, c.want) || h.Enabled(ctx, c.want-1) {
				t.Errorf("the level isn't %v", c.want)
			}
			if _, isJSON := h.(*slog.JSONHandler); isJSON != c.wantJSON {
				t.Errorf("JSON: %v", isJSON)
			}
		})
	}
}
