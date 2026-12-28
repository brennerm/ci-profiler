#!/bin/sh
# Doesn't start the service, so that its output can be chosen first. Upgrades restart it if it runs.
if [ -d /run/systemd/system ]; then
	systemctl daemon-reload || true
	systemctl try-restart ci-profiler || true
fi
