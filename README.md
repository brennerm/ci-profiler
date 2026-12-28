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
    Whole step (1.2 s) :done, 58, 1300
    git clone (1.2 s) :58, 1300
    section Install dependencies
    Whole step (14.1 s, 29.0 MB) :done, 1301, 15373
    npm ci (14.1 s, 29.0 MB) :1301, 15373
    section Start database
    Whole step (35.0 s, 117.2 MB) :done, 15374, 50399
    docker run (35.0 s, 117.2 MB) :15374, 50399
    Pull postgres 17-alpine (34.7 s) :active, 15397, 50081
    section Test
    Whole step (8.9 s, 6.7 MB) :done, 50401, 59257
    go test (8.9 s, 6.7 MB) :50401, 59257
    section Build
    Whole step (2.5 s) :done, 59259, 61746
    go build (2.5 s) :59259, 61746
    section Build image
    Whole step (1.9 s) :done, 61746, 63659
    docker build (1.9 s) :61746, 63659
```

Here's the same pipeline shown in a Grafana dashboard

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/grafana-dark.png">
  <img src="docs/grafana-light.png" alt="Grafana dashboard with the trace of a job's steps and processes, above graphs of its CPU use and download rate">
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
| **GitHub Actions** | ✅ [Action](docs/github-action.md) | ✅ [systemd service](docs/self-hosted.md) | ✅ [DaemonSet](docs/kubernetes.md) |
| **GitLab CI** | ✅ [Service container](docs/gitlab-com.md) | ✅ [systemd service](docs/self-hosted.md#gitlab-runner) (Docker executor) | ✅ [DaemonSet](docs/kubernetes.md#gitlab-runner-in-kubernetes) |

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

- **Job summary:** tables and the timeline on the page of the GitHub Actions run. On by default in the GitHub Action, and only available there.
- **Artifact:** the full report, attached to the job. For the GitHub Action and the GitLab service container.
- **[Files](docs/outputs.md#files):** one directory per job with the full report and the summary, on the machine or Kubernetes node. For the systemd service and the DaemonSet.
- **[OpenTelemetry](docs/outputs.md#opentelemetry):** a trace and metrics of each job, for Grafana and other backends. For everything except the GitLab service container.

[Outputs](docs/outputs.md) describes how to set them up.

## Limits

Some values are estimates, and some work can't be matched to a step. [Limits](docs/limits.md) has the details.
