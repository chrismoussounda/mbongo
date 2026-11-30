package phone

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"html/template"
	"regexp"
	"slices"
	"strings"
)

// appearance lets the app match the frame to its own page. Each value is checked against a narrow
// pattern before it reaches the page's CSS: the rest is dropped, never escaped.
type appearance struct {
	Theme     string            `json:"theme,omitempty"`
	Variables map[string]string `json:"variables,omitempty"`
}

var appearanceProps = map[string]string{
	"colorPrimary":    "--accent",
	"colorBackground": "--screen",
	"colorText":       "--ink",
	"fontFamily":      "--font",
	"borderRadius":    "--radius",
}

var (
	colorValue  = regexp.MustCompile(`^(#([0-9a-fA-F]{3,4}|[0-9a-fA-F]{6}|[0-9a-fA-F]{8})|(rgba?|hsla?)\(([0-9.,%/ ]|deg){1,60}\))$`)
	fontValue   = regexp.MustCompile(`^[A-Za-z0-9 ,-]{1,100}$`)
	radiusValue = regexp.MustCompile(`^[0-9]{1,2}(\.[0-9]{1,2})?px$`)
)

func parseAppearance(raw string) appearance {
	var in, out appearance
	if raw == "" || len(raw) > 1024 || json.Unmarshal([]byte(raw), &in) != nil {
		return out
	}
	if in.Theme == "light" || in.Theme == "dark" {
		out.Theme = in.Theme
	}
	for name, v := range in.Variables {
		if _, ok := appearanceProps[name]; !ok || !appearanceValue(name, v) {
			continue
		}
		if out.Variables == nil {
			out.Variables = map[string]string{}
		}
		out.Variables[name] = v
	}
	return out
}

func appearanceValue(name, v string) bool {
	switch name {
	case "fontFamily":
		return fontValue.MatchString(v)
	case "borderRadius":
		return radiusValue.MatchString(v)
	default:
		return colorValue.MatchString(v)
	}
}

func (a appearance) empty() bool { return a.Theme == "" && len(a.Variables) == 0 }

func (a appearance) String() string {
	if a.empty() {
		return ""
	}
	b, _ := json.Marshal(a)
	return string(b)
}

func (a appearance) css() template.CSS {
	if a.empty() {
		return ""
	}
	var b strings.Builder
	b.WriteString(":root{")
	if a.Theme != "" {
		b.WriteString("color-scheme:" + a.Theme + ";")
	}
	names := make([]string, 0, len(a.Variables))
	for name := range a.Variables {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		b.WriteString(appearanceProps[name] + ":" + a.Variables[name] + ";")
	}
	b.WriteString("}")
	//nolint:gosec // every value matched its pattern in parseAppearance
	return template.CSS(b.String())
}

func styleNonce() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
