#!/bin/bash
# burn.sh NAME SECONDS: uses one core in a process called burn-NAME.
exe=$(mktemp -d)/burn-$1
cp /bin/bash "$exe"
exec "$exe" -c "end=\$((SECONDS + $2)); while ((SECONDS < end)); do :; done"
