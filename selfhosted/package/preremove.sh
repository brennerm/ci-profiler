#!/bin/sh
# Upgrades run this too: with "upgrade" from dpkg, and 1 from rpm.
case $1 in
remove | 0) [ ! -d /run/systemd/system ] || systemctl disable --now ci-profiler || true ;;
esac
