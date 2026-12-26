# Built from bin/, see "make agent-image".
FROM alpine:3.23
ARG TARGETARCH
COPY agent-linux-$TARGETARCH /usr/local/bin/ci-profiler
# The port of "ci-profiler gitlab". GitLab Runner waits for the ports of services.
EXPOSE 7071
ENTRYPOINT ["ci-profiler"]
