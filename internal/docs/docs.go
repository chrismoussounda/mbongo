// Package docs serves README.md and docs/*.md as pages of the app, in English only.
package docs

import (
	"bytes"
	_ "embed"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"

	"github.com/chrismoussounda/mbongo"
	"github.com/chrismoussounda/mbongo/internal/i18n"
	"github.com/chrismoussounda/mbongo/internal/ui"
)

const source = "https://github.com/chrismoussounda/mbongo/blob/main/"

// files is the reading order of the side menu.
var files = []string{
	"README.md",
	"docs/portal.md",
	"docs/how-it-was-built.md",
	"docs/mtn.md",
	"docs/airtel.md",
	"docs/pawapay.md",
	"docs/phone.md",
	"docs/embed.md",
	"docs/faults.md",
	"docs/report.md",
}

type Page struct {
	File, Path, Title, Description string
	Body                           template.HTML
}

func (p Page) Menu() string {
	short, _, _ := strings.Cut(p.Title, ": ")
	return short
}

//go:embed docs.html
var layout string

var pageSets = i18n.Sets(ui.Add(template.Must(template.New("docs").Funcs(i18n.Funcs(i18n.EN)).Parse(layout))))

var pages = mustLoad(mbongo.Docs)

func Paths() []string {
	out := make([]string, len(pages))
	for i, p := range pages {
		out[i] = p.Path
	}
	return out
}

func Routes(mux *http.ServeMux, version string) {
	mux.HandleFunc("GET /docs", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/docs/", http.StatusMovedPermanently)
	})
	for _, p := range pages {
		pattern := "GET " + p.Path
		if strings.HasSuffix(p.Path, "/") {
			pattern += "{$}"
		}
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("Content-Type", "text/html; charset=utf-8")
			h.Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; frame-ancestors 'none'")
			h.Set("X-Content-Type-Options", "nosniff")
			_ = pageSets[i18n.FromRequest(r)].Execute(w, struct {
				Page          Page
				Pages         []Page
				Base, Version string
				Source        string
			}{p, pages, ui.BaseURL(r), version, source + p.File})
		})
	}
}

func mustLoad(fsys fs.FS) []Page {
	paths := make(map[string]string, len(files))
	for _, f := range files {
		paths[f] = pathOf(f)
	}
	out := make([]Page, 0, len(files))
	for _, f := range files {
		body, err := fs.ReadFile(fsys, f)
		if err != nil {
			panic(err)
		}
		p, err := render(f, body, paths)
		if err != nil {
			panic(fmt.Errorf("%s: %w", f, err))
		}
		out = append(out, p)
	}
	return out
}

func pathOf(file string) string {
	if file == "README.md" {
		return "/docs/"
	}
	return "/docs/" + strings.TrimSuffix(path.Base(file), ".md")
}

func render(file string, body []byte, paths map[string]string) (Page, error) {
	md := goldmark.New(
		goldmark.WithExtensions(extension.GFM),
		goldmark.WithParserOptions(
			parser.WithAutoHeadingID(),
			parser.WithASTTransformers(util.Prioritized(links{dir: path.Dir(file), paths: paths}, 100)),
		),
	)
	doc := md.Parser().Parse(text.NewReader(body))
	var buf bytes.Buffer
	if err := md.Renderer().Render(&buf, body, doc); err != nil {
		return Page{}, err
	}
	p := Page{File: file, Path: paths[file], Body: template.HTML(buf.String())} //nolint:gosec // our own Markdown; goldmark drops raw HTML
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.Heading:
			if n.Level == 1 && p.Title == "" {
				p.Title = plain(n, body)
			}
		case *ast.Paragraph:
			if p.Description == "" {
				p.Description = summary(plain(n, body))
			}
		}
		return ast.WalkContinue, nil
	})
	return p, nil
}

// links points links between the Markdown files at their pages here, and other repository files at
// GitHub, so the files keep the relative links that work on GitHub.
type links struct {
	dir   string
	paths map[string]string
}

func (l links) Transform(doc *ast.Document, _ text.Reader, _ parser.Context) {
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if link, ok := n.(*ast.Link); ok && entering {
			link.Destination = []byte(l.resolve(string(link.Destination)))
		}
		return ast.WalkContinue, nil
	})
}

func (l links) resolve(dest string) string {
	u, err := url.Parse(dest)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Path == "" || strings.HasPrefix(u.Path, "/") {
		return dest
	}
	file := path.Join(l.dir, u.Path)
	target, ok := l.paths[file]
	if !ok {
		target = source + file
	}
	if u.Fragment != "" {
		target += "#" + u.Fragment
	}
	return target
}

func plain(n ast.Node, src []byte) string {
	var b strings.Builder
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch c := c.(type) {
		case *ast.Text:
			b.Write(c.Segment.Value(src))
			if c.SoftLineBreak() {
				b.WriteByte(' ')
			}
		case *ast.String:
			b.Write(c.Value)
		}
		return ast.WalkContinue, nil
	})
	return strings.TrimSpace(b.String())
}

// summary keeps a description under the 160 characters search results show.
func summary(s string) string {
	const max = 160
	if len(s) <= max {
		return s
	}
	cut := strings.LastIndexByte(s[:max-1], ' ')
	if cut < 0 {
		cut = max - 1
	}
	return strings.TrimRight(s[:cut], " ,.;:") + "…"
}
