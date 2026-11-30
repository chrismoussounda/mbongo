// Package i18n gives Mbongo's pages in English or French. English text is the key: a page written
// in English needs no catalog, and a French entry that is missing falls back to the English.
package i18n

import (
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type Lang string

const (
	EN Lang = "en"
	FR Lang = "fr"
)

var Langs = []Lang{EN, FR}

const Cookie = "mbongo-lang"

const SwitchPath = "/_mbongo/lang"

func Parse(s string) (Lang, bool) {
	switch Lang(strings.ToLower(s)) {
	case EN:
		return EN, true
	case FR:
		return FR, true
	}
	return EN, false
}

func (l Lang) Other() Lang {
	if l == FR {
		return EN
	}
	return FR
}

// T translates msg, then formats it with args when there are any. A Phrase among the args is
// translated too.
func (l Lang) T(msg string, args ...any) string {
	if l == FR {
		if fr, ok := french[msg]; ok {
			msg = fr
		}
	}
	if len(args) == 0 {
		return msg
	}
	shown := make([]any, len(args))
	for i, a := range args {
		if p, ok := a.(Phrase); ok {
			a = l.T(p.Msg, p.Args...)
		}
		shown[i] = a
	}
	return fmt.Sprintf(msg, shown...)
}

// Phrase is text kept untranslated until a page shows it; its String is the English.
type Phrase struct {
	Msg  string
	Args []any
}

func P(msg string, args ...any) Phrase { return Phrase{Msg: msg, Args: args} }

func (p Phrase) String() string { return EN.T(p.Msg, p.Args...) }

// HTML translates msg, which may hold markup, and fills it with args escaped as text. Only the
// catalog's own strings are trusted as HTML.
func (l Lang) HTML(msg string, args ...any) template.HTML {
	escaped := make([]any, len(args))
	for i, a := range args {
		escaped[i] = template.HTMLEscapeString(fmt.Sprint(a))
	}
	return template.HTML(l.T(msg, escaped...)) //nolint:gosec // the catalog is ours; args are escaped
}

// FromRequest is the visitor's language for a page that has one URL for both: the cookie they
// set, else what their browser prefers, else English.
func FromRequest(r *http.Request) Lang {
	if c, err := r.Cookie(Cookie); err == nil {
		if l, ok := Parse(c.Value); ok {
			return l
		}
	}
	return fromAcceptLanguage(r.Header.Get("Accept-Language"))
}

func fromAcceptLanguage(header string) Lang {
	best, bestQ := EN, -1.0
	for _, part := range strings.Split(header, ",") {
		tag, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		primary, _, _ := strings.Cut(tag, "-")
		l, ok := Parse(primary)
		if !ok {
			continue
		}
		q := 1.0
		if v, found := strings.CutPrefix(strings.TrimSpace(params), "q="); found {
			if parsed, err := strconv.ParseFloat(v, 64); err == nil {
				q = parsed
			}
		}
		if q > bestQ {
			best, bestQ = l, q
		}
	}
	return best
}

// Funcs are the template functions a page uses: t translates, lang names the language.
func Funcs(l Lang) template.FuncMap {
	return template.FuncMap{
		"t":     func(msg string, args ...any) string { return l.T(msg, args...) },
		"th":    l.HTML,
		"tp":    func(p Phrase) string { return l.T(p.Msg, p.Args...) },
		"lang":  func() string { return string(l) },
		"other": func() string { return string(l.Other()) },
	}
}

// Sets gives a parsed template set in each language. t must have been parsed with Funcs.
func Sets(t *template.Template) map[Lang]*template.Template {
	sets := make(map[Lang]*template.Template, len(Langs))
	for _, l := range Langs {
		sets[l] = template.Must(t.Clone()).Funcs(Funcs(l))
	}
	return sets
}

func Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+SwitchPath, func(w http.ResponseWriter, r *http.Request) {
		l, ok := Parse(r.URL.Query().Get("to"))
		if !ok {
			http.Error(w, "to must be en or fr", http.StatusBadRequest)
			return
		}
		//nolint:gosec // Secure only over HTTPS, so a copy served over plain HTTP on a LAN keeps working
		http.SetCookie(w, &http.Cookie{Name: Cookie, Value: string(l), Path: "/", MaxAge: 365 * 24 * 3600,
			HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"})
		http.Redirect(w, r, back(r), http.StatusSeeOther) //nolint:gosec // back only returns a path on this site
	})
}

// back keeps the redirect on this site: a path, never another host.
func back(r *http.Request) string {
	if b := r.URL.Query().Get("back"); local(b) {
		return b
	}
	if ref, err := url.Parse(r.Referer()); err == nil && ref.Host == r.Host && local(ref.RequestURI()) {
		return ref.RequestURI()
	}
	return "/"
}

func local(p string) bool {
	return strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") && !strings.HasPrefix(p, "/\\")
}
