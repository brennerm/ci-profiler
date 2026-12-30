# Ends the recording of this GitLab job and waits until the agent has sent the report. Puts
# it into ci-profile/, for the job's artifacts. Runs in the job's own image, so it only needs
# a POSIX shell.
dir=${0%/*}
messages=$dir/done-$CI_JOB_ID
touch "$dir/finish-$CI_JOB_ID" || exit
i=0
until [ -f "$messages" ]; do
	i=$((i + 1))
	if [ $i -gt 300 ]; then # sending can take 20 seconds
		echo "ci-profiler: there is no report. CI_DEBUG_SERVICES=true shows the service's log."
		exit 1
	fi
	sleep 0.2 2>/dev/null || sleep 1 # not every sleep knows fractions
done
cat "$messages"
rm -f "$messages"
[ -d "$dir/$CI_JOB_ID" ] || exit 0 # no artifact
mkdir -p "$CI_PROJECT_DIR/ci-profile" && cp "$dir/$CI_JOB_ID"/* "$CI_PROJECT_DIR/ci-profile/" || exit
# For the link on the job's page.
links={}
[ -f "$dir/$CI_JOB_ID/summary.html" ] &&
	links='{"CI profiler": [{"external_link": {"label": "CI profile", "url": "'$CI_JOB_URL'/artifacts/file/ci-profile/summary.html"}}]}'
printf '%s\n' "$links" >"$CI_PROJECT_DIR/ci-profile/annotations.json" &&
	echo "ci-profiler: the report is in this job's artifacts, in ci-profile/"
