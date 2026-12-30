package collect

import (
	"testing"

	"github.com/brennerm/ci-profiler/internal/model"
)

func TestImageName(t *testing.T) {
	for in, want := range map[string]string{
		"POST /v1.57/images/create?fromImage=docker.io%2Flibrary%2Fbusybox&tag=1.37":              "busybox:1.37",
		"POST /images/create?fromImage=alpine&tag=latest":                                         "alpine:latest",
		"POST /v1.45/images/create?fromImage=ghcr.io%2Fa%2Fb&platform=linux%2Famd64&tag=x":        "ghcr.io/a/b:x",
		"POST /v1.45/images/create?fromImage=docker.io%2Fa%2Fb&tag=sha256%3A0123456789abcdef0123": "a/b@sha256:0123456789ab",
		"POST /v1.45/images/create?fromSrc=-&repo=x":                                              "",
	} {
		if got := imageName(in); got != want {
			t.Errorf("%s: got %q, want %q", in, got, want)
		}
	}
}

func TestPullMessages(t *testing.T) {
	p := &pull{sizes: map[string]uint64{"cc": 0}}
	for i, m := range []string{
		"HTTP/1.1 200 OK\r\nApi-Version: 1.57\r\n\r\n",
		"47\r\n{\"status\":\"Pulling fs layer\",\"progressDetail\":{},\"id\":\"aa\"}\r\n\r\n",
		"47\r\n{\"status\":\"Pulling fs layer\",\"progressDetail\":{},\"id\":\"bb\"}\r\n{\"status\":\"Already exists\",\"progressDetail\":{},\"id\":\"cc\"}\r\n\r\n",
		"63\r\n{\"status\":\"Downloading\",\"progressDetail\":{\"current\":10,\"total\":200},\"id\":\"aa\"}\r\n\r\n",
		"59\r\n{\"status\":\"Download complete\",\"progressDetail\":{\"hidecounts\":true},\"id\":\"aa\"}\r\n\r\n",
		"59\r\n{\"status\":\"Download complete\",\"progressDetail\":{\"hidecounts\":true},\"id\":\"config\"}\r\n\r\n",
		"58\r\n{\"status\":\"Extracting\",\"progressDetail\":{\"current\":1,\"units\":\"s\"},\"id\":\"bb\"}\r\n\r\n",
	} {
		p.message(float64(i), []byte(m))
	}
	if p.Found != 1 || p.Downloaded != 4 || p.Layers != 2 || p.Cached != 1 || p.Size != 200 || p.Sized != 1 || p.Failed || p.UpToDate {
		t.Errorf("got %+v", p.Pull)
	}
	p.message(8, []byte("HTTP/1.1 404 Not Found\r\n"))
	if !p.Failed {
		t.Error("a 404 isn't a failure")
	}
}

// Docker told these pulls nothing about layers.
func TestSharedWithoutMessages(t *testing.T) {
	at := func(image string, start, found, end float64, sizes map[string]uint64) *pull {
		return &pull{Pull: model.Pull{Image: image, Start: start, Found: found, End: end}, sizes: sizes}
	}
	l := []*pull{
		at("a", 1, 0, 9, nil), // started first, but waited for the next
		at("a", 2, 4, 8, map[string]uint64{"aa": 10, "bb": 20}),
		at("a", 3, 0, 9, nil),
		at("a", 5, 0, 9, nil), // too late to know whether they were there
		at("b", 3, 0, 9, nil),
		at("a", 10, 0, 11, nil),
	}
	share(l)
	for i, want := range []int{2, 0, 2, 0, 0, 0} {
		if l[i].Shared != want {
			t.Errorf("pull %d: got %d shared, want %d", i, l[i].Shared, want)
		}
	}
	if l[1].Layers != 2 || l[0].Layers != 0 {
		t.Errorf("got %+v and %+v", l[0].Pull, l[1].Pull)
	}
}

func TestSharedLayers(t *testing.T) {
	at := func(start, end float64, sizes map[string]uint64) *pull {
		return &pull{Pull: model.Pull{Start: start, End: end}, sizes: sizes}
	}
	failed := at(0, 9, map[string]uint64{"aa": 5})
	failed.Failed = true
	l := []*pull{
		failed,
		at(1, 5, map[string]uint64{"aa": 0, "bb": 20}),
		at(2, 8, map[string]uint64{"aa": 10, "cc": 30}), // at the same time
		at(6, 9, map[string]uint64{"aa": 10}),           // still waits for the same download
		at(9, 12, map[string]uint64{"aa": 10}),          // again, after the image was deleted
	}
	share(l)
	for i, want := range []model.Pull{{Layers: 1, Size: 5}, {Layers: 2, Size: 30}, {Layers: 1, Size: 30, Shared: 1}, {Shared: 1}, {Layers: 1, Size: 10}} {
		if p := l[i]; p.Layers != want.Layers || p.Size != want.Size || p.Shared != want.Shared || p.Sized != p.Layers {
			t.Errorf("pull %d: got %+v", i, p.Pull)
		}
	}
}
