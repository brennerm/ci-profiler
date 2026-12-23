package collect

import "testing"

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
