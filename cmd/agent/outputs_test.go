package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOutputs(t *testing.T) {
	const endpoint = "http://backend:4318"
	for name, c := range map[string]struct {
		files    bool
		endpoint string
		want     []string // nil: an error
	}{
		"none":  {false, "", []string{}},
		"files": {true, "", []string{"DIR"}},
		"otel":  {false, endpoint, []string{"backend:4318"}},
		"both":  {true, endpoint, []string{"DIR", "backend:4318"}},
		"wrong": {true, "backend", nil},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "reports")
			s := settings{env: func(k string) string {
				if k == "OTEL_EXPORTER_OTLP_ENDPOINT" {
					return c.endpoint
				}
				return ""
			}}
			if c.files {
				s.dir = dir
			}
			got, err := outputs(s)
			if (err != nil) != (c.want == nil) || len(got) != len(c.want) {
				t.Fatalf("got %v and error %v, want %v", got, err, c.want)
			}
			for i, w := range c.want {
				if w == "DIR" {
					w = dir
				}
				if got[i].String() != w {
					t.Errorf("got %v, want %v", got[i], w)
				}
			}
			if _, err := os.Stat(dir); (err == nil) != (c.files && c.want != nil) {
				t.Errorf("directory: %v", err)
			}
		})
	}
}
