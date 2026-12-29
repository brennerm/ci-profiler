IMAGE := ci-profiler-dev
CACHE := $(HOME)/.cache/ci-profiler
CONTAINER := docker run --rm -v $(CURDIR):/src -v $(CACHE):/cache -e GOPATH=/cache/gopath -e GOCACHE=/cache/build -e npm_config_cache=/cache/npm
# Builds use this machine's Go, clang, libbpf headers and Node. DOCKER=1 uses the image's instead.
ifeq ($(DOCKER),1)
RUN := $(CONTAINER) -u $(shell id -u):$(shell id -g) -e HOME=/tmp $(IMAGE) sh -ec
else
RUN := GOFLAGS=-buildvcs=false sh -ec
endif
# Docker's client, for tests that start containers.
CLIENT := -v /var/run/docker.sock:/var/run/docker.sock -v $(shell command -v docker):/usr/bin/docker:ro -v /usr/libexec/docker:/usr/libexec/docker:ro
# Real eBPF: root, and the host's processes and cgroups.
ROOT := $(CONTAINER) --privileged --pid=host --cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup $(CLIENT) $(IMAGE) sh -ec

.PHONY: image generate check build packages action test overhead overhead-builds viz viz-load viz-stop vm vm-runner vm-watch vm-remove agent-image chart k3s k3s-test k3s-remove
image:
	mkdir -p $(CACHE)
	docker build -t $(IMAGE) -f Dockerfile.dev .
generate:
	$(RUN) 'go generate ./...'
check:
	$(RUN) 'test -z "$$(gofmt -l cmd internal)"; go vet ./...; go test ./...; npm test --silent'
build: generate
	$(RUN) 'for a in amd64 arm64; do CGO_ENABLED=0 GOARCH=$$a go build -trimpath -tags nethttpomithttp2 -ldflags "-s -w" -o bin/agent-linux-$$a ./cmd/agent; done'
# The .deb and .rpm for self-hosted runners. Releases set the version.
VERSION := 0.0.0-dev
NFPM := go run github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.48.0
packages: build
	$(RUN) 'export VERSION=$(VERSION); for ARCH in amd64 arm64; do export ARCH; for p in deb rpm; do $(NFPM) package -f selfhosted/package/nfpm.yaml -p $$p -t bin/ci-profiler-linux-$$ARCH.$$p; done; done'
action:
	$(RUN) 'npm ci --silent; npm run build'
test: check packages
	$(ROOT) 'python3 test/integration.py bin/agent-linux-amd64'
	$(ROOT) 'python3 test/daemon.py bin/agent-linux-amd64'
	$(ROOT) 'python3 test/github.py bin/agent-linux-amd64'
	$(ROOT) 'versions=$$(python3 test/gitlab_versions.py); for v in $$versions; do python3 test/gitlab.py bin/agent-linux-amd64 $$v; done'
	$(ROOT) 'python3 test/containers.py bin/agent-linux-amd64'
	$(ROOT) 'python3 test/pulls.py bin/agent-linux-amd64'
	test/packages.sh deb
	test/packages.sh rpm
overhead: build
	$(ROOT) 'python3 test/overhead.py bin/agent-linux-amd64'
# Takes an hour or more. Quick try: make overhead-builds ROUNDS=1 TARGET=...
ROUNDS := 5
overhead-builds: build
	$(ROOT) 'python3 test/overhead_builds.py run bin/agent-linux-amd64 /cache/overhead-builds /tmp/r.json $(ROUNDS) 0 $(TARGET); python3 test/overhead_builds.py compare /tmp/r.json'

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

# The agent as a DaemonSet, on k3s in a VM of its own.
K3S := v1.36.1+k3s1
agent-image: build
	docker build -q -t ci-profiler:dev -f kubernetes/Dockerfile bin
# Packages the Helm chart, and generates the manifest for those without Helm from it.
HELM := docker run --rm -u $(shell id -u):$(shell id -g) -e HOME=/tmp -v $(CURDIR):/apps -w /apps alpine/helm:3
chart:
	mkdir -p bin
	$(HELM) package kubernetes/chart -d bin
	{ cat kubernetes/namespace.yaml; $(HELM) template ci-profiler kubernetes/chart -n ci-profiler; } >kubernetes/ci-profiler.yaml
k3s: agent-image
	VM_NAME=ci-profiler-k3s VM_PORT=2223 KUBE_PORT=6443 MEMORY=4G $(VM)/create.sh $(IMG_URL) $(IMG)
	kubernetes/k3s.sh $(K3S)
k3s-test: k3s
	python3 test/kubernetes.py kubernetes/ssh.sh sudo k3s kubectl
k3s-remove:
	docker rm -f ci-profiler-k3s
	docker network rm ci-profiler-k3s
	docker run --rm -v $(CURDIR)/$(VM)/.state:/s ci-profiler-vm rm -rf /s/ci-profiler-k3s
