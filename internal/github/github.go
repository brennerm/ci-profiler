// Package github finds the job that a recording belongs to.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/brennerm/ci-profiler/internal/steps"
)

type Client struct {
	API   string // never taken from a job, so a job can't send the token elsewhere
	Token string
	Wait  time.Duration // between attempts, 3 s by default
}

type apiJob struct {
	steps.Job
	RunnerName string    `json:"runner_name"`
	Status     string    `json:"status"`
	StartedAt  time.Time `json:"started_at"`
}

var repoName = regexp.MustCompile(`^[\w.-]+/[\w.-]+$`)
var number = regexp.MustCompile(`^\d+$`)

// FindJob returns the job that ran on this runner at that time. The job has just
// ended, so it waits a little for GitHub to list it as completed.
func (c *Client) FindJob(ctx context.Context, env map[string]string, started time.Time) (*steps.Job, error) {
	repo, run, attempt := env["GITHUB_REPOSITORY"], env["GITHUB_RUN_ID"], env["GITHUB_RUN_ATTEMPT"]
	if !repoName.MatchString(repo) || !number.MatchString(run) || !number.MatchString(attempt) {
		return nil, errors.New("the job's variables are incomplete")
	}
	wait := c.Wait
	if wait == 0 {
		wait = 3 * time.Second
	}
	var last error
	for i := range 8 {
		if i > 0 {
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		var jobs []apiJob
		jobs, last = c.jobs(ctx, fmt.Sprintf("%s/repos/%s/actions/runs/%s/attempts/%s/jobs?per_page=100", c.API, repo, run, attempt))
		if last != nil {
			continue
		}
		j := pick(jobs, env["RUNNER_NAME"], started)
		if j == nil {
			last = fmt.Errorf("no job of run %s ran on %q at that time", run, env["RUNNER_NAME"])
			continue
		}
		if j.Status == "completed" {
			return &j.Job, nil
		}
		last = errors.New("the job isn't listed as completed yet")
	}
	return nil, last
}

// pick needs the time too, because a runner can take several jobs of one run.
func pick(jobs []apiJob, runner string, started time.Time) *apiJob {
	var best *apiJob
	var off time.Duration
	for i := range jobs {
		j := &jobs[i]
		d := j.StartedAt.Sub(started).Abs()
		if j.RunnerName == runner && d < 30*time.Second && (best == nil || d < off) {
			best, off = j, d
		}
	}
	return best
}

func (c *Client) jobs(ctx context.Context, url string) ([]apiJob, error) {
	var all []apiJob
	for page := 1; ; page++ {
		req, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("%s&page=%d", url, page), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		if c.Token != "" {
			req.Header.Set("Authorization", "Bearer "+c.Token)
		}
		res, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			return nil, err
		}
		var body struct {
			Total int      `json:"total_count"`
			Jobs  []apiJob `json:"jobs"`
		}
		err = json.NewDecoder(res.Body).Decode(&body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("HTTP %d from %s", res.StatusCode, c.API)
		}
		if err != nil {
			return nil, err
		}
		all = append(all, body.Jobs...)
		if len(body.Jobs) == 0 || len(all) >= body.Total {
			return all, nil
		}
	}
}
