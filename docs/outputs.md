# Outputs

A finished profile only goes where you configure it. Outputs don't depend on each other: use one or several, and if one fails, the others still work. Without any, the agent doesn't record. The service and the DaemonSet then keep running, with a warning in their log.

| Output | GitHub Action | GitLab service container | Service and DaemonSet |
|---|---|---|---|
| Job summary | `summary`, on by default | – | – |
| [HTML report](#html-report) | `html: true` | `html`, on by default | with the files |
| Artifact with the full report | `artifact: true` | `artifact`, on by default | – |
| Files, one directory per job | – | – | `CI_PROFILER_OUT=/var/lib/ci-profiler` |
| [OpenTelemetry](#opentelemetry) | `otlp-endpoint` | `otlp-endpoint` or `OTEL_EXPORTER_OTLP_ENDPOINT` | `OTEL_EXPORTER_OTLP_ENDPOINT` |

The systemd service reads these variables from `/etc/ci-profiler/env`, one `NAME=value` per line. For the DaemonSet, they are in `env` in the [Helm chart's values](kubernetes.md), or without Helm in the ConfigMap `ci-profiler`.

## HTML report

The timeline and all tables as one web page, in light or dark mode. It loads nothing from the internet, so it also works as a download.

- **GitLab service container:** in the job's artifacts as `ci-profile/summary.html`, with the link "CI profile" on the job's page, under "External links". GitLab.com first shows a notice that you are leaving GitLab. GitLab only opens it in the browser if the server has [GitLab Pages](https://docs.gitlab.com/ci/jobs/job_artifacts/) turned on, as on GitLab.com. For private and internal projects, it also needs Pages access control. The project doesn't need a Pages site. Without that, the link leads to the download.
- **GitHub Action:** the artifact `ci-profile-<job id>.html`, not zipped.
- **Service and DaemonSet:** `summary.html` in each job's directory.

## Files

Each job gets a directory with `report.json`, `summary.md` and `summary.html`. They are deleted after 30 days, and the oldest ones earlier if all together need more than 5 GB. `CI_PROFILER_KEEP_DAYS` and `CI_PROFILER_KEEP_MB` change that, with `0` for no limit. Directories with other files in them are never deleted.

The service can only write to `/var/lib/ci-profiler`. For another place, change `StateDirectory` too.

## OpenTelemetry

The agent can send each finished job to an OpenTelemetry backend or Collector: a trace of its steps and processes, and metrics of what they used. If sending fails, the job carries on, and the log says why.

In the GitHub Action, set the endpoint, and the backend's token if it needs one. The runner must be able to reach it:

```yaml
  - uses: brennerm/ci-profiler@<version>
    with:
      otlp-endpoint: https://collector.example.com:4318
      otlp-headers: ${{ secrets.OTLP_HEADERS }} # such as Authorization=Bearer%20TOKEN
```

The [GitLab service container](gitlab-com.md) has the same inputs. Put the token in a masked CI/CD variable:

```yaml
include:
  - remote: https://raw.githubusercontent.com/brennerm/ci-profiler/<version>/gitlab/ci-profiler.yml
    inputs:
      otlp-endpoint: https://collector.example.com:4318
      otlp-headers: $OTLP_HEADERS # such as Authorization=Bearer%20TOKEN
```

The systemd service and the DaemonSet use OpenTelemetry's standard variables. So does the GitLab service container if no input has an endpoint:

| Variable | Input | |
|---|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `otlp-endpoint` | base URL: `/v1/traces` and `/v1/metrics` are added |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | `otlp-traces-endpoint` | full URL for traces |
| `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` | `otlp-metrics-endpoint` | full URL for metrics |
| `OTEL_EXPORTER_OTLP_HEADERS` | `otlp-headers` | `key=value,key2=value2`, percent-encoded |

If only the traces or only the metrics endpoint is set, only those are sent. For separate headers, there are also `OTEL_EXPORTER_OTLP_TRACES_HEADERS` and `OTEL_EXPORTER_OTLP_METRICS_HEADERS`.

- **systemd:** put them in `/etc/ci-profiler/env`, and make it readable only by root. Then restart the service.
- **GitLab service container:** GitLab only passes on `variables` from `.gitlab-ci.yml`, not those from the project's settings. For these, use the inputs, such as `otlp-endpoint: $OTEL_EXPORTER_OTLP_ENDPOINT`. On your own runners, that needs GitLab Runner 19.3 or later.
- **Kubernetes:** set `OTEL_EXPORTER_OTLP_ENDPOINT` as above, and add `otlp-headers` to the secret `ci-profiler`, next to the optional `token`. The endpoint can also be in the secret, as `otlp-endpoint`. Then [restart the DaemonSet](kubernetes.md).

The agent retries for up to a minute, or 20 seconds if it has to stop. After that, the profile is lost unless another output has the report: then run `agent export -in report.json` with these variables. Trace IDs and timestamps stay the same.

<details><summary>Screenshots: the same job as the README's timeline, in Grafana</summary>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="grafana-trace-dark.png">
  <img src="grafana-trace-light.png" alt="Trace of a job's steps and processes in Grafana">
</picture>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="grafana-metrics-dark.png">
  <img src="grafana-metrics-light.png" alt="Grafana graphs of a job's CPU use, download rate, threads waiting for a CPU and for disk, disk reads and writes, and memory, by step">
</picture>

The dashboard is [`viz/grafana/job.json`](../viz/grafana/job.json), with Tempo and Prometheus as data sources.

</details>

- Only protobuf over HTTP is supported, usually on port 4318. For a backend that only takes gRPC, put a Collector in between.
- Jobs are sent when they end, so timestamps are as old as the job is long. Prometheus needs `out_of_order_time_window` for that, as in [`viz/prometheus.yml`](../viz/prometheus.yml).
- Processes shorter than 5 ms are only counted. Several metrics have the job ID as a label, so each job adds new series, which some hosted backends charge for.
