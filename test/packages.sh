#!/bin/bash
# packages.sh deb|rpm: installs, starts, upgrades and removes a package from "make packages",
# in a container with systemd that is deleted afterwards. Needs Docker.
set -euo pipefail
cd "$(dirname "$0")/.."
arch=$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')
name=ci-profiler-test-$1
case $1 in
deb)
	from=debian:13 setup='apt-get update -q && apt-get install -qy --no-install-recommends systemd'
	install='dpkg -i' upgrade='dpkg -i' remove='dpkg -r ci-profiler'
	;;
rpm)
	from=fedora:43 setup='dnf install -qy systemd'
	install='rpm -i' upgrade='rpm -U --force' remove='rpm -e ci-profiler'
	;;
*) echo "usage: $0 deb|rpm" >&2; exit 2 ;;
esac
printf 'FROM %s\nRUN %s\nCMD ["/lib/systemd/systemd"]\n' "$from" "$setup" | docker build -q -t "$name" - >/dev/null
trap 'docker rm -f "$name" >/dev/null' EXIT
# Not privileged, so that this systemd can't change the host. The capabilities are for eBPF.
docker run -d --name "$name" -e container=docker --cgroupns private --tmpfs /run --tmpfs /tmp \
	--cap-add SYS_ADMIN --cap-add BPF --cap-add PERFMON --cap-add SYS_RESOURCE --cap-add SYS_PTRACE \
	--security-opt apparmor=unconfined --security-opt seccomp=unconfined \
	-v "$PWD/bin/ci-profiler-linux-$arch.$1:/p.$1:ro" "$name" \
	sh -c 'mount -o remount,rw /sys/fs/cgroup; exec /lib/systemd/systemd' >/dev/null
docker exec -i "$name" bash -seu <<T
fail() { echo "FAILED: \$*"; systemctl status --no-pager ci-profiler || true; journalctl --no-pager -u ci-profiler || true; exit 1; }
active() { [ "\$(systemctl is-active ci-profiler)" = active ]; }
pid() { systemctl show -p MainPID --value ci-profiler; }
waiting() { for _ in \$(seq 50); do [ "\$(journalctl -u ci-profiler | grep -c 'waiting for jobs')" -ge "\$1" ] && return; sleep .2; done; fail "it doesn't wait for jobs"; }
for _ in \$(seq 100); do systemctl list-units >/dev/null 2>&1 && break; sleep .2; done

$install /p.$1
! active || fail "it runs right after the installation"
[ "\$(stat -c %a%U /etc/ci-profiler/env)" = 600root ] || fail "others can read the settings"
systemctl start ci-profiler
for _ in \$(seq 50); do journalctl -u ci-profiler | grep -q 'no output is configured' && break; sleep .2; done
journalctl -u ci-profiler | grep -q 'no output is configured' || fail "it has an output by default"
sed -i 's/^#CI_PROFILER_OUT/CI_PROFILER_OUT/' /etc/ci-profiler/env
systemctl stop ci-profiler
systemctl reset-failed ci-profiler 2>/dev/null || true
systemctl enable --now ci-profiler
waiting 1

echo '# mine' >>/etc/ci-profiler/env
old=\$(pid)
$upgrade /p.$1
waiting 2
active && [ "\$(pid)" != "\$old" ] || fail "the upgrade didn't restart it"
systemctl is-enabled -q ci-profiler || fail "the upgrade disabled it"
grep -q '# mine' /etc/ci-profiler/env || fail "the upgrade replaced the settings"

$remove
! active || fail "it still runs after the removal"
[ ! -e /usr/bin/ci-profiler ] && [ ! -L /etc/systemd/system/multi-user.target.wants/ci-profiler.service ] || fail "the removal left something"
T
echo "$1 passed"
