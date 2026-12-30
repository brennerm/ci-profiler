package collect

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strings"

	"github.com/brennerm/ci-profiler/internal/model"
)

const (
	pullStart = iota + 1
	pullMessage
	pullEnd
)

type pull struct {
	model.Pull
	sizes map[string]uint64 // of the layers it downloads, by ID
}

func (j *job) pull(e *bpfEvPull) {
	b := make([]byte, min(int(e.Len), len(e.Data)-1))
	for i := range b {
		b[i] = byte(e.Data[i])
	}
	p := j.open[e.Sock]
	switch e.What {
	case pullStart:
		delete(j.open, e.Sock)
		image := imageName(string(b))
		if image == "" {
			return // an import from a file
		}
		p = &pull{Pull: model.Pull{Tag: int(e.H.Tag), Proc: -1, Image: image, Start: j.ms(e.H.Ts)}, sizes: map[string]uint64{}}
		if i, ok := j.byKey[e.H.P]; ok {
			p.Proc = i
		}
		j.open[e.Sock] = p
		j.pulls = append(j.pulls, p)
	case pullMessage:
		if p != nil {
			p.Partial = p.Partial || int(e.Len) > len(b)
			p.message(j.ms(e.H.Ts), b)
		}
	case pullEnd:
		if p != nil {
			p.End = j.ms(e.H.Ts)
			delete(j.open, e.Sock)
		}
	}
}

// message reads part of Docker's answer: headers, or JSON objects on lines of
// their own.
func (p *pull) message(at float64, b []byte) {
	if rest, ok := bytes.CutPrefix(b, []byte("HTTP/1.1 ")); ok && len(rest) > 0 && rest[0] >= '4' {
		p.Failed = true
	}
	for l := range bytes.Lines(b) {
		var m struct {
			Status, ID, Error string
			ProgressDetail    struct {
				Total uint64
				Units string
			}
		}
		if l = bytes.TrimSpace(l); len(l) == 0 || l[0] != '{' || json.Unmarshal(l, &m) != nil {
			continue
		}
		_, ours := p.sizes[m.ID]
		switch {
		case m.Error != "":
			p.Failed = true
		case m.Status == "Pulling fs layer":
			if p.Found == 0 {
				p.Found = at
			}
			if !ours {
				p.sizes[m.ID] = 0
			}
		case m.Status == "Already exists":
			p.Cached++
			delete(p.sizes, m.ID) // it may have been listed first
		case strings.HasPrefix(m.Status, "Status: Image is up to date"):
			p.UpToDate = true
		case ours && (m.Status == "Downloading" || m.Status == "Extracting") && m.ProgressDetail.Units == "":
			p.sizes[m.ID] = max(p.sizes[m.ID], m.ProgressDetail.Total)
		}
		if ours && (m.Status == "Downloading" || m.Status == "Verifying Checksum" || m.Status == "Download complete") {
			p.Downloaded = at
		}
	}
	p.count()
}

func (p *pull) count() {
	p.Layers, p.Size, p.Sized = len(p.sizes), 0, 0
	for _, n := range p.sizes {
		if n > 0 {
			p.Size += n
			p.Sized++
		}
	}
}

// share counts layers that Docker downloaded once for several pulls at the same
// time only for the first of them. pulls are in the order in which they started.
func share(pulls []*pull) {
	type download struct {
		by  *pull
		end float64 // of the last pull that waited for it
	}
	last := map[string]*download{} // by layer
	for _, p := range pulls {
		if p.Failed {
			continue
		}
		for id, n := range p.sizes {
			d := last[id]
			if d == nil || p.Start >= d.end {
				last[id] = &download{p, p.End}
				continue
			}
			d.end = max(d.end, p.End)
			d.by.sizes[id] = max(d.by.sizes[id], n) // Docker may have told only one of them
			delete(p.sizes, id)
			p.Shared++
		}
	}
	// Docker doesn't mention any layers to a pull that waited until another had
	// them all. They weren't there yet if the other found them after this started.
	for _, p := range pulls {
		if p.Failed || p.Found != 0 || p.Cached != 0 {
			continue
		}
		for _, o := range pulls {
			if !o.Failed && o.Image == p.Image && o.Found > p.Start && o.Found < p.End {
				p.Shared = len(o.sizes) + o.Shared
				break
			}
		}
	}
	for _, p := range pulls {
		p.count()
	}
}

// imageName reads "POST /v1.57/images/create?fromImage=alpine&tag=latest".
func imageName(request string) string {
	_, query, _ := strings.Cut(request, "?")
	q, _ := url.ParseQuery(query) // may be cut off, so take what is there
	name, tag := q.Get("fromImage"), q.Get("tag")
	if name == "" {
		return ""
	}
	name = strings.TrimPrefix(strings.TrimPrefix(name, "docker.io/"), "library/")
	if algo, digest, ok := strings.Cut(tag, ":"); ok {
		return name + "@" + algo + ":" + digest[:min(12, len(digest))]
	}
	if tag != "" {
		name += ":" + tag
	}
	return name
}
