# Built from bin/, see "make agent-image".
FROM alpine:3.23
ARG TARGETARCH
COPY agent-linux-$TARGETARCH /usr/local/bin/ci-profiler
ENTRYPOINT ["ci-profiler"]
