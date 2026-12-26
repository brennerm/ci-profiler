# Ends the recording of this GitLab job and puts the report into ci-profile/, for
# the job's artifacts. Runs in the job's own image, so it only needs a POSIX shell.
dir=${0%/*}
touch "$dir/finish-$CI_JOB_ID" || exit
i=0
until [ -d "$dir/$CI_JOB_ID" ]; do
	i=$((i + 1))
	if [ $i -gt 150 ]; then
		echo "ci-profiler: there is no report. CI_DEBUG_SERVICES=true shows the service's log."
		exit 1
	fi
	sleep 0.2 2>/dev/null || sleep 1 # not every sleep knows fractions
done
mkdir -p "$CI_PROJECT_DIR/ci-profile" && cp "$dir/$CI_JOB_ID"/* "$CI_PROJECT_DIR/ci-profile/" &&
	echo "ci-profiler: the report is in this job's artifacts, in ci-profile/"
