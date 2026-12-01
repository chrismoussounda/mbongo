package phone_test

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/phone"
)

type workspaces map[int64]map[int64]bool

func (w workspaces) Merchants(_ context.Context, workspace int64) (map[int64]bool, error) {
	return w[workspace], nil
}

func (e *env) link(workspace int64) string {
	e.t.Helper()
	path, _, err := e.svc.NewLink(e.ctx, phone.Link{Workspace: workspace, Operator: bank.MTN, Number: number,
		Origin: "https://kitemo.example"})
	if err != nil {
		e.t.Fatal(err)
	}
	return path
}

func (e *env) collectFor(merchant string, window time.Duration) bank.Transaction {
	e.t.Helper()
	e.seq++
	t, err := e.books.Request(e.ctx, bank.Request{Kind: bank.Collection, Operator: bank.MTN, Merchant: merchant,
		Phone: number, Amount: 100, Currency: "XAF", PartnerRef: "ref-" + string(rune('a'+e.seq)), Window: window})
	if err != nil {
		e.t.Fatal(err)
	}
	return t
}

func (e *env) merchant(name string) int64 {
	e.t.Helper()
	a, err := e.books.OpenMerchant(e.ctx, bank.MTN, name, "XAF", 0)
	if err != nil {
		e.t.Fatal(err)
	}
	return a.ID
}

func TestAnEmbedShowsAndAnswersOnlyItsWorkspacesPrompts(t *testing.T) {
	e := setup(t)
	mine := e.merchant("kitemo")
	e.merchant("someone")
	e.svc.WithWorkspaces(workspaces{1: {mine: true}})
	link := e.link(1)
	theirs := e.collectFor("someone", 0)
	own := e.collectFor("kitemo", 0)

	r := e.get(link)
	if r.status != http.StatusOK || !strings.Contains(r.body, link+"/prompts/"+own.ID) || strings.Contains(r.body, theirs.ID) {
		t.Fatalf("the workspace's own prompt only: %d\n%s", r.status, r.body)
	}
	if csp := r.header.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors https://kitemo.example;") ||
		r.header.Get("Referrer-Policy") != "no-referrer" || r.header.Get("X-Robots-Tag") != "noindex" {
		t.Errorf("headers: %v", r.header)
	}
	if strings.Contains(r.body, "Balance") || strings.Contains(r.body, "History") {
		t.Errorf("the embed shows more than the prompt:\n%s", r.body)
	}

	r = e.post(link+"/prompts/"+theirs.ID, url.Values{"action": {"approve"}})
	if r.status != http.StatusSeeOther || r.location != link || e.status(theirs.ID) != bank.Pending {
		t.Errorf("someone else's prompt: %d %s %s", r.status, r.location, e.status(theirs.ID))
	}
	r = e.do(http.MethodPost, link+"/prompts/"+own.ID, url.Values{"action": {"approve"}},
		map[string]string{"Sec-Fetch-Site": "cross-site"})
	if r.status != http.StatusForbidden || e.status(own.ID) != bank.Pending {
		t.Errorf("a cross-site answer: %d %s", r.status, e.status(own.ID))
	}
	r = e.post(link+"/prompts/"+own.ID, url.Values{"action": {"approve"}, "lang": {"fr"}})
	if r.status != http.StatusSeeOther || r.location != link+"?lang=fr" || e.status(own.ID) != bank.Successful {
		t.Errorf("its own prompt: %d %s %s", r.status, r.location, e.status(own.ID))
	}
	if r := e.get(r.location); strings.Contains(r.body, `class="ussd"`) || strings.Contains(r.body, "Paiement accepté") {
		t.Errorf("after the answer:\n%s", r.body)
	}

	later := e.collectFor("kitemo", 0)
	r = e.post(link+"/prompts/"+later.ID, url.Values{"action": {"ignore"}})
	if r.status != http.StatusSeeOther || r.location != link || e.status(later.ID) != bank.Pending {
		t.Errorf("ignored: %d %s %s", r.status, r.location, e.status(later.ID))
	}
	if r := e.get(r.location); strings.Contains(r.body, `class="ussd"`) || strings.Contains(r.body, `role="status"`) {
		t.Errorf("after ignoring:\n%s", r.body)
	}

	if r := e.get(e.link(0)); !strings.Contains(r.body, theirs.ID) {
		t.Errorf("an admin link shows every client's prompt:\n%s", r.body)
	}
	if r := e.get(e.link(2)); r.status != http.StatusOK || strings.Contains(r.body, theirs.ID) {
		t.Errorf("a workspace without clients: %d\n%s", r.status, r.body)
	}
	if r := e.get("/_mbongo/embed/nope"); r.status != http.StatusNotFound {
		t.Errorf("an unknown link: %d", r.status)
	}
}

func TestAnEmbedLivesAsLongAsThePromptsItShows(t *testing.T) {
	e := setup(t)
	link := e.link(0)
	e.clock.Advance(4 * time.Minute)
	tx := e.collectFor("acme", 0)
	e.clock.Advance(4 * time.Minute)
	if r := e.get(link); r.status != http.StatusOK || !strings.Contains(r.body, tx.ID) {
		t.Fatalf("past its own five minutes, with a prompt: %d", r.status)
	}
	e.clock.Advance(time.Minute)
	if r := e.get(link); r.status != http.StatusNotFound {
		t.Fatalf("once the prompt expired: %d", r.status)
	}

	late := e.link(0)
	e.clock.Advance(5 * time.Minute)
	e.collectFor("acme", 0)
	if r := e.get(late); r.status != http.StatusNotFound {
		t.Errorf("a prompt made after the link ended: %d", r.status)
	}

	capped := e.link(0)
	e.collectFor("acme", 30*24*time.Hour)
	e.clock.Advance(24*time.Hour - time.Second)
	if r := e.get(capped); r.status != http.StatusOK || !strings.Contains(r.body, "No time limit") {
		t.Fatalf("a prompt without a time limit: %d", r.status)
	}
	e.clock.Advance(time.Second)
	if r := e.get(capped); r.status != http.StatusNotFound {
		t.Errorf("after 24 hours: %d", r.status)
	}
}

func TestAnEmbedSpeaksTheLanguageItIsGiven(t *testing.T) {
	e := setup(t)
	link := e.link(0)
	e.collectFor("acme", 0)
	r := e.get(link + "?lang=fr")
	if !strings.Contains(r.body, `lang="fr"`) || !strings.Contains(r.body, "Accepter") ||
		!strings.Contains(r.body, `name="lang" value="fr"`) {
		t.Errorf("?lang=fr:\n%s", r.body)
	}
	r = e.do(http.MethodGet, link, nil, map[string]string{"Accept-Language": "fr-CG,fr;q=0.9"})
	if !strings.Contains(r.body, "Accepter") || strings.Contains(r.body, `name="lang"`) {
		t.Errorf("Accept-Language:\n%s", r.body)
	}
}

func TestAnEmbedTakesOnlyTheAppearanceItCanCheck(t *testing.T) {
	e := setup(t)
	link := e.link(0)
	own := e.collectFor("acme", 0)
	asked := `{"theme":"dark","variables":{"colorPrimary":"#7c3aed","colorBackground":"rgb(200 30 40)",` +
		`"fontFamily":"Inter, sans-serif","borderRadius":"4px","colorText":"red;}body{display:none",` +
		`"colorSuccess":"url(https://evil.example/x.png)","fontSize":"40px"}}`
	r := e.get(link + "?appearance=" + url.QueryEscape(asked))
	nonce := regexp.MustCompile(`<style nonce="([^"]+)">`).FindStringSubmatch(r.body)
	if nonce == nil || !strings.Contains(r.header.Get("Content-Security-Policy"), "style-src 'self' 'nonce-"+nonce[1]+"'") {
		t.Fatalf("no style allowed by its nonce: %v\n%s", r.header, r.body)
	}
	for _, want := range []string{"color-scheme:dark", "--accent:#7c3aed", "--screen:rgb(200 30 40)",
		"--font:Inter, sans-serif", "--radius:4px"} {
		if !strings.Contains(r.body, want) {
			t.Errorf("missing %q:\n%s", want, r.body)
		}
	}
	for _, bad := range []string{"display:none", "evil.example", "40px", "--ink:"} {
		if strings.Contains(r.body, bad) {
			t.Errorf("kept %q:\n%s", bad, r.body)
		}
	}
	kept := regexp.MustCompile(`name="appearance" value="([^"]+)"`).FindStringSubmatch(r.body)
	if kept == nil {
		t.Fatalf("the form does not keep the appearance:\n%s", r.body)
	}
	checked := html.UnescapeString(kept[1])
	// frame.js starts from it when the page recolours the frame in place.
	if !strings.Contains(r.body, `data-appearance="`+kept[1]+`"`) {
		t.Errorf("the page does not carry the appearance for frame.js:\n%s", r.body)
	}
	r = e.post(link+"/prompts/"+own.ID, url.Values{"action": {"approve"}, "appearance": {checked}})
	if r.location != link+"?appearance="+url.QueryEscape(checked) {
		t.Errorf("after an answer: %s", r.location)
	}

	r = e.get(link + "?appearance=" + url.QueryEscape(`{"theme":"neon"`))
	if strings.Contains(r.body, "<style") || strings.Contains(r.header.Get("Content-Security-Policy"), "style-src") {
		t.Errorf("a broken appearance:\n%v\n%s", r.header, r.body)
	}
}

func TestAnEmbedSaysWhenItsPromptsChange(t *testing.T) {
	e := setup(t)
	link := e.link(0)
	if r := e.get("/_mbongo/embed/nope/events"); r.status != http.StatusNotFound {
		t.Errorf("an unknown link: %d", r.status)
	}
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.server.URL+link+"/events", nil)
	res, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("events: %d %v", res.StatusCode, res.Header)
	}
	lines := make(chan string, 16)
	go func() {
		buf := make([]byte, 512)
		for {
			n, err := res.Body.Read(buf)
			for _, l := range strings.Split(string(buf[:n]), "\n") {
				if l != "" && !strings.HasPrefix(l, ":") {
					lines <- l
				}
			}
			if err != nil {
				close(lines)
				return
			}
		}
	}()
	e.collectFor("acme", 0)
	select {
	case l := <-lines:
		if l != "event: change" {
			t.Fatalf("after a new prompt: %q", l)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no event for a new prompt")
	}
}

func TestTheEmbedScriptsTalkOnlyToTheLinksOrigin(t *testing.T) {
	e := setup(t)
	r := e.get("/_mbongo/embed.js")
	if r.status != http.StatusOK || !strings.Contains(r.header.Get("Content-Type"), "javascript") ||
		!strings.Contains(r.body, "event.origin !== src.origin") || !strings.Contains(r.body, "event.source !== frame.contentWindow") {
		t.Fatalf("embed.js: %d %v\n%s", r.status, r.header, r.body)
	}
	r = e.get("/_mbongo/phone/static/frame.js")
	if r.status != http.StatusOK || !strings.Contains(r.body, "main.dataset.origin);") {
		t.Fatalf("frame.js: %d\n%s", r.status, r.body)
	}
	if r := e.get(e.link(0)); !strings.Contains(r.body, `data-origin="https://kitemo.example"`) ||
		!strings.Contains(r.body, `<script src="/_mbongo/phone/static/frame.js">`) {
		t.Errorf("the embed page:\n%s", r.body)
	}
}
