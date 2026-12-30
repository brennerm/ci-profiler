package report

import (
	"bytes"
	_ "embed"
	"fmt"
	"html"
	"html/template"
	"regexp"
	"strings"
)

//go:embed report.html
var page string

var pageTemplate = template.Must(template.New("").Parse(page))

// line is a bar as the page shows it. Left and Width are percentages.
type line struct {
	Name, Detail, When  string
	Icon                string
	Step, Failed, Point bool
	Left, Width         float64
}

type tick struct {
	Left float64
	Text string
}

// HTML returns the summary as one page that loads nothing else, not even from the internet.
func (r *Report) HTML() ([]byte, error) {
	var warnings, details strings.Builder
	to := func(b *strings.Builder) func(string, ...any) {
		return func(f string, a ...any) { fmt.Fprintf(b, f+"\n", a...) }
	}
	r.warnings(to(&warnings))
	r.details(to(&details))
	lines, ticks, every := r.lines()
	table := toHTML(details.String())
	used := map[string]icon{} // the page only has these
	for _, l := range lines {
		used[l.Icon] = icons[l.Icon]
	}
	for _, m := range iconUse.FindAllStringSubmatch(string(table), -1) {
		used[m[1]] = icons[m[1]]
	}
	delete(used, "")
	var b bytes.Buffer
	err := pageTemplate.Execute(&b, map[string]any{
		"Name": r.JobName, "Run": r.Run, "Warnings": toHTML(warnings.String()), "Details": table, "Icons": used,
		"Lines": lines, "Ticks": ticks, "Every": every,
	})
	return b.Bytes(), err
}

// lines places the bars between the start of the first and the end of the last one.
func (r *Report) lines() (res []line, ticks []tick, every float64) {
	all := r.bars()
	if len(all) == 0 {
		return nil, nil, 0
	}
	start, end := all[0].start, all[0].end
	for _, x := range all {
		start, end = min(start, x.start), max(end, x.end)
	}
	total := max(end-start, 1)
	last := -1
	for _, x := range all {
		if x.step != last && x.kind != wholeStep { // outside of steps, there is no bar for all of it
			res = append(res, line{Name: r.stepName(x.step), Step: true})
		}
		last = x.step
		name, logo := x.name, iconFor(x.name)
		if x.kind == wholeStep {
			name, logo = r.stepName(x.step), ""
		}
		res = append(res, line{Name: name, Icon: logo, Detail: x.detail(), When: fmt.Sprintf("from %s to %s", dur(x.start-start), dur(x.end-start)),
			Step: x.kind == wholeStep, Failed: x.failed, Point: x.kind == oomKill,
			Left: 100 * (x.start - start) / total, Width: 100 * (x.end - x.start) / total})
	}
	ms := 100.0
	for _, next := range []float64{200, 500, 1e3, 2e3, 5e3, 10e3, 15e3, 30e3, 60e3, 120e3, 300e3, 600e3, 1200e3, 1800e3, 3600e3, 7200e3, 14400e3, 43200e3, 86400e3} {
		if total/ms <= 7 {
			break
		}
		ms = next
	}
	for at := 0.0; at <= total; at += ms {
		text := fmt.Sprintf("%d:%02d", int(at/60000), int(at/1000)%60)
		if ms < 1000 {
			text = fmt.Sprintf("%.1f s", at/1000)
		}
		ticks = append(ticks, tick{100 * at / total, text})
	}
	return res, ticks, 100 * ms / total
}

var inline = []struct {
	from *regexp.Regexp
	to   string
}{
	{regexp.MustCompile(`\*\*([^*<]+)\*\*`), "<b>$1</b>"},
	{regexp.MustCompile(`\*\(([^*<]+)\)\*`), "<i>($1)</i>"},
}

var (
	code    = regexp.MustCompile("`([^`]*)`")
	iconUse = regexp.MustCompile(`href="#i-(\w+)"`)
)

// toHTML converts what warnings and details write, so not Markdown in general.
// Names come from the job, so all of the text is escaped before any tag is added.
func toHTML(md string) template.HTML {
	const pipe = "\x00" // cell's escaped ones
	text := func(s string) string {
		s = strings.NewReplacer("&lt;", "<", pipe, "|").Replace(strings.TrimSpace(s))
		s = code.ReplaceAllStringFunc(html.EscapeString(s), func(c string) string {
			c = strings.Trim(c, "`")
			logo := ""
			if name := iconFor(c); name != "" {
				logo = `<svg class="icon" aria-hidden="true"><use href="#i-` + name + `"/></svg> `
			}
			return logo + "<code>" + c + "</code>"
		})
		for _, x := range inline {
			s = x.from.ReplaceAllString(s, x.to)
		}
		return s
	}
	var b strings.Builder
	for block := range strings.SplitSeq(strings.TrimSpace(md), "\n\n") {
		lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(block, `\|`, pipe)), "\n")
		first := lines[0]
		switch {
		case strings.HasPrefix(first, "### "):
			fmt.Fprintf(&b, "<h2>%s</h2>\n", text(first[4:]))
		case strings.HasPrefix(first, "> [!") && len(lines) > 1:
			fmt.Fprintf(&b, "<p class=\"alert %s\">%s</p>\n", strings.ToLower(strings.Trim(first, "> [!]")), text(strings.TrimPrefix(lines[1], "> ")))
		case strings.HasPrefix(first, "- "):
			b.WriteString("<ul>\n")
			for _, l := range lines {
				fmt.Fprintf(&b, "<li>%s</li>\n", text(strings.TrimPrefix(l, "- ")))
			}
			b.WriteString("</ul>\n")
		case strings.HasPrefix(first, "|") && len(lines) > 1:
			align := strings.Split(strings.Trim(lines[1], "|"), "|")
			b.WriteString("<div class=\"table\"><table>\n")
			for i, l := range lines {
				if i == 1 {
					continue
				}
				tag := "td"
				if i == 0 {
					tag = "th"
				}
				b.WriteString("<tr>")
				for n, c := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(l, "|"), "|"), "|") {
					class := ""
					if n < len(align) && strings.HasSuffix(align[n], ":") {
						class = ` class="n"`
					}
					fmt.Fprintf(&b, "<%s%s>%s</%s>", tag, class, text(c), tag)
				}
				b.WriteString("</tr>\n")
			}
			b.WriteString("</table></div>\n")
		default:
			fmt.Fprintf(&b, "<p>%s</p>\n", text(strings.Join(lines, " ")))
		}
	}
	return template.HTML(b.String())
}
