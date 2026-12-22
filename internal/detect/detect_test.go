package detect

import (
	"strings"
	"testing"
)

func TestCommand(t *testing.T) {
	for _, c := range []struct{ file, args, want string }{
		{"/usr/local/bin/node", "node /usr/local/bin/npm ci", "npm ci"},
		{"/usr/bin/node", "node /usr/lib/node_modules/npm/bin/npm-cli.js --prefix web install", "npm install"},
		{"/usr/bin/node", "node /x/node_modules/.bin/vite build", "node vite"},
		{"/usr/bin/node", "node install.js", "node install.js"},
		{"/usr/bin/node", "node -e secret()", "node"},
		{"/usr/bin/node", "node hunter2", "node"},
		{"/usr/bin/python3.12", "python3 -m pip install x", "pip install"},
		{"/usr/bin/python3", "/usr/bin/python3 /usr/bin/pip3 install x", "pip install"},
		{"/usr/bin/apt-get", "apt-get -o A=b install -y curl", "apt-get install"},
		{"/usr/lib/git-core/git-remote-https", "git-remote-https origin https://u:tok@h/r", "git-remote-https"},
		{"/usr/bin/git", "git -c http.extraheader=AUTH fetch origin", "git fetch"},
		{"/usr/bin/git", "git hunter2", "git"},
		{"/usr/bin/bash", "/usr/bin/bash -e /home/runner/work/_temp/0f6cbbcd-6c36-4c5c-a3a5-0123456789ab.sh", "bash (step script)"},
		{"/usr/bin/bash", "/usr/bin/bash --noprofile --norc -e -o pipefail /w/_temp/0f6cbbcd-6c36-4c5c-a3a5-0123456789ab.sh", "bash (step script)"},
		{"/usr/bin/bash", "bash -c curl", "bash"},
		{"/usr/bin/curl", "curl -H Authorization:hunter2 https://x", "curl"},
		{"/usr/bin/docker", "docker login -p hunter2", "docker login"},
	} {
		got, _ := Command(c.file, strings.Fields(c.args))
		if got != c.want {
			t.Errorf("%q: got %q, want %q", c.args, got, c.want)
		}
		if strings.Contains(got, "hunter2") {
			t.Errorf("%q leaks a secret: %q", c.args, got)
		}
	}
}
