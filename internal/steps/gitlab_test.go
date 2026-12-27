package steps

import (
	"slices"
	"testing"

	"github.com/brennerm/ci-profiler/internal/model"
)

func TestGitLabPodStages(t *testing.T) {
	rec := &model.Recording{GitLab: map[string]string{"CI_JOB_ID": "1"}}
	for i, action := range []string{"service", "pod", "get_sources", "step_script", "cleanup_file_variables"} {
		rec.Tags = append(rec.Tags, model.Tag{ID: i + 1, Action: action, Root: i})
		rec.Procs = append(rec.Procs, model.Proc{Tag: i + 1, Label: "sh"})
	}
	var got []string
	for _, s := range Match(rec, nil, "") {
		got = append(got, s.Name)
	}
	if want := []string{"service: sh", "get_sources", "step_script", "cleanup_file_variables"}; !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
}

func TestGitLabStages(t *testing.T) {
	rec := &model.Recording{GitLab: map[string]string{"CI_JOB_ID": "1"}}
	for i, c := range [][2]string{
		{"service", "postgres"}, {"helper", "dumb-init"}, {"helper", "git fetch"}, {"helper", "gitlab-runner-helper cache-extractor"},
		{"helper", "gitlab-runner-helper artifacts-downloader"}, {"build", "bash"}, {"build", "bash"},
		{"helper", "gitlab-runner-helper cache-archiver"}, {"helper", "gitlab-runner-helper artifacts-uploader"}, {"helper", "rm"},
	} {
		rec.Tags = append(rec.Tags, model.Tag{ID: i + 1, Action: c[0], Root: i})
		rec.Procs = append(rec.Procs, model.Proc{Tag: i + 1, Label: c[1]})
	}
	var got []string
	for _, s := range Match(rec, nil, "") {
		got = append(got, s.Name)
	}
	want := []string{"service: postgres", "prepare_script", "get_sources", "restore_cache", "download_artifacts", "step_script", "after_script", "archive_cache", "upload_artifacts", "cleanup_file_variables"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
}
