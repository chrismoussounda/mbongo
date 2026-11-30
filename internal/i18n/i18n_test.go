package i18n

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestTranslatesAndFallsBackToEnglish(t *testing.T) {
	if got := FR.T("Home"); got != "Accueil" {
		t.Errorf("FR Home = %q", got)
	}
	if got := FR.T("not in the catalog %d", 3); got != "not in the catalog 3" {
		t.Errorf("fallback = %q", got)
	}
	if got := EN.T("Home"); got != "Home" {
		t.Errorf("EN Home = %q", got)
	}
}

func TestPicksTheLanguage(t *testing.T) {
	for header, want := range map[string]Lang{
		"":                        EN,
		"fr-FR,fr;q=0.9,en;q=0.8": FR,
		"en-GB,en;q=0.9,fr;q=0.8": EN,
		"de-DE,de;q=0.9,fr;q=0.5": FR,
		"de-DE":                   EN,
		"en;q=0.3, fr-CG;q=0.7":   FR,
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Accept-Language", header)
		if got := FromRequest(r); got != want {
			t.Errorf("Accept-Language %q: %s, want %s", header, got, want)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Language", "fr")
	r.AddCookie(&http.Cookie{Name: Cookie, Value: "en"})
	if got := FromRequest(r); got != EN {
		t.Errorf("the cookie should win over the browser, got %s", got)
	}
}

func TestSwitchSetsTheCookieAndStaysOnTheSite(t *testing.T) {
	mux := http.NewServeMux()
	Routes(mux)
	for target, want := range map[string]string{
		SwitchPath + "?to=fr&back=/_mbongo/report/%3Frun%3D2": "/_mbongo/report/?run=2",
		SwitchPath + "?to=fr&back=//evil.example/":            "/",
		SwitchPath + "?to=fr&back=https://evil.example/":      "/",
		SwitchPath + "?to=fr&back=/%5Cevil.example":           "/",
		SwitchPath + "?to=en":                                 "/",
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != want {
			t.Errorf("%s: %d to %q, want %q", target, rec.Code, rec.Header().Get("Location"), want)
		}
		if !strings.HasPrefix(rec.Header().Get("Set-Cookie"), Cookie+"=") {
			t.Errorf("%s: no cookie", target)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, SwitchPath+"?to=de", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("unknown language: %d", rec.Code)
	}
}

// Every text a template or a Phrase translates has a French entry, so a page never shows English by accident.
func TestEveryTemplateTextHasAFrenchEntry(t *testing.T) {
	phrase := regexp.MustCompile(`i18n\.P\(("(?:[^"\\]|\\.)*")`)
	call := regexp.MustCompile(`\{\{-?\s*th?\s+("(?:[^"\\]|\\.)*")`)
	root := filepath.Join("..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		pattern := call
		switch {
		case strings.HasSuffix(path, ".html"):
		case strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go"):
			pattern = phrase
		default:
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range pattern.FindAllStringSubmatch(string(body), -1) {
			msg, err := strconv.Unquote(m[1])
			if err != nil {
				t.Errorf("%s: %s: %v", path, m[1], err)
				continue
			}
			if _, ok := french[msg]; !ok {
				t.Errorf("%s: no French for %q", path, msg)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
