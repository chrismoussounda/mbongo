package portal

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/chrismoussounda/mbongo/internal/i18n"
	"github.com/chrismoussounda/mbongo/internal/report"
)

type clientReport struct {
	option
	Run report.Run
	URL string
}

func (p *Portal) reports(ctx context.Context, ws workspace) ([]clientReport, error) {
	var out []clientReport
	for _, o := range ws.Clients {
		operator, client, _ := strings.Cut(o.Value, " ")
		runs, err := p.journal.Runs(ctx, report.Scope{Operator: operator, Client: client})
		if err != nil {
			return nil, err
		}
		cr := clientReport{option: o, URL: "/_mbongo/report/" + url.PathEscape(operator) + "/" + url.PathEscape(client)}
		if len(runs) > 0 {
			cr.Run = runs[0]
		}
		out = append(out, cr)
	}
	return out, nil
}

func (p *Portal) newRun(w http.ResponseWriter, r *http.Request, u User) {
	operator, client, _ := strings.Cut(r.PostFormValue("client"), " ")
	if owner, ok := p.ownerOf(r.Context(), operator, client); !ok || owner != u.ID {
		p.formError(w, r, u, i18n.P("That wallet is not in your workspace."))
		return
	}
	if _, err := p.journal.NewRun(r.Context(), report.Scope{Operator: operator, Client: client}); err != nil {
		p.internal(w, err)
		return
	}
	http.Redirect(w, r, accountPath, http.StatusSeeOther)
}
