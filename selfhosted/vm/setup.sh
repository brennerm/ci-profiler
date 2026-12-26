#!/bin/bash
# setup.sh OWNER/REPO: installs the agent in the VM and registers a runner there.
# setup.sh --remove OWNER/REPO: takes the runner off GitHub again.
set -euo pipefail
cd "$(dirname "$0")"
token() { gh api -X POST "repos/$1/actions/runners/$2-token" --jq .token; }
if [ "$1" = --remove ]; then
	token "$2" remove | ./ssh.sh 'read -r t; sudo systemctl disable --now actions-runner; sudo -u runner bash -c "cd /home/runner/r && ./config.sh remove --token $t"'
	exit
fi
./ssh.sh 'cat > /tmp/agent' <../../bin/agent-linux-amd64
./ssh.sh 'cat > /tmp/ci-profiler.service' <../ci-profiler.service
./ssh.sh 'sudo mkdir -p /etc/ci-profiler; sudo test -f /etc/ci-profiler/env || echo CI_PROFILER_OUT=/var/lib/ci-profiler | sudo install -m600 /dev/stdin /etc/ci-profiler/env'
./ssh.sh 'sudo install -m755 /tmp/agent /usr/local/bin/ci-profiler && sudo install -m644 /tmp/ci-profiler.service /etc/systemd/system/ && sudo systemctl daemon-reload && sudo systemctl enable -q ci-profiler && sudo systemctl restart ci-profiler'

# The newest runner, checked against the digest GitHub publishes.
read -r url sha < <(gh api repos/actions/runner/releases/latest --jq '.assets[]|select(.name|test("linux-x64-[0-9.]+tar.gz$"))|"\(.browser_download_url) \(.digest|ltrimstr("sha256:"))"')
./ssh.sh "bash -seu" <<R
if ! sudo test -d /home/runner/r; then
	curl -sfLo /tmp/runner.tgz "$url"
	echo "$sha  /tmp/runner.tgz" | sha256sum -c -
	sudo -u runner mkdir /home/runner/r
	sudo -u runner tar xzf /tmp/runner.tgz -C /home/runner/r
	sudo DEBIAN_FRONTEND=noninteractive /home/runner/r/bin/installdependencies.sh >/dev/null
fi
sudo tee /etc/systemd/system/actions-runner.service >/dev/null <<U
[Unit]
Description=GitHub Actions runner
After=network-online.target
[Service]
User=runner
WorkingDirectory=/home/runner/r
ExecStart=/home/runner/r/run.sh
KillMode=process
KillSignal=SIGTERM
[Install]
WantedBy=multi-user.target
U
R
# Only its own label, so that no other workflow can end up here by accident.
token "$1" registration | ./ssh.sh "read -r t; sudo test -f /home/runner/r/.runner || sudo -u runner bash -c \"cd /home/runner/r && ./config.sh --unattended --url https://github.com/$1 --token \$t --name ci-profiler-vm --no-default-labels --labels ci-profiler-vm\"; sudo systemctl daemon-reload; sudo systemctl enable -q --now actions-runner"
