package report

import (
	_ "embed"
	"encoding/json"
	"strings"
)

// Logos from Simple Icons 16.42.0. The page names the authors whose licenses ask for it. Those of
// Rust, PHP, Ruby, Debian, Fedora and Bash aren't here, because of the terms of their licenses.
//
//go:embed icons.json
var iconFile []byte

type icon struct {
	Path   string `json:"path"`
	Credit string `json:"credit"`
}

var icons = func() (res map[string]icon) {
	if err := json.Unmarshal(iconFile, &res); err != nil {
		panic(err)
	}
	return res
}()

// iconNames has the programs whose logo has another name.
var iconNames = map[string]string{
	"npx": "npm", "node": "nodedotjs", "nodejs": "nodedotjs", "pip": "pypi", "pre-commit": "precommit", "gitlab-runner-helper": "gitlab",
	"docker-compose": "docker", "docker-buildx": "docker", "dockerd": "docker", "buildkitd": "docker", "Pull": "docker",
	"kubectl": "kubernetes", "mvn": "apachemaven", "apk": "alpinelinux", "turbo": "turborepo",
}

// iconFor returns the logo's name for a label such as "npm ci", or nothing.
func iconFor(label string) string {
	name, _, _ := strings.Cut(strings.TrimPrefix(label, "OOM killed "), " ")
	switch {
	case strings.HasPrefix(name, "git-remote-"):
		name = "git"
	case strings.HasPrefix(name, "python"):
		name = "python"
	case iconNames[name] != "":
		name = iconNames[name]
	}
	if _, ok := icons[name]; !ok {
		return ""
	}
	return name
}
