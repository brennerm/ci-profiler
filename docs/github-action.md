# GitHub Action

```mermaid
flowchart LR
    subgraph vm["GitHub-hosted VM"]
        main["Profiler step"] -->|"starts with sudo"| agent["Agent"]
        steps["Your steps"] -.->|"eBPF events"| agent
        agent -->|"recording"| post["Profiler's post step"]
    end
    api["GitHub API"] -->|"step names"| post
    post --> summary["Job summary"]
    post -.->|"if turned on"| artifact["Artifact ci-profile-JOB_ID"]
    post -.->|"if turned on"| otel["OpenTelemetry backend"]
```

Add it as the first step of a job:

```yaml
permissions:
  contents: read
  actions: read # only needed in private repositories, for step names
steps:
  - uses: brennerm/ci-profiler@<version>
  - uses: actions/checkout@v7
  - run: npm ci
```

Take the version from the [releases](https://github.com/brennerm/ci-profiler/releases), such as `v1.0.0-beta.1`. To use an agent you built yourself, pass its path as `agent-path`.

The job summary then shows warnings, such as about processes killed for lack of memory, and a timeline of steps, commands and image pulls with their download and upload sizes and failures. A collapsed section below it has time and peak memory per step, the longest commands, downloads by command and host, and image pulls, both with their speed. With `artifact: true`, the full data is also uploaded as the artifact `ci-profile-<job id>`, and with `html: true`, the summary as a web page. There are [other outputs](outputs.md) too. If the profiler fails, it prints a warning and your job carries on.

Values are sampled every 100 ms. Totals don't depend on that, but for finer graphs of short steps you can set `sample-interval` between `10ms` and `10s`:

```yaml
  - uses: brennerm/ci-profiler@<version>
    with: { sample-interval: 20ms }
```

During a parallel compile on a 16-core machine, the agent used about 2% of one core at 100 ms and 11% at 10 ms. Longer intervals than 100 ms saved little.

- Linux VMs only (x86-64 and ARM64): GitHub-hosted `ubuntu-*`, but not `ubuntu-slim`, and not jobs with `container:`.
- Nothing before the profiler's own step is recorded.

## Containers

Work in containers counts for the step that started them: `docker run`, `docker exec`, Compose, Docker actions and the `RUN` lines of image builds. The profiler follows the IDs that Docker hands out, and leaves out what it can't match with certainty.

Image pulls by a Docker service on the same machine are listed with the step that waited for them: how long it took to find, download and unpack the layers, how many were already there, and how much was downloaded. The cache was cold if no layer was there yet, partial if some were, and warm if all were. If several pulls wait for the same layer at once, it only counts for the first. Base images of builds only count as downloads.
