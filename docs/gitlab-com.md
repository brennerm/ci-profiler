# GitLab.com

On GitLab.com's hosted Linux runners, the agent runs as a [service](https://docs.gitlab.com/ci/services/) next to the job. It sees the whole job from the start, including the checkout:

```yaml
include:
  - remote: https://raw.githubusercontent.com/brennerm/ci-profiler/<version>/gitlab/ci-profiler.yml

build:
  extends: .ci-profiler
  script:
    - npm ci
```

The job's page then has a link to the [HTML report](outputs.md#html-report), "CI profile" under "External links". It is in the job's artifacts, in `ci-profile/`, next to the full data. To send it to [OpenTelemetry](outputs.md#opentelemetry) as well, set the same inputs as in the GitHub Action:

```yaml
include:
  - remote: https://raw.githubusercontent.com/brennerm/ci-profiler/<version>/gitlab/ci-profiler.yml
    inputs:
      otlp-endpoint: https://collector.example.com:4318
      otlp-headers: $OTLP_HEADERS # a masked CI/CD variable, such as Authorization=Bearer%20TOKEN
      html: false # these two if you only want OpenTelemetry
      artifact: false
```

`OTEL_EXPORTER_OTLP_*` variables of the job work too. If sending fails, the job's log says why. That can take 20 seconds.

- If a job has its own `services`, `after_script` or `artifacts: paths`, they replace those of [the template](../gitlab/ci-profiler.yml). Copy its lines there, with the service first and `finish` last, and with values instead of `$[[ inputs… ]]`.
- Later stages, such as the upload of artifacts, aren't in the report, because it is one of them.
- There is no report if the job runs into its timeout, because GitLab then skips `after_script`.
- It also works on your own runners with the Docker executor and `privileged = true`. Memory needs Linux 6.7 or later there.
- If the agent can't start, for example without `privileged`, the job still runs, but GitLab first waits for it, for up to 30 seconds.
- With Docker-in-Docker, everything it runs counts for its service container, not for `step_script`.
