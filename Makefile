IMAGE := ci-profiler-dev
CACHE := $(HOME)/.cache/ci-profiler
DOCKER := docker run --rm -v $(CURDIR):/src -v $(CACHE):/cache -e GOPATH=/cache/gopath -e GOCACHE=/cache/build -e npm_config_cache=/cache/npm
RUN := $(DOCKER) -u $(shell id -u):$(shell id -g) -e HOME=/tmp $(IMAGE) sh -ec
# Docker's client, for tests that start containers.
CLIENT := -v /var/run/docker.sock:/var/run/docker.sock -v $(shell command -v docker):/usr/bin/docker:ro -v /usr/libexec/docker:/usr/libexec/docker:ro
# Real eBPF: root, and the host's processes and cgroups.
ROOT := $(DOCKER) --privileged --pid=host --cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup $(CLIENT) $(IMAGE) sh -ec

.PHONY: image generate check build action test overhead viz viz-load viz-stop vm vm-runner vm-watch vm-remove
image:
	mkdir -p $(CACHE)
	docker build -t $(IMAGE) -f Dockerfile.dev .
generate:
	$(RUN) 'go generate ./...'
check:
	$(RUN) 'test -z "$$(gofmt -l cmd internal)"; go vet ./...; go test ./...; npm test --silent'
build: generate
	$(RUN) 'for a in amd64 arm64; do CGO_ENABLED=0 GOARCH=$$a go build -trimpath -ldflags "-s -w" -o bin/agent-linux-$$a ./cmd/agent; done'
action:
	$(RUN) 'npm ci --silent; npm run build'
test: check build
	$(ROOT) 'python3 test/integration.py bin/agent-linux-amd64'
	$(ROOT) 'python3 test/daemon.py bin/agent-linux-amd64'
	$(ROOT) 'python3 test/containers.py bin/agent-linux-amd64'
	$(ROOT) 'python3 test/pulls.py bin/agent-linux-amd64'
overhead: build
	$(ROOT) 'python3 test/overhead.py bin/agent-linux-amd64'

# Grafana, Tempo and Prometheus on this machine: http://localhost:3000/d/ci-job
# GRAFANA_BIND=0.0.0.0 in viz/.env opens Grafana to the local network, without a login.
viz:
	docker compose -f viz/compose.yml up -d --wait
# make viz-load REPORTS=path/to/reports
viz-load:
	python3 viz/load.py $(REPORTS)
viz-stop: # keeps the data; add -v to docker compose down to delete it
	docker compose -f viz/compose.yml down

# A VM with a self-hosted runner, for testing the daemon.
VM := selfhosted/vm
IMG := ubuntu-24.04-server-cloudimg-amd64.img
IMG_URL := https://cloud-images.ubuntu.com/releases/noble/release
vm:
	$(VM)/create.sh $(IMG_URL) $(IMG)
vm-runner: build
	$(VM)/setup.sh $(REPO)
vm-watch:
	$(VM)/watch.py
vm-remove:
	$(VM)/setup.sh --remove $(REPO)
	docker rm -f ci-profiler-vm
	docker network rm ci-profiler-vm
	docker run --rm -v $(CURDIR)/$(VM)/.state:/s ci-profiler-vm sh -c 'rm -f /s/disk.qcow2 /s/seed.img /s/console.log /s/known_hosts'
