#!/bin/bash
# kernel.sh DISTRO [AGENT]: runs the tests that need a real kernel on another one,
# in a small VM that is deleted afterwards. Needs Docker and /dev/kvm, which
# GitHub's x86-64 runners have too. KEEP=1 leaves the VM running, to look around.
set -euo pipefail
cd "$(dirname "$0")/.."
AGENT=${2:-bin/agent-linux-amd64}
UBUNTU=https://cloud-images.ubuntu.com/releases DEBIAN=https://cloud.debian.org/images/cloud
case $1 in
ubuntu-22.04) url=$UBUNTU/jammy/release img=ubuntu-22.04-server-cloudimg-amd64.img port=2230 ;; # Linux 5.15
debian-12) url=$DEBIAN/bookworm/latest img=debian-12-genericcloud-amd64.qcow2 port=2231 ;;       # Linux 6.1
ubuntu-24.04) url=$UBUNTU/noble/release img=ubuntu-24.04-server-cloudimg-amd64.img port=2232 ;;  # Linux 6.8
debian-13) url=$DEBIAN/trixie/latest img=debian-13-genericcloud-amd64.qcow2 port=2233 ;;         # Linux 6.12
ubuntu-26.04) url=$UBUNTU/resolute/release img=ubuntu-26.04-server-cloudimg-amd64.img port=2234 ;;
*) echo "unknown distro: $1" >&2; exit 2 ;;
esac
VM=selfhosted/vm
export VM_NAME=ci-profiler-kernel-$1 VM_PORT=$port CPUS=${CPUS:-4} MEMORY=${MEMORY:-3G}
# As fast as a real disk. Otherwise it is the host's memory, which nothing has to wait for.
export DISK_READ=500000000

remove() {
	docker rm -f "$VM_NAME" || true
	docker network rm "$VM_NAME" || true
	# The disk belongs to root.
	docker run --rm -v "$PWD/$VM/.state:/s" ci-profiler-vm rm -rf "/s/$VM_NAME" || true
} >/dev/null 2>&1
[ -n "${KEEP:-}" ] || trap remove EXIT
timeout 600 $VM/create.sh "$url" "$img"
$VM/ssh.sh 'cloud-init status --wait >/dev/null; echo "kernel $(uname -r)"'

# Docker's own packages, because Debian 12 has none for buildx, and a Node.js that has fetch().
$VM/ssh.sh 'bash -seu' <<'R'
export DEBIAN_FRONTEND=noninteractive
sudo apt-get -qq update
sudo -E apt-get -qq install -y ca-certificates curl python3 procps xz-utils >/dev/null
. /etc/os-release
sudo curl -fsSLo /etc/apt/keyrings/docker.asc --create-dirs "https://download.docker.com/linux/$ID/gpg"
echo "deb [arch=amd64 signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/$ID $VERSION_CODENAME stable" | sudo tee /etc/apt/sources.list.d/docker.list >/dev/null
sudo apt-get -qq update
sudo -E apt-get -qq install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin >/dev/null
cd /tmp
node=https://nodejs.org/dist/latest-v24.x
curl -fsSLo sums $node/SHASUMS256.txt
tar=$(awk '$2 ~ /linux-x64.tar.xz$/ {print $2}' sums)
curl -fsSLO "$node/$tar"
grep " $tar\$" sums | sha256sum -c --quiet -
sudo tar xJf "$tar" -C /usr/local --strip-components=1
# Names from this cache cause no DNS traffic, which is where the agent gets them.
if systemctl is-active -q systemd-resolved; then
	sudo mkdir -p /etc/systemd/resolved.conf.d
	printf '[Resolve]\nCache=no\n' | sudo tee /etc/systemd/resolved.conf.d/no-cache.conf >/dev/null
	sudo systemctl restart systemd-resolved
fi
R
tar c -C "$(dirname "$AGENT")" "$(basename "$AGENT")" --transform 's,.*,agent,' | $VM/ssh.sh 'mkdir -p t && tar x -C t'
tar c test kubernetes/Dockerfile gitlab | $VM/ssh.sh 'tar x -C t'

failed=
for t in integration daemon github gitlab containers pulls; do
	echo "::group::$t on $1"
	# Newer distros keep /tmp in memory, but the tests need a disk.
	timeout 400 $VM/ssh.sh "cd t && sudo env TMPDIR=/var/tmp python3 test/$t.py agent" 2>&1 || failed+=" $t"
	echo "::endgroup::"
done
[ -z "$failed" ] || { echo "failed on $1:$failed"; exit 1; }
echo "all passed on $1"
