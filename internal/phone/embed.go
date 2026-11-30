package phone

import (
	"bytes"
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/i18n"
)

// Workspaces keeps a link made with a workspace token to the payments of that workspace's
// clients: numbers are shared phones.
type Workspaces interface {
	Merchants(ctx context.Context, workspace int64) (map[int64]bool, error)
}

func (s *Service) WithWorkspaces(w Workspaces) *Service {
	s.workspaces = w
	return s
}

type embedView struct {
	URL, Origin, Lang string
	Appearance, Nonce string
	Style             template.CSS
	Prompt            *prompt
	Waiting           int
}

// visible is what a link shows: the prompts on its number from its workspace's clients made while
// it lived, oldest first. Each keeps the link alive until the prompt itself expires.
func (s *Service) visible(ctx context.Context, token string) (Link, []bank.Prompt, error) {
	now := s.books.Clock().Now()
	l, err := s.store.link(ctx, token)
	if err != nil {
		return l, nil, err
	}
	var mine map[int64]bool
	if l.Workspace != 0 && s.workspaces != nil {
		if mine, err = s.workspaces.Merchants(ctx, l.Workspace); err != nil {
			return l, nil, err
		}
	}
	waiting, err := s.operators[l.Operator].Prompts(ctx, l.Number)
	if err != nil {
		return l, nil, err
	}
	until, limit := l.ExpiresAt, l.CreatedAt.Add(linkCap)
	var shown []bank.Prompt
	for _, p := range waiting {
		if (l.Workspace != 0 && !mine[p.MerchantID]) || !p.CreatedAt.Before(until) {
			continue
		}
		shown = append(shown, p)
		end := p.ExpiresAt
		if end.After(limit) {
			end = limit
		}
		if end.After(until) {
			until = end
		}
	}
	if until.After(l.ExpiresAt) {
		if err := s.store.extend(ctx, token, until); err != nil {
			return l, nil, err
		}
		l.ExpiresAt = until
	}
	if !now.Before(l.ExpiresAt) {
		return l, nil, errNoLink
	}
	return l, shown, nil
}

func (h *handler) embed(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	l, shown, err := h.visible(r.Context(), token)
	if errors.Is(err, errNoLink) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		h.internal(w, err)
		return
	}
	lang := embedLang(r, r.URL.Query().Get("lang"))
	v := embedView{URL: embedBase + token, Origin: l.Origin}
	if _, ok := i18n.Parse(r.URL.Query().Get("lang")); ok {
		v.Lang = string(lang)
	}
	if look := parseAppearance(r.URL.Query().Get("appearance")); !look.empty() {
		v.Appearance, v.Style, v.Nonce = look.String(), look.css(), styleNonce()
	}
	now := h.books.Clock().Now()
	for _, p := range shown {
		if h.isIgnored(p.ID) {
			continue
		}
		if v.Prompt != nil {
			v.Waiting++
			continue
		}
		pv := promptOf(p, operatorName(l.Operator)+" · "+l.Number, now)
		pv.Action = v.URL + "/prompts/" + url.PathEscape(p.ID)
		v.Prompt = &pv
	}
	var buf bytes.Buffer
	if err := pages[lang].ExecuteTemplate(&buf, "embed", v); err != nil {
		h.internal(w, err)
		return
	}
	header := w.Header()
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Vary", "Accept-Language")
	header.Set("Cache-Control", "no-store")
	csp := "default-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors " + l.Origin + "; object-src 'none'"
	if v.Nonce != "" {
		csp += "; style-src 'self' 'nonce-" + v.Nonce + "'"
	}
	header.Set("Content-Security-Policy", csp)
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("X-Robots-Tag", "noindex")
	_, _ = w.Write(buf.Bytes())
}

// embedAnswer answers someone else's payment as it does a decided one, so it tells nothing about it.
func (h *handler) embedAnswer(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	_, shown, err := h.visible(r.Context(), token)
	if errors.Is(err, errNoLink) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		h.internal(w, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	back := func(string) {
		q := url.Values{}
		if l, ok := i18n.Parse(r.PostFormValue("lang")); ok {
			q.Set("lang", string(l))
		}
		if look := parseAppearance(r.PostFormValue("appearance")); !look.empty() {
			q.Set("appearance", look.String())
		}
		target := embedBase + token
		if len(q) > 0 {
			target += "?" + q.Encode()
		}
		//nolint:gosec // the target is this link's own page: its token, a known language and a checked appearance
		http.Redirect(w, r, target, http.StatusSeeOther)
	}
	txID := r.PathValue("tx")
	var t *bank.Prompt
	for i := range shown {
		if shown[i].ID == txID {
			t = &shown[i]
		}
	}
	if t == nil {
		back("decided")
		return
	}
	ops := h.operators[t.Operator]
	switch r.PostFormValue("action") {
	case "approve":
		h.decide(w, r, ops, txID, true, back)
	case "refuse":
		h.decide(w, r, ops, txID, false, back)
	case "ignore":
		h.ignore(t.Transaction)
		back("ignored")
	default:
		http.Error(w, "action must be approve, refuse or ignore", http.StatusBadRequest)
	}
}

func (h *handler) embedEvents(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if _, _, err := h.visible(r.Context(), token); err != nil {
		if errors.Is(err, errNoLink) {
			http.NotFound(w, r)
		} else {
			h.internal(w, err)
		}
		return
	}
	h.stream(w, r, func(ctx context.Context) (string, error) {
		_, shown, err := h.visible(ctx, token)
		if errors.Is(err, errNoLink) {
			return "gone", nil
		}
		var b strings.Builder
		for _, p := range shown {
			b.WriteString(p.ID + ";")
		}
		return b.String(), err
	})
}

func embedLang(r *http.Request, asked string) i18n.Lang {
	if l, ok := i18n.Parse(asked); ok {
		return l
	}
	return i18n.FromRequest(r)
}
