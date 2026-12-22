// Package detect names the command a process runs, without exposing arguments.
package detect

import (
	"path"
	"regexp"
	"strings"
)

// tools lists the subcommands that may be shown. Anything else is dropped,
// because an argument can be a secret.
var tools = map[string]string{
	"npm":     "ci install i add run test t exec publish pack audit update rebuild cache",
	"npx":     "",
	"pnpm":    "install i add run test exec dlx fetch update publish",
	"yarn":    "install add run test dlx build",
	"pip":     "install download wheel",
	"apt-get": "install update upgrade dist-upgrade build-dep download",
	"apt":     "install update upgrade",
	"git":     "clone fetch pull push checkout submodule lfs ls-remote index-pack gc log status config init",
	"go":      "build test mod install run generate vet tool",
	"cargo":   "build test fetch install run clippy check fmt",
	"docker":  "build buildx compose pull push run login exec",
	"uv":      "sync pip run lock venv",
}

// Options that take a separate value, which must not be read as a subcommand.
var valueOpts = map[string]bool{
	"-C": true, "-c": true, "-o": true, "--prefix": true, "--cwd": true, "--dir": true,
	"--filter": true, "--git-dir": true, "--work-tree": true, "--context": true, "--loglevel": true,
	"-w": true, "--workspace": true, "--config": true, "-H": true, "--host": true,
	"--registry": true, "--cache": true, "--log-level": true, "-l": true, "-t": true,
}

var interpreters = regexp.MustCompile(`^(node|nodejs|bun|deno|python[0-9.]*|ruby|perl|php|bash|sh|dash)$`)
var scriptExt = regexp.MustCompile(`\.(js|cjs|mjs|ts|py|rb|pl|php|sh|bash)$`)
var safeName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+@-]{0,59}$`)
var runnerScript = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f-]{27}\.`)

// Command returns the name to show, and whether it is a recognised tool.
func Command(file string, args []string) (string, bool) {
	name := clean(path.Base(file))
	if len(args) == 0 {
		return name, false
	}
	rest := args[1:]
	if interpreters.MatchString(name) {
		return interpreted(name, rest)
	}
	return tool(name, rest)
}

func interpreted(name string, args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-m" && strings.HasPrefix(name, "python") && i+1 < len(args) {
			return tool(path.Base(args[i+1]), args[i+2:])
		}
		if a == "-c" || a == "-e" || a == "-p" {
			// bash -e script.sh is how the runner starts "run" steps.
			if a == "-e" && strings.HasSuffix(name, "sh") {
				continue
			}
			return name, false // inline code
		}
		if a == "-o" || a == "-r" || a == "--require" || a == "--import" {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		script := path.Base(a)
		if runnerScript.MatchString(script) {
			return name + " (step script)", false
		}
		switch strings.TrimSuffix(strings.TrimSuffix(script, path.Ext(script)), "-cli") {
		case "npm", "npx", "pnpm", "yarn":
			return tool(strings.TrimSuffix(strings.TrimSuffix(script, path.Ext(script)), "-cli"), args[i+1:])
		}
		if strings.HasPrefix(script, "pip") {
			return tool(script, args[i+1:])
		}
		inBin := strings.Contains(a, "/bin/") || strings.Contains(a, "/.bin/")
		if safeName.MatchString(script) && (scriptExt.MatchString(script) || inBin) {
			return name + " " + script, false
		}
		return name, false
	}
	return name, false
}

func tool(name string, args []string) (string, bool) {
	if regexp.MustCompile(`^pip[0-9.]*$`).MatchString(name) {
		name = "pip"
	}
	if h, ok := strings.CutPrefix(name, "git-remote-"); ok {
		return "git-remote-" + clean(h), true
	}
	subs, ok := tools[name]
	if !ok {
		return clean(name), false
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if valueOpts[a] {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		for _, s := range strings.Fields(subs) {
			if a == s {
				return name + " " + a, true
			}
		}
		break
	}
	return name, true
}

func clean(s string) string {
	if safeName.MatchString(s) {
		return s
	}
	return "(other)"
}
