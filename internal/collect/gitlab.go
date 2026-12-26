package collect

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/brennerm/ci-profiler/internal/model"
)

// A GitLab job is a series of containers, one or two at a time, and nothing on
// the machine says which is the last. So it is over once none has run for this long.
// shortcut: reports come that much later, too late if the machine is deleted
// right after the job. Then watch for the runner removing the containers.
const gitlabIdle = 10 * time.Second

// Set by GitLab, and none is secret.
var gitlabNames = []string{
	"CI_JOB_ID", "CI_JOB_NAME", "CI_PROJECT_PATH", "CI_CONFIG_PATH", "CI_PIPELINE_ID", "CI_PIPELINE_SOURCE", "CI_PIPELINE_URL",
	"CI_MERGE_REQUEST_SOURCE_BRANCH_NAME", "CI_COMMIT_REF_NAME", "CI_COMMIT_SHA",
}

// GitLabJob records the job that this process is a service container of, until
// ctx ends. env has the job's variables.
func GitLabJob(ctx context.Context, slice time.Duration, env func(string) string, ready func() error) (*model.Recording, error) {
	r := newRecorder(slice)
	r.own = map[string]string{}
	for _, name := range gitlabNames {
		r.own[name] = env(name)
	}
	id, err := strconv.ParseUint(r.own["CI_JOB_ID"], 10, 64)
	if err != nil {
		return nil, errors.New("this isn't a service container of a GitLab job, because CI_JOB_ID isn't set")
	}
	if err := r.load(true); err != nil {
		return nil, err
	}
	defer r.close()
	if err := r.attach(); err != nil {
		return nil, err
	}
	end, err := r.run(ctx, ready)
	if err != nil {
		return nil, err
	}
	j := r.gitlab[id]
	if j == nil || j.helper == "" {
		return nil, errors.New("no container of this job was seen")
	}
	return r.finish(j, end), nil
}

// skipRunning notes the GitLab jobs whose start was missed.
func (r *recorder) skipRunning() {
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		env, _ := jobEnv(pid, gitlabNames[:1])
		if id, err := strconv.ParseUint(env["CI_JOB_ID"], 10, 64); err == nil {
			r.gitlab[id] = nil
		}
	}
}

// container adds a container of a GitLab job that has just started.
func (r *recorder) container(e *bpfEvExec) {
	id, err := strconv.ParseUint(cstr(e.Job[:]), 10, 64)
	j, known := r.gitlab[id]
	// Other jobs on this machine are none of this one's business.
	if err != nil || known && j == nil || r.own != nil && r.own["CI_JOB_ID"] != strconv.FormatUint(id, 10) {
		_ = r.objs.Tags.Delete(e.H.Tag)
		return
	}
	if !known {
		j = r.newJob(0, e.H.Ts)
		j.rec.GitLab = r.own
		if r.own == nil {
			j.rec.GitLab = map[string]string{"CI_JOB_ID": strconv.FormatUint(id, 10)}
		}
		r.gitlab[id] = j
	}
	j.ended = 0
	r.byTag[e.H.Tag] = j
	i := j.proc(e.H.P, e.H.Tag, e.H.Ts, -1)
	t := &tagState{Tag: model.Tag{ID: int(e.H.Tag), Root: i, Start: j.ms(e.H.Ts), Action: "service"}}
	j.tags = append(j.tags, t)

	if len(j.rec.GitLab) == 1 {
		if env, ok := jobEnv(int(e.H.P.Tgid), gitlabNames); ok {
			env["CI_JOB_ID"] = j.rec.GitLab["CI_JOB_ID"]
			j.rec.GitLab = env
		}
	}
	if e.JobToken == 0 { // a service
		return
	}
	// The first container that isn't a service is always the helper, which prepares the job.
	args := strings.Join(splitArgs(e.Args[:], e.ArgsLen), "\x00")
	if j.helper == "" {
		j.helper = args
	}
	t.Action = "build"
	if args == j.helper {
		t.Action = "helper"
	}
}

// finishGitLab completes the jobs that have had no container for a while.
func (r *recorder) finishGitLab(now uint64) {
	if r.own != nil {
		return // GitLabJob does it
	}
	for id, j := range r.gitlab {
		if j != nil && j.ended != 0 && now > j.ended+uint64(gitlabIdle) {
			r.gitlab[id] = nil // a straggler must not replace the report
			rec := r.finish(j, j.ended)
			if j.helper != "" { // otherwise something else has a CI_JOB_ID, such as a pod of the Kubernetes executor
				r.onDone(rec)
			}
		}
	}
}
