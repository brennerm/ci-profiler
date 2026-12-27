package steps

import "github.com/brennerm/ci-profiler/internal/model"

// What GitLab Runner's helper does, by the command that only this stage runs.
var helperStages = map[string]string{
	"gitlab-runner-helper cache-extractor":      "restore_cache",
	"gitlab-runner-helper artifacts-downloader": "download_artifacts",
	"gitlab-runner-helper cache-archiver":       "archive_cache",
	"gitlab-runner-helper artifacts-uploader":   "upload_artifacts",
}

// gitlab names each run of a container after its stage in GitLab's job log. The
// runner doesn't say which it is, but always goes through them in this order.
func gitlab(rec *model.Recording) []Step {
	stage := map[int]string{} // by tag ID
	for _, p := range rec.Procs {
		if s := helperStages[p.Label]; s != "" {
			stage[p.Tag] = s
		}
	}
	var out []Step
	prepared, scripted := false, false
	for i, t := range rec.Tags {
		name := stage[t.ID]
		switch {
		case t.Action == "pod":
			continue
		case t.Action == "service":
			name = "service: " + rec.Procs[t.Root].Label
		case t.Action != "build" && t.Action != "helper": // a pod's stages have their names
			name = t.Action
		case t.Action == "build" && !scripted:
			name, scripted = "step_script", true
		case t.Action == "build":
			name = "after_script"
		case !prepared:
			name, prepared = "prepare_script", true
		case name != "": // the helper's command said it
		case !scripted:
			name = "get_sources"
		default:
			name = "cleanup_file_variables"
		}
		out = append(out, Step{Name: name, Key: name, Start: t.Start, End: t.End, Match: "exact", Tags: []int{i}})
	}
	return out
}
