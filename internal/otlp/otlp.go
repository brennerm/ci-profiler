// Package otlp sends reports to OpenTelemetry backends, as OTLP's protobuf over HTTP.
package otlp

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/brennerm/ci-profiler/internal/report"
)

const (
	maxItems = 5000 // spans or points per request: backends limit its size
	tries    = 4
	maxWait  = 30 * time.Second
)

type target struct {
	url     string
	headers http.Header
}

type Exporter struct {
	traces, metrics *target // nil: not sent
	client          http.Client
	wait            time.Duration // before the first retry, then twice as long each time
}

// FromEnv reads OpenTelemetry's standard variables. Without an endpoint, it returns nil.
func FromEnv(env func(string) string) (*Exporter, error) {
	e := &Exporter{wait: time.Second, client: http.Client{
		Timeout: 10 * time.Second,
		// Following one could take the headers, and the token in them, to another host.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	var err error
	if e.traces, err = targetFromEnv(env, "TRACES", "/v1/traces"); err != nil {
		return nil, err
	}
	if e.metrics, err = targetFromEnv(env, "METRICS", "/v1/metrics"); err != nil {
		return nil, err
	}
	if e.traces == nil && e.metrics == nil {
		return nil, nil
	}
	return e, nil
}

// targetFromEnv never puts values in errors that could be secret.
func targetFromEnv(env func(string) string, signal, path string) (*target, error) {
	get := func(name string) (string, string) {
		for _, k := range []string{"OTEL_EXPORTER_OTLP_" + signal + "_" + name, "OTEL_EXPORTER_OTLP_" + name} {
			if v := strings.TrimSpace(env(k)); v != "" {
				return k, v
			}
		}
		return "", ""
	}
	name, endpoint := get("ENDPOINT")
	if endpoint == "" {
		return nil, nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("%s must be a URL that starts with http:// or https://", name)
	}
	if name == "OTEL_EXPORTER_OTLP_ENDPOINT" { // the others are complete already
		u = u.JoinPath(path)
	}
	if name, p := get("PROTOCOL"); p != "" && p != "http/protobuf" {
		return nil, fmt.Errorf("%s is %q, but only http/protobuf is supported", name, p)
	}
	t := &target{u.String(), http.Header{}}
	name, headers := get("HEADERS")
	for h := range strings.SplitSeq(headers, ",") {
		if strings.TrimSpace(h) == "" {
			continue
		}
		k, v, ok := strings.Cut(h, "=")
		k = strings.TrimSpace(k)
		v, err := url.PathUnescape(strings.TrimSpace(v))
		if !ok || k == "" || err != nil {
			return nil, fmt.Errorf("%s must look like key=value,key2=value2, with special characters percent-encoded", name)
		}
		t.headers.Set(k, v)
	}
	return t, nil
}

// String says where reports go, without credentials that may be in the URLs.
func (e *Exporter) String() string {
	var hosts []string
	for _, t := range []*target{e.traces, e.metrics} {
		if t != nil {
			hosts = append(hosts, t.host())
		}
	}
	return strings.Join(slices.Compact(hosts), " and ")
}

func (t *target) host() string {
	u, _ := url.Parse(t.url)
	return u.Host
}

// Export sends a job's trace and metrics. If one fails, it still sends the other.
func (e *Exporter) Export(ctx context.Context, rep *report.Report) error {
	c := convert(rep)
	send := func(what string, t *target, requests func() [][]byte) error {
		if t == nil {
			return nil
		}
		for _, r := range requests() {
			if err := e.send(ctx, t, r); err != nil {
				return fmt.Errorf("sending %s to %s: %w", what, t.host(), err)
			}
		}
		return nil
	}
	return errors.Join(send("traces", e.traces, c.traceRequests), send("metrics", e.metrics, c.metricRequests))
}

func (e *Exporter) send(ctx context.Context, t *target, body []byte) error {
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	_, _ = w.Write(body) // a buffer never fails
	_ = w.Close()
	wait := e.wait
	for try := 1; ; try++ {
		after, err := e.post(ctx, t, z.Bytes())
		if err == nil || after < 0 || try == tries {
			return err
		}
		select {
		case <-time.After(min(max(wait, after), maxWait)):
		case <-ctx.Done():
			return err
		}
		wait *= 2
	}
}

// post also returns how long the server wants us to wait before the next try, or -1 if there is no point.
func (e *Exporter) post(ctx context.Context, t *target, body []byte) (time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", t.url, bytes.NewReader(body))
	if err != nil {
		return -1, err
	}
	req.Header = t.headers.Clone()
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("User-Agent", "ci-profiler")
	res, err := e.client.Do(req)
	if err != nil {
		if u, ok := errors.AsType[*url.Error](err); ok {
			err = u.Err // without the URL, which can have a token in it
		}
		return 0, err
	}
	defer res.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	isProto := strings.HasPrefix(res.Header.Get("Content-Type"), "application/x-protobuf")
	if res.StatusCode/100 == 2 {
		if isProto {
			return -1, rejected(answer)
		}
		return -1, nil
	}
	text := string(answer)
	if isProto { // google.rpc.Status
		_ = fields(answer, func(field int, _ uint64, b []byte) {
			if field == 2 {
				text = string(b)
			}
		})
	}
	err = fmt.Errorf("HTTP %d: %.300q", res.StatusCode, text)
	switch res.StatusCode {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		seconds, _ := strconv.Atoi(res.Header.Get("Retry-After"))
		return time.Duration(max(seconds, 0)) * time.Second, err
	}
	return -1, err
}

// rejected reads the partial_success of an answer: a backend can accept a
// request, but only store some of it.
func rejected(answer []byte) error {
	var n uint64
	var text string
	err := fields(answer, func(field int, _ uint64, b []byte) {
		if field == 1 {
			_ = fields(b, func(field int, v uint64, b []byte) {
				switch field {
				case 1:
					n = v
				case 2:
					text = string(b)
				}
			})
		}
	})
	if err != nil || n == 0 {
		return nil // it did answer with success
	}
	return fmt.Errorf("%d were rejected: %.300q", n, cmp.Or(text, "no reason given"))
}

func (m *message) attrs(field int, attrs []attr) {
	for _, a := range attrs {
		m.sub(field, func(m *message) { // KeyValue
			m.bytes(1, []byte(a.key))
			m.sub(2, func(m *message) { // AnyValue
				switch v := a.value.(type) {
				case string:
					m.bytes(1, []byte(strings.ToValidUTF8(v, "\uFFFD"))) // others are refused
				case bool:
					if v {
						m.uint(2, 1)
					} else {
						m.uint(2, 0)
					}
				case int:
					m.uint(3, uint64(v))
				case uint64:
					m.uint(3, v)
				case float64:
					m.double(4, v)
				default:
					panic(fmt.Sprintf("attribute %s has type %T", a.key, v))
				}
			})
		})
	}
}

// batches splits items over requests. add appends some of group i to a request.
func batches(groups int, size func(i int) int, add func(m *message, i, from, to int)) [][]byte {
	var out [][]byte
	var m message
	n := 0
	for i := range groups {
		for from := 0; from < size(i); {
			to := min(size(i), from+maxItems-n)
			add(&m, i, from, to)
			n += to - from
			from = to
			if n == maxItems {
				out = append(out, m)
				m, n = nil, 0
			}
		}
	}
	if n > 0 {
		out = append(out, m)
	}
	return out
}

func scope(m *message) { m.sub(1, func(m *message) { m.bytes(1, []byte("ci-profiler")) }) }

// traceRequests are ExportTraceServiceRequests.
func (c *converter) traceRequests() [][]byte {
	return batches(len(c.services), func(i int) int { return len(c.services[i].spans) }, func(m *message, i, from, to int) {
		m.sub(1, func(m *message) { // ResourceSpans
			m.sub(1, func(m *message) { m.attrs(1, c.services[i].attrs) }) // Resource
			m.sub(2, func(m *message) {                                    // ScopeSpans
				scope(m)
				for _, s := range c.services[i].spans[from:to] {
					m.sub(2, func(m *message) { // Span
						m.bytes(1, c.trace[:])
						m.bytes(2, s.id)
						if s.parent != nil {
							m.bytes(4, s.parent)
						}
						m.bytes(5, []byte(strings.ToValidUTF8(s.name, "\uFFFD")))
						m.uint(6, 1) // internal
						m.fixed(7, s.start)
						m.fixed(8, s.end)
						m.attrs(9, s.attrs)
						if s.failed {
							m.sub(15, func(m *message) { m.uint(3, 2) }) // Status: error
						}
					})
				}
			})
		})
	})
}

// metricRequests are ExportMetricsServiceRequests.
func (c *converter) metricRequests() [][]byte {
	return batches(len(c.metrics), func(i int) int { return len(c.metrics[i].points) }, func(m *message, i, from, to int) {
		m.sub(1, func(m *message) { // ResourceMetrics
			m.sub(1, func(m *message) { m.attrs(1, []attr{{"service.name", "ci-profiler"}}) })
			m.sub(2, func(m *message) { // ScopeMetrics
				scope(m)
				m.sub(2, func(m *message) { // Metric
					m.bytes(1, []byte(c.metrics[i].name))
					m.sub(5, func(m *message) { // Gauge
						for _, p := range c.metrics[i].points[from:to] {
							m.sub(1, func(m *message) { // NumberDataPoint
								m.fixed(3, p.time)
								m.double(4, p.value)
								m.attrs(7, p.attrs)
							})
						}
					})
				})
			})
		})
	})
}
