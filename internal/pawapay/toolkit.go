package pawapay

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

type text struct {
	En string `json:"en"`
	Fr string `json:"fr"`
}

type instruction struct {
	Text     string `json:"text"`
	Template string `json:"template"`
}

type pinChannel struct {
	Type         string                   `json:"type"`
	DisplayName  text                     `json:"displayName"`
	Variables    map[string]string        `json:"variables"`
	Instructions map[string][]instruction `json:"instructions"`
}

type depositConf struct {
	MinAmount             string `json:"minAmount"`
	MaxAmount             string `json:"maxAmount"`
	AuthType              string `json:"authType"`
	PinPrompt             string `json:"pinPrompt"`
	PinPromptRevivable    bool   `json:"pinPromptRevivable"`
	PinPromptInstructions *struct {
		Channels []pinChannel `json:"channels"`
	} `json:"pinPromptInstructions,omitempty"`
	DecimalsInAmount string `json:"decimalsInAmount"`
	Status           string `json:"status"`
	CallbackURL      string `json:"callbackUrl,omitempty"`
}

// outflowConf is the shape pawaPay's schema gives payouts and refunds; its example names the limits
// minTransactionLimit and maxTransactionLimit, the schema and the sandbox's deposits minAmount and maxAmount.
type outflowConf struct {
	MinAmount        string `json:"minAmount"`
	MaxAmount        string `json:"maxAmount"`
	DecimalsInAmount string `json:"decimalsInAmount"`
	Status           string `json:"status"`
	CallbackURL      string `json:"callbackUrl,omitempty"`
}

type currencyConf struct {
	Currency       string         `json:"currency"`
	DisplayName    string         `json:"displayName"`
	OperationTypes map[string]any `json:"operationTypes"`
}

type providerConf struct {
	Provider                string         `json:"provider"`
	NameDisplayedToCustomer string         `json:"nameDisplayedToCustomer,omitempty"`
	DisplayName             string         `json:"displayName"`
	Logo                    string         `json:"logo"`
	Currencies              []currencyConf `json:"currencies"`
}

type countryConf struct {
	Country     string         `json:"country"`
	DisplayName text           `json:"displayName"`
	Prefix      string         `json:"prefix"`
	Flag        string         `json:"flag"`
	Providers   []providerConf `json:"providers"`
}

type activeConf struct {
	CompanyName            string        `json:"companyName"`
	Countries              []countryConf `json:"countries"`
	SignatureConfiguration struct {
		SignedRequestsOnly bool `json:"signedRequestsOnly"`
		SignedCallbacks    bool `json:"signedCallbacks"`
	} `json:"signatureConfiguration"`
}

var operationTypes = []string{"DEPOSIT", "PAYOUT", "REFUND"}

// activeConf answers like the sandbox for Congo, the only country Mbongo serves, with the operation
// types Mbongo runs: another country or operation type in the filters gives an empty list.
func (s *Service) activeConf(w http.ResponseWriter, r *http.Request, a Account) {
	out := activeConf{CompanyName: a.Name, Countries: []countryConf{}}
	out.SignatureConfiguration.SignedCallbacks = a.SignedCallbacks
	q := r.URL.Query()
	ops := operationTypes
	if op := q.Get("operationType"); op != "" {
		ops = slices.DeleteFunc(slices.Clone(operationTypes), func(o string) bool { return o != op })
	}
	if c := q.Get("country"); (c == "" || c == country) && len(ops) > 0 {
		cog := countryConf{Country: country, DisplayName: text{En: "Congo", Fr: "Congo"}, Prefix: "242",
			Flag: "https://static-content.pawapay.io/country_flags/cog.svg"}
		for _, p := range providers {
			confs := map[string]any{}
			for _, op := range ops {
				confs[op] = operationConf(p, op, a.CallbackURL)
			}
			cog.Providers = append(cog.Providers, providerConf{Provider: p.code, NameDisplayedToCustomer: a.Name,
				DisplayName: p.displayName, Logo: p.logo, Currencies: []currencyConf{{Currency: currency, DisplayName: "FCFA",
					OperationTypes: confs}}})
		}
		out.Countries = append(out.Countries, cog)
	}
	writeJSON(w, http.StatusOK, out)
}

func operationConf(p provider, op, callbackURL string) any {
	minAmount, maxAmount := strconv.FormatInt(p.min, 10), strconv.FormatInt(p.max, 10)
	if op != "DEPOSIT" {
		return outflowConf{MinAmount: minAmount, MaxAmount: maxAmount, DecimalsInAmount: "NONE", Status: "OPERATIONAL",
			CallbackURL: callbackURL}
	}
	conf := depositConf{MinAmount: minAmount, MaxAmount: maxAmount, AuthType: "PROVIDER_AUTH", PinPrompt: "AUTOMATIC",
		PinPromptRevivable: p.pinPromptRevivable, DecimalsInAmount: "NONE", Status: "OPERATIONAL", CallbackURL: callbackURL}
	if p.shortCode != "" {
		conf.PinPromptInstructions = &struct {
			Channels []pinChannel `json:"channels"`
		}{[]pinChannel{pinPrompt(p.shortCode)}}
	}
	return conf
}

type walletBalance struct {
	Country  string `json:"country"`
	Balance  string `json:"balance"`
	Currency string `json:"currency"`
	Provider string `json:"provider"`
}

// walletBalances lists the account's wallet at each provider, less the payouts and refunds still
// running from it, which pawaPay sets aside when it accepts them.
func (s *Service) walletBalances(w http.ResponseWriter, r *http.Request, a Account) {
	out := []walletBalance{}
	if c := r.URL.Query().Get("country"); c == "" || c == country {
		for _, p := range providers {
			n, err := s.available(r.Context(), s.store.db, p, a.ID)
			if err != nil {
				s.internal(w, r, err)
				return
			}
			out = append(out, walletBalance{Country: country, Balance: strconv.FormatInt(n, 10), Currency: currency, Provider: p.code})
		}
	}
	writeJSON(w, http.StatusOK, map[string][]walletBalance{"balances": out})
}

// pinPrompt is what the sandbox tells a payer who got no PIN prompt, for MTN.
func pinPrompt(shortCode string) pinChannel {
	return pinChannel{Type: "USSD",
		DisplayName: text{En: "Did not get a PIN prompt?", Fr: "N’avez-vous pas reçu la demande de code PIN?"},
		Variables:   map[string]string{"shortCode": shortCode},
		Instructions: map[string][]instruction{
			"en": {{"Dial " + shortCode, "Dial {{shortCode}}"}, {"Enter PIN", "Enter PIN"}},
			"fr": {{"Composez " + shortCode, "Composez {{shortCode}}"}, {"Entrez le code PIN", "Entrez le code PIN"}},
		}}
}

type problem struct {
	FailureReason failureReason `json:"failureReason"`
}

// predict strips everything but digits, then names the Congo operator from the prefix: 06 is MTN,
// anything else Airtel, as the sandbox answered.
func (s *Service) predict(w http.ResponseWriter, r *http.Request, _ Account) {
	raw, err := readBody(w, r)
	var in struct {
		PhoneNumber *string `json:"phoneNumber"`
	}
	if err != nil || json.Unmarshal(raw, &in) != nil {
		writeJSON(w, http.StatusBadRequest, problem{failureReason{"INVALID_INPUT", messageBadJSON}})
		return
	}
	if in.PhoneNumber == nil {
		writeJSON(w, http.StatusBadRequest, problem{failureReason{"MISSING_PARAMETER",
			"Request does not include the required parameter 'phoneNumber'."}})
		return
	}
	var b strings.Builder
	for _, c := range *in.PhoneNumber {
		if c >= '0' && c <= '9' {
			b.WriteRune(c)
		}
	}
	phone := b.String()
	switch {
	case phone == "":
		writeJSON(w, http.StatusBadRequest, problem{failureReason{"INVALID_PARAMETER",
			"Value for parameter 'phoneNumber' is invalid. Please consult API documentation for validation rules."}})
		return
	case !strings.HasPrefix(phone, "242"):
		writeJSON(w, http.StatusBadRequest, problem{failureReason{"INVALID_COUNTRY",
			"Country " + phone[:min(3, len(phone))] + " is not supported or has not been configured for your account."}})
		return
	}
	prov := "AIRTEL_COG"
	if strings.HasPrefix(phone[3:], "06") {
		prov = "MTN_MOMO_COG"
	}
	writeJSON(w, http.StatusOK, map[string]string{"country": country, "provider": prov, "phoneNumber": phone})
}

type publicKey struct {
	ID  string `json:"id"`
	Key string `json:"key"`
}

// publicKeys gives the key callbacks are signed with, in PEM, as pawaPay lists its keys.
func (s *Service) publicKeys(w http.ResponseWriter, r *http.Request, _ Account) {
	key, err := s.store.signingKey(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, []publicKey{{keyID, string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))}})
}
