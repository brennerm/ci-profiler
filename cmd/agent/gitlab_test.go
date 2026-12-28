package main

import "testing"

func TestOTLPEnv(t *testing.T) {
	const endpoint, headers = "OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_HEADERS"
	for name, c := range map[string]struct {
		env               map[string]string
		endpoint, headers string
	}{
		"standard variables": {map[string]string{endpoint: "http://a", headers: "k=a", "CI_PROFILER_OTLP_ENDPOINT": ""}, "http://a", "k=a"},
		"inputs win":         {map[string]string{endpoint: "http://a", "CI_PROFILER_OTLP_ENDPOINT": "http://b", "CI_PROFILER_OTLP_HEADERS": "k=b"}, "http://b", "k=b"},
		"never mixed":        {map[string]string{endpoint: "http://a", headers: "k=a", "CI_PROFILER_OTLP_TRACES_ENDPOINT": "http://b"}, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			env := otlpEnv(func(k string) string { return c.env[k] })
			if env(endpoint) != c.endpoint || env(headers) != c.headers {
				t.Errorf("got %q and %q, want %q and %q", env(endpoint), env(headers), c.endpoint, c.headers)
			}
		})
	}
}
