package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/fernandoduro/bingofuel/internal/config"
	"github.com/fernandoduro/bingofuel/internal/model"
)

// grokBillingURL is the request the official Grok CLI's /usage panel makes
// (xai-org/grok-build, extensions/billing.rs: GET {cli-chat-proxy}/v1/billing?format=credits,
// which forwards to GetGrokCreditsConfig). Undocumented: docs.x.ai has no
// consumer-subscription usage route. The call reports the shared pool and
// does not invoke a model. The CLI adds subscription_tier from a separate
// settings fetch, so this body often has no plan name.
const grokBillingURL = "https://cli-chat-proxy.grok.com/v1/billing?format=credits"

// grokTokenAuth is GrokComConfig's token header (X-XAI-Token-Auth). The CLI
// sends it on every proxy call, including billing.
const grokTokenAuth = "xai-grok-cli"

// grokTokenTTL is the lifetime the CLI assumes when auth.json has no expires_at.
const grokTokenTTL = 30 * 24 * time.Hour

type Grok struct {
	Cfg config.Grok
	// URL overrides the billing endpoint in tests.
	URL string
}

func (Grok) ID() string            { return "grok" }
func (Grok) Title() string         { return "Grok" }
func (Grok) Color() string         { return "#A3A3A3" }
func (Grok) Local() bool           { return false }
func (c Grok) Selection() []string { return c.Cfg.Meters }

func (c Grok) home() string {
	if c.Cfg.Home != "" {
		return config.Expand(c.Cfg.Home)
	}
	if d := os.Getenv("GROK_HOME"); d != "" {
		return d
	}
	return filepath.Join(homeDir(), ".grok")
}

// grokCred is the slice of auth.json this provider is willing to read.
// refresh_token, email and the rest of the CLI's record are never unmarshaled.
type grokCred struct {
	Key        string `json:"key"`
	AuthMode   string `json:"auth_mode"`
	CreateTime string `json:"create_time"`
	UserID     string `json:"user_id"`
	ExpiresAt  string `json:"expires_at"`
	Issuer     string `json:"oidc_issuer"`
}

func (c Grok) CredentialSource() (string, error) {
	_, _, err := c.token(time.Now())
	return filepath.Join(c.home(), "auth.json"), err
}

// token returns a grok.com session key. It never refreshes: refresh tokens
// rotate, and writing auth.json behind the CLI's back can log it out.
func (c Grok) token(now time.Time) (key, userID string, err error) {
	path := filepath.Join(c.home(), "auth.json")
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return "", "", errf(model.StatusNotConfigured, "no Grok login found at %s", path)
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil || len(raw) == 0 {
		return "", "", errf(model.StatusNotConfigured, "no Grok login found at %s", path)
	}
	scopes := make([]string, 0, len(raw))
	for scope := range raw {
		scopes = append(scopes, scope)
	}
	sort.Strings(scopes)

	var fresh []grokCred
	expired, apiKey, legacy := false, false, false
	for _, scope := range scopes {
		var cr grokCred
		if json.Unmarshal(raw[scope], &cr) != nil || cr.Key == "" {
			continue
		}
		switch cr.AuthMode {
		case "api_key":
			apiKey = true
			continue
		case "web_login", "grok":
			// Pre-OIDC logins are ignored by the CLI's own auth lookup.
			legacy = true
			continue
		case "oidc", "external":
			if !grokSession(scope, cr) {
				continue
			}
		default:
			continue
		}
		exp, known := grokExpiry(cr)
		if known && !now.Before(exp) {
			expired = true
			continue
		}
		fresh = append(fresh, cr)
	}
	if len(fresh) > 0 {
		// Several grok.com logins: use the one that stays valid longest.
		// fresh is in scope order, so an undated login loses to any dated one
		// and otherwise the earliest scope wins.
		best := fresh[0]
		bestExp, bestKnown := grokExpiry(best)
		for _, cr := range fresh[1:] {
			exp, known := grokExpiry(cr)
			if !known {
				continue
			}
			if !bestKnown || exp.After(bestExp) {
				best, bestExp, bestKnown = cr, exp, true
			}
		}
		return best.Key, grokUserID(best.UserID), nil
	}
	switch {
	case expired:
		return "", "", errf(model.StatusAuthExpired, "Grok login expired: run grok to refresh it")
	case apiKey:
		return "", "", errf(model.StatusNotConfigured, "%s has an API-key login, which has no subscription windows: run grok login", path)
	case legacy:
		return "", "", errf(model.StatusNotConfigured, "%s has a legacy login that cannot read subscription usage: run grok login", path)
	default:
		return "", "", errf(model.StatusNotConfigured, "no grok.com login found in %s: run grok login", path)
	}
}

// grokSession reports whether this entry is a first-party grok.com login.
// The CLI's billing call requires is_xai_auth: OIDC or an external provider
// whose issuer is an xAI host. API keys and customer-IdP sessions are not.
func grokSession(scope string, cr grokCred) bool {
	if isXAIIssuer(cr.Issuer) {
		return true
	}
	return cr.Issuer == "" && strings.HasPrefix(scope, "https://auth.x.ai")
}

func grokUserID(s string) string {
	if s == "" || len(s) > 128 || strings.ContainsAny(s, " \t\r\n") {
		return ""
	}
	return s
}

func isXAIIssuer(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "x.ai" || strings.HasSuffix(h, ".x.ai")
}

// grokExpiry is when the access token should stop being sent. expires_at is
// the CLI's source of truth; a JWT exp claim only pulls that earlier, so a
// token we already know is dead is never sent. Absent both, the CLI's 30-day
// fallback from create_time applies. ok is false when nothing dates the token.
func grokExpiry(cr grokCred) (time.Time, bool) {
	exp := parseRFC3339(cr.ExpiresAt)
	if jwt := jwtExp(cr.Key); !jwt.IsZero() && (exp.IsZero() || jwt.Before(exp)) {
		exp = jwt
	}
	if !exp.IsZero() {
		return exp, true
	}
	if created := parseRFC3339(cr.CreateTime); !created.IsZero() {
		return created.Add(grokTokenTTL), true
	}
	return time.Time{}, false
}

func parseRFC3339(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

func (c Grok) Fetch(ctx context.Context, now time.Time) (model.Group, error) {
	g := model.Group{ID: c.ID(), Title: c.Title(), Color: c.Color()}
	key, userID, err := c.token(now)
	if err != nil {
		return g, err
	}
	endpoint := c.URL
	if endpoint == "" {
		endpoint = grokBillingURL
	}
	headers := map[string]string{
		"Authorization":         "Bearer " + key,
		"X-XAI-Token-Auth":      grokTokenAuth,
		"x-grok-client-version": cliVersion("grok", "0.1.0"),
	}
	if userID != "" {
		// The CLI sends the id from auth.json. It is not stored afterwards.
		headers["x-userid"] = userID
	}
	body, _, err := get(ctx, endpoint, headers, "Grok")
	if err != nil {
		if s, _ := StatusOf(err); s == model.StatusAuthExpired {
			return g, errf(model.StatusAuthExpired, "Grok rejected the login: run grok to refresh it")
		}
		return g, err
	}
	m, err := decode(body, "Grok")
	if err != nil {
		return g, err
	}
	g.Plan, g.Meters, g.Details = parseGrok(m)
	if len(g.Meters) == 0 {
		return g, errf(model.StatusPlanLapsed, "Grok reported no usage window. If this Grok login is covered by a Cursor plan, that limit is the Cursor ring")
	}
	applySelection(g.Meters, c.Cfg.Meters)
	return g, nil
}

// parseGrok copies only the shared usage pool, its reset, and a few billing
// figures. auth.json fields that a proxy might echo (email, ids, history)
// are not read. Product rows are a breakdown of that one pool, not extra limits.
func parseGrok(m map[string]any) (string, []model.Meter, []model.Detail) {
	plan := grokPlan(str(pick(m, "subscription_tier", "subscriptionTier")))
	cfg := obj(pick(m, "config"))
	if cfg == nil {
		return plan, nil, nil
	}
	var meters []model.Meter
	rawPct := pick(cfg, "creditUsagePercent", "credit_usage_percent")
	if pct, ok := num(rawPct); ok {
		id, label, resets := grokWindow(cfg)
		meters = append(meters, model.Meter{
			ID: id, Kind: model.KindWindow, Label: label, Percent: clampPct(pct), ResetsAt: resets,
		})
	} else if rawPct != nil {
		// Present but not a number: don't pretend that is zero.
	} else if meter, ok := grokLegacyMeter(cfg); ok {
		meters = append(meters, meter)
	} else if meter, ok := grokOmittedPercent(cfg); ok {
		meters = append(meters, meter)
	}
	return plan, meters, grokDetails(cfg)
}

// grokOmittedPercent is what the Grok CLI shows for a credits config that has
// a usage period and no creditUsagePercent. credit_balance_from_config maps
// that absence to 0: proto3 JSON leaves a zero percent out. A config with no
// period is not a window. Grok drawn from a Cursor plan has no grok.com pool,
// and that limit stays on the Cursor provider.
func grokOmittedPercent(cfg map[string]any) (model.Meter, bool) {
	if obj(pick(cfg, "currentPeriod", "current_period")) == nil {
		return model.Meter{}, false
	}
	id, label, resets := grokWindow(cfg)
	if id == "usage" && resets == nil {
		return model.Meter{}, false
	}
	return model.Meter{ID: id, Kind: model.KindWindow, Label: label, Percent: 0, ResetsAt: resets}, true
}

func grokWindow(cfg map[string]any) (id, label string, resets *time.Time) {
	id, label = "usage", "Usage"
	period := obj(pick(cfg, "currentPeriod", "current_period"))
	if period != nil {
		if named, name := periodNames(str(pick(period, "type"))); named != "" {
			id, label = named, name
		} else {
			id, label = inferPeriod(parseTime(pick(period, "start")), parseTime(pick(period, "end")))
		}
		resets = parseTime(pick(period, "end"))
	}
	if resets == nil {
		resets = parseTime(pick(cfg, "billingPeriodEnd", "billing_period_end"))
	}
	return id, label, resets
}

func periodNames(kind string) (id, label string) {
	u := strings.ToUpper(kind)
	switch {
	case strings.Contains(u, "WEEK"):
		return "weekly", "Weekly"
	case strings.Contains(u, "MONTH"):
		return "monthly", "Monthly"
	default:
		return "", ""
	}
}

func inferPeriod(start, end *time.Time) (string, string) {
	if start == nil || end == nil || !end.After(*start) {
		return "usage", "Usage"
	}
	secs := end.Sub(*start).Seconds()
	if secs >= 6*24*3600 && secs <= 8*24*3600 {
		return "weekly", "Weekly"
	}
	if secs >= 27*24*3600 && secs <= 32*24*3600 {
		return "monthly", "Monthly"
	}
	if id, label := windowLabel(secs); id != "" {
		return id, label
	}
	return "usage", "Usage"
}

// grokLegacyMeter is the deprecated monthly included-budget shape, used only
// when creditUsagePercent is absent. Amounts are USD cents.
func grokLegacyMeter(cfg map[string]any) (model.Meter, bool) {
	limit, okL := centUSD(pick(cfg, "monthlyLimit", "monthly_limit"))
	used, okU := centUSD(pick(cfg, "used"))
	if !okL || !okU || limit <= 0 || used < 0 {
		return model.Meter{}, false
	}
	return model.Meter{
		ID: "monthly", Kind: model.KindWindow, Label: "Monthly",
		Percent:  clampPct(used / limit * 100),
		ResetsAt: parseTime(pick(cfg, "billingPeriodEnd", "billing_period_end")),
	}, true
}

func grokDetails(cfg map[string]any) []model.Detail {
	var details []model.Detail
	if usd, ok := centUSD(pick(cfg, "prepaidBalance", "prepaid_balance")); ok && usd > 0 {
		details = append(details, model.Detail{Label: "Extra credits", Value: fmt.Sprintf("%.2f USD", usd)})
	}
	if cap, ok := centUSD(pick(cfg, "onDemandCap", "on_demand_cap")); ok && cap > 0 {
		used, okU := centUSD(pick(cfg, "onDemandUsed", "on_demand_used"))
		if !okU {
			used = 0 // proto3 omits a zero cent
		}
		if used >= 0 {
			details = append(details, model.Detail{Label: "On-demand", Value: fmt.Sprintf("%.2f of %.2f USD", used, cap)})
		}
	}
	if line := grokProducts(cfg); line != "" {
		details = append(details, model.Detail{Label: "By product", Value: line})
	}
	return details
}

func grokProducts(cfg map[string]any) string {
	type row struct{ label, text string }
	var rows []row
	for _, raw := range list(pick(cfg, "productUsage", "product_usage")) {
		item := obj(raw)
		pct, ok := num(pick(item, "usagePercent", "usage_percent"))
		if !ok || pct < 0 || pct > 100 || math.IsInf(pct, 0) {
			continue
		}
		label := grokProduct(str(pick(item, "product")))
		if label == "" {
			continue
		}
		rows = append(rows, row{label, fmt.Sprintf("%s %s%%", label, pctText(pct))})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].label < rows[j].label })
	parts := make([]string, len(rows))
	for i, r := range rows {
		parts[i] = r.text
	}
	return strings.Join(parts, ", ")
}

func grokProduct(name string) string {
	n := strings.TrimPrefix(name, "PRODUCT_")
	n = strings.TrimPrefix(n, "GROK_")
	n = strings.TrimPrefix(n, "Grok")
	n = strings.Trim(n, "_- ")
	if n == "" {
		return ""
	}
	return titleWords(n)
}

func pctText(p float64) string {
	if math.Abs(p-math.Round(p)) < 0.05 {
		return fmt.Sprintf("%.0f", math.Round(p))
	}
	return strconv.FormatFloat(p, 'f', 1, 64)
}

// grokPlan keeps a short tier label. Anything that looks like an account
// field (an address, a path, a long blob) is dropped.
func grokPlan(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 40 || strings.ContainsAny(s, "@/\\") {
		return ""
	}
	for _, r := range s {
		if r > unicode.MaxASCII || (!unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(" +-.", r)) {
			return ""
		}
	}
	return s
}

// centUSD reads a proto3 Cent ({"val": n} or {"val": "n"}). An empty object
// is a zero that was omitted by proto3 JSON. Missing values are not zero.
func centUSD(v any) (float64, bool) {
	o := obj(v)
	if o == nil {
		return 0, false
	}
	raw, present := o["val"]
	if !present {
		if len(o) == 0 {
			return 0, true
		}
		return 0, false
	}
	if n, ok := num(raw); ok && !math.IsNaN(n) && !math.IsInf(n, 0) {
		return n / 100, true
	}
	if s := str(raw); s != "" {
		n, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, false
		}
		return n / 100, true
	}
	return 0, false
}

func pick(m map[string]any, keys ...string) any {
	if m == nil {
		return nil
	}
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return v
		}
	}
	return nil
}
