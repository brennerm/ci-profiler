package report

import (
	"regexp"
	"strings"
	"testing"

	"github.com/brennerm/ci-profiler/internal/model"
)

func TestHTML(t *testing.T) {
	const name = `<script>alert("1")</script> a|b`
	rec := &model.Recording{CPUs: 4, SliceMS: 100, Duration: 11000, Memory: model.Memory{Total: 16e9, Peak: 15e9},
		Procs: []model.Proc{
			{Parent: -1, Tag: 1, Start: 1000, End: 11000, Label: "sh (step script)", Exit: 1},
			{Parent: 0, Tag: 1, Start: 2000, End: 7000, Label: "npm ci", Stat: model.Stat{RX: 2e6}},
		},
		Tags:     []model.Tag{{ID: 1, Action: name, EnvOK: true, Start: 1000, End: 11000}},
		Conns:    []model.Conn{{Proc: 1, Host: "<b>host", RX: 2e6, First: 2000, Last: 3000}},
		OOMKills: []model.OOMKill{{Time: 6000, Label: "node", Proc: 1}},
	}
	r := Build(rec, nil, "42", "")
	r.JobName = name
	r.Run = &Run{Repository: "o/r", URL: "javascript:alert(1)"}
	b, err := r.HTML()
	if err != nil {
		t.Fatal(err)
	}
	page := string(b)
	for _, want := range []string{
		"<h2>Steps</h2>", "<h2>Data quality</h2>", `<p class="alert warning">Memory was nearly full`, `<use href="#i-nodedotjs"/></svg> <code>node</code> in &lt;script&gt;`,
		`<td>&lt;script&gt;alert(&#34;1&#34;)&lt;/script&gt; a|b</td><td class="n">10.0 s</td>`, `<td class="n">2.0 MB/s</td><td>&lt;b&gt;host</td>`,
		`<div class="bar" style="left: 10%; width: 50%"></div>`, `<div class="bar" style="left: 50%"></div>`, "<b>✕ failed</b>, 10.0 s", `<span style="left: 20%">0:02</span>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("missing %q in:\n%s", want, page)
		}
	}
	if strings.Count(page, `<symbol id="i-npm"`) != 1 || strings.Count(page, "<symbol") != 2 || strings.Count(page, `href="#i-npm"`) < 3 { // npm and node
		t.Errorf("logos in:\n%s", page)
	}
	// It has to work as a download, and names in it come from the job.
	if bad := regexp.MustCompile(`(?i)<script|<b>host|javascript:|<link|\bsrc=|url\(|@import`).FindString(page); bad != "" {
		t.Errorf("%q in:\n%s", bad, page)
	}
	if _, err := Build(&model.Recording{}, nil, "1", "").HTML(); err != nil {
		t.Errorf("empty recording: %v", err)
	}
}

func TestIconFor(t *testing.T) {
	for label, want := range map[string]string{
		"npm ci": "npm", "npx": "npm", "node install.js": "nodedotjs", "python3.12 -": "python", "pip install": "pypi", "Pull postgres:17": "docker",
		"OOM killed go test": "go", "git-remote-https": "git", "mvn verify": "apachemaven", "cargo build": "", "my-tool": "", "": "", "sh (step script)": "",
	} {
		if got := iconFor(label); got != want {
			t.Errorf("%q: got %q, want %q", label, got, want)
		}
	}
	for program, name := range iconNames {
		if icons[name].Path == "" {
			t.Errorf("no logo %q for %q", name, program)
		}
	}
}
