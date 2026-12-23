package github

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestFindJob(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/repos/o/r/actions/runs/7/attempts/2/jobs" {
			t.Errorf("path: %s", r.URL.Path)
		}
		status := "in_progress"
		if calls > 1 {
			status = "completed"
		}
		fmt.Fprintf(w, `{"total_count":3,"jobs":[
			{"id":1,"name":"earlier","runner_name":"me","status":"completed","started_at":"2026-12-23T10:00:00Z"},
			{"id":2,"name":"mine","runner_name":"me","status":%q,"started_at":"2026-12-23T10:00:20Z"},
			{"id":3,"name":"other runner","runner_name":"you","status":"completed","started_at":"2026-12-23T10:00:21Z"}]}`, status)
	}))
	defer srv.Close()
	env := map[string]string{"GITHUB_REPOSITORY": "o/r", "GITHUB_RUN_ID": "7", "GITHUB_RUN_ATTEMPT": "2", "RUNNER_NAME": "me"}
	c := &Client{API: srv.URL, Wait: time.Millisecond}
	at := time.Date(2026, 12, 23, 10, 0, 21, 0, time.UTC)
	if j, err := c.FindJob(context.Background(), env, at); err != nil || j.ID != 2 {
		t.Errorf("got %+v, %v", j, err)
	}
	if _, err := c.FindJob(context.Background(), env, at.Add(time.Hour)); err == nil {
		t.Error("matched a job from another time")
	}
	env["GITHUB_REPOSITORY"] = "o/r/../../user"
	if _, err := c.FindJob(context.Background(), env, at); err == nil {
		t.Error("accepted a malformed repository")
	}
}
