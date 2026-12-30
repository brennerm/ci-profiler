# CI profiler

Shows which commands use the time, CPU, memory, disk and network of each step in a CI job, on GitHub Actions and GitLab CI. It records processes with eBPF, so nothing in your steps has to change.

**Status: beta.**

For example, this is the timeline that it generated for a job:

```mermaid
%%{init: {"gantt": {"leftPadding": 155}}}%%
gantt
    dateFormat x
    axisFormat %M:%S
    section Checkout
    Whole step (1.1 s) :done, 65, 1163
    git clone (1.1 s) :69, 1163
    section Install dependencies
    Whole step (16.7 s, ↓ 35.7 MB) :done, 1164, 17835
    npm ci (14.5 s, ↓ 29.0 MB) :1165, 15670
    go mod (2.2 s, ↓ 6.7 MB) :15670, 17834
    section Start database
    Whole step (39.3 s, ↓ 117.2 MB) :done, 17835, 57148
    docker run (39.3 s, ↓ 117.2 MB) :17837, 57147
    Pull postgres 17-alpine (39.0 s, ↓ ≥ 115.3 MB) :17853, 56839
    section Test
    Whole step (8.5 s) :done, 57149, 65672
    go vet (5.7 s) :57151, 62855
    go test (2.4 s) :63312, 65672
    section Build
    Whole step (2.6 s) :done, 65672, 68228
    go build (2.1 s) :66138, 68226
    section Build image
    Whole step (1.7 s) :done, 68229, 69930
    docker build (1.7 s) :68230, 69930
    section Upload binary
    Whole step (3.0 s, ↑ 12.6 MB) :done, 69931, 72959
    curl (3.0 s, ↑ 12.6 MB) :69933, 72959
```

Here's the same pipeline shown in a Grafana dashboard

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/grafana-trace-dark.png">
  <img src="docs/grafana-trace-light.png" alt="Trace of a job's steps and processes in Grafana">
</picture>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/grafana-metrics-dark.png">
  <img src="docs/grafana-metrics-light.png" alt="Grafana graphs of a job's CPU use, download rate, threads waiting for a CPU and for disk, disk reads and writes, and memory, by step">
</picture>

## What it collects

The agent runs as root, because loading eBPF requires it. Artifacts of public repositories are public, so the report leaves out raw arguments and environment variables:

- **Commands:** a known tool with its subcommand (`npm ci`), or the program's name, plus the script's file name for interpreters (`node install.js`).
- **Environment of your processes:** only `GITHUB_ACTION`, to match them to steps, or `CI_JOB_ID` on GitLab. Whether there is a `CI_JOB_TOKEN` tells the job's own containers from services; its value isn't kept.
- **Workflow run:** repository, workflow, run ID, attempt, event, branch and commit. On GitLab, the same about the pipeline.
- **Images:** names and tags of pulled images, and their number of layers and size.
- **Network:** host names, ports and byte counts. No URLs or contents.

This data only goes to the [outputs](#outputs) you turn on. By default, that is only the job's own summary.

## Compatibility

| | Managed runner | Self-hosted runner | Kubernetes runner |
|---|---|---|---|
| **GitHub Actions** | ✅ [Action](docs/github-action.md) | ✅ [systemd service](docs/self-hosted.md) | ✅ [Helm chart](docs/kubernetes.md) |
| **GitLab CI** | ✅ [Service container](docs/gitlab-com.md) | ✅ [systemd service](docs/self-hosted.md#gitlab-runner) (Docker executor) | ✅ [Helm chart](docs/kubernetes.md#gitlab-runner-in-kubernetes) |

Each entry links to its setup guide. All of them need root (a privileged container on Kubernetes), because the agent loads eBPF programs into the kernel.

### Supported kernels

The architecture and `uname -r` decide whether the agent runs, not the distribution:

| Linux | Tested with | x86-64 | ARM64 |
|---|---|---|---|
| older than 5.15 | – | no | no |
| 5.15 | Ubuntu 22.04 | **yes** | no |
| 6.1 | Debian 12 | **yes** | no |
| 6.8 | Ubuntu 24.04 | **yes** | **yes** |
| 6.12 | Debian 13 | **yes** | **yes** |
| 7.0 | Ubuntu 26.04 | **yes** | **yes** |

Versions in between should work if the next older one in the table does. ARM64 kernels before about 6.4 can't run some of the agent's eBPF programs, so it doesn't start there. The kernel also needs type information in `/sys/kernel/btf/vmlinux`, which these distributions include.

## Outputs

A finished profile only goes where you configure it. You can use one or several of these:

- **Job summary:** the timeline, and tables in a collapsed section, on the page of the GitHub Actions run. On by default in the GitHub Action, and only available there.
- **[HTML report](docs/outputs.md#html-report):** the timeline and tables as one web page. On by default in the GitLab service container, with a link on the job's page.
- **Artifact:** the full report, attached to the job. For the GitHub Action and the GitLab service container.
- **[Files](docs/outputs.md#files):** one directory per job with the full report, the summary and the HTML report, on the machine or Kubernetes node. For the systemd service and the DaemonSet.
- **[OpenTelemetry](docs/outputs.md#opentelemetry):** a trace and metrics of each job, for Grafana and other backends.

[Outputs](docs/outputs.md) describes how to set them up.

## Limits

Some values are estimates, and some work can't be matched to a step. [Limits](docs/limits.md) has the details.
