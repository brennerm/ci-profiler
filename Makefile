IMAGE := ci-profiler-dev
CACHE := $(HOME)/.cache/ci-profiler
DOCKER := docker run --rm -v $(CURDIR):/src -v $(CACHE):/cache -e GOPATH=/cache/gopath -e GOCACHE=/cache/build -e npm_config_cache=/cache/npm
RUN := $(DOCKER) -u $(shell id -u):$(shell id -g) -e HOME=/tmp $(IMAGE) sh -ec
# Real eBPF: root, and the host's processes and cgroups.
ROOT := $(DOCKER) --privileged --pid=host --cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup $(IMAGE) sh -ec

.PHONY: image generate check build action test overhead
image:
	mkdir -p $(CACHE)
	docker build -t $(IMAGE) -f Dockerfile.dev .
generate:
	$(RUN) 'go generate ./...'
check:
	$(RUN) 'test -z "$$(gofmt -l cmd internal)"; go vet ./...; go test ./...'
build: generate
	$(RUN) 'for a in amd64 arm64; do CGO_ENABLED=0 GOARCH=$$a go build -trimpath -ldflags "-s -w" -o bin/agent-linux-$$a ./cmd/agent; done'
action:
	$(RUN) 'npm ci --silent; npm run build'
test: check build
	$(ROOT) 'python3 test/integration.py bin/agent-linux-amd64'
overhead: build
	$(ROOT) 'python3 test/overhead.py bin/agent-linux-amd64'
