package rota

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/professor93/rota/internal/nofigure"
)

// Claude (Anthropic) — OAuth2 with PKCE. Constants come from the production
// config block inside the Claude Code binary, not guessed.
const (
	claudeClientID    = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	claudeRedirectURI = "https://platform.claude.com/oauth/code/callback"
	claudeBeta        = "oauth-2025-04-20"
)

// ClaudeEndpoints are the vendor endpoints this provider calls, exported so
// an application can point them at a gateway or a test double. The defaults
// are the production service.
var ClaudeEndpoints = struct {
	Authorize, Token, Profile, Usage string
}{
	Authorize: "https://claude.com/cai/oauth/authorize",
	Token:     "https://platform.claude.com/v1/oauth/token",
	Profile:   "https://api.anthropic.com/api/oauth/profile",
	Usage:     "https://api.anthropic.com/api/oauth/usage",
}

// ClaudeModelsEndpoint is the API's model list, which a pasted API key is
// checked against once, at login (Paste). A variable of its own rather
// than a field of ClaudeEndpoints, whose type is published API: a field added
// there would break every program that assigns the whole struct.
var ClaudeModelsEndpoint = "https://api.anthropic.com/v1/models"

var claudeScopes = []string{
	"org:create_api_key", "user:profile", "user:inference",
	"user:sessions:claude_code", "user:mcp_servers", "user:file_upload",
}

// claudeLongScopes is all a long-lived token asks for, and it is the whole
// difference at the authorize step: permission to run inference, and none of
// the rest. That is the provider's own design — the token it hands back can
// drive Claude Code and cannot read the profile or the usage endpoint — and
// it is read from Claude Code's `setup-token`, not chosen here.
var claudeLongScopes = []string{"user:inference"}

// claudeLongSeconds is the life the exchange asks for: one year, as a JSON
// number, which is the other half of the difference. The ordinary exchange
// asks for nothing and is given eight hours.
const claudeLongSeconds = 31536000

type claudeProvider struct{}

func init() { Register(claudeProvider{}) }

func (claudeProvider) Name() string { return "claude" }

func (claudeProvider) Begin(_ context.Context) (string, map[string]string, error) {
	return claudeBegin(claudeScopes)
}

// BeginLong is the same login asking to be allowed less: inference only, so
// what comes back is a token that runs the CLI and can do nothing else with
// the account.
func (claudeProvider) BeginLong(_ context.Context) (string, map[string]string, error) {
	return claudeBegin(claudeLongScopes)
}

func claudeBegin(scopes []string) (string, map[string]string, error) {
	verifier, challenge := pkce()
	state := randB64(24)
	q := url.Values{}
	q.Set("code", "true")
	q.Set("client_id", claudeClientID)
	q.Set("response_type", "code")
	q.Set("redirect_uri", claudeRedirectURI)
	q.Set("scope", strings.Join(scopes, " "))
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("state", state)
	return ClaudeEndpoints.Authorize + "?" + q.Encode(), map[string]string{"verifier": verifier, "state": state}, nil
}

type claudeTokenResp struct {
	oauthTokenResp
	// RefreshLife is refresh_token_expires_in: how many seconds the login's
	// refresh token has left. Kept raw and read by refreshEnd, because it may
	// come as a number or as a numeric string, and a value of any other shape
	// must cost only itself, never the reply around it.
	RefreshLife jsontext.Value `json:"refresh_token_expires_in"`
	Account     *struct {
		UUID  string `json:"uuid"`
		Email string `json:"email_address"`
	} `json:"account"`
	Organization *struct {
		UUID string `json:"uuid"`
	} `json:"organization"`
}

func (r *claudeTokenResp) token() *Token {
	t := r.oauthTokenResp.token()
	if r.Account != nil && r.Account.UUID != "" {
		t.Identity = &Identity{UUID: r.Account.UUID, Email: r.Account.Email}
		if r.Organization != nil {
			t.Identity.Org = r.Organization.UUID
		}
	}
	return t
}

// A Claude login has a hard end: its refresh token works until a moment the
// provider fixes at sign-in, and after that nobody can refresh it — Claude Code
// checks it before every refresh of its own — and only a new sign-in brings the
// account back. Claude Code reckons it, read from its own code, as now plus the
// reply's refresh_token_expires_in at sign-in, or thirty days when the reply
// has none, and at each refresh of its own as the earlier of what it had and
// what the reply says, so it never moves later.
//
// The account keeps that end twice, because it means two things:
//   - claudeRefreshUntil is the end as the grant was signed in with, and it is
//     the grant's identity: it is written into the home as Claude Code's
//     refreshTokenExpiresAt, and AdoptFS tells a rotation of this login from
//     a new one by it. rota sets it at sign-in and takes it from the home, and
//     a refresh of rota's own never changes it;
//   - claudeLoginEnds is the end in effect, the earliest anything has said:
//     the sign-in, a refresh's reply, the home. It never moves later until a
//     new sign-in starts a new grant, it is never written into a home, and it
//     is what the guard, the dead reason and a listing read (LoginUntil).
//     Absent while it says no more than claudeRefreshUntil.
const (
	// claudeLoginLife is the life a sign-in is given when the reply says
	// nothing: Claude Code's own default.
	claudeLoginLife = 30 * 24 * time.Hour
	// claudeLifeCeiling is the longest life a reply is believed for. Past it
	// the number is not a life at all, and the milliseconds would not fit.
	claudeLifeCeiling = 100 * 365 * 24 * 3600
	// claudeEndNoise is how much earlier a refresh's end must be before rota
	// moves the end in effect. The reply counts whole seconds and this machine
	// adds its own milliseconds, so one end reads a moment apart from one
	// refresh to the next, and a moment is nothing to plan around.
	claudeEndNoise = time.Minute
)

// refreshEnd is when the reply says the login's refresh token ends, in unix
// ms, and whether it said: refresh_token_expires_in as a positive number of
// seconds, written as a JSON number or as a string holding one. Anything else
// is not an answer.
func (r *claudeTokenResp) refreshEnd() (int64, bool) {
	v := r.RefreshLife
	if v.Kind() == '"' {
		var s string
		if decodeLenient(v, &s) != nil {
			return 0, false
		}
		v = jsontext.Value(strings.TrimSpace(s))
	}
	if !v.IsValid() || v.Kind() != '0' {
		return 0, false
	}
	secs, err := strconv.ParseFloat(string(v), 64)
	if err != nil || secs <= 0 || secs > claudeLifeCeiling {
		return 0, false
	}
	return nowMS() + int64(secs*1000), true
}

// claudeEnded is the refusal a login past its end gets before anything is
// sent: the provider would refuse it anyway, and Claude Code would not ask.
// It is the dead-token verdict, so the account is dead with this as its reason.
func claudeEnded(a *Account) error {
	return failf(ErrDeadToken, "its login ended on %s: a Claude login lasts 30 days from sign-in; rota login %d makes a new one",
		a.LoginUntil().UTC().Format("2006-01-02 15:04 UTC"), a.ID)
}

// Complete finishes an ordinary login, and then asks the profile once what
// the account's plan is.
//
// The exchange says who logged in but not on what terms, and Claude Code
// wants both in the login it is handed: the plan decides which models it
// offers and the limits it shows, and an organisation's name is what its
// Remote Control looks for. A profile that cannot be read never fails the
// login — the token is good either way, and Claude Code asks for itself.
func (p claudeProvider) Complete(ctx context.Context, code string, state map[string]string) (*Token, error) {
	r, err := p.exchange(ctx, code, state, nil)
	if err != nil {
		return nil, err
	}
	t := r.token()
	if prof, err := readClaudeProfile(ctx, t.Access); err == nil {
		prof.into(t)
	}
	// A fresh login is a new grant, and it ends when the exchange says, or
	// thirty days from now, as Claude Code reckons a sign-in of its own. That
	// replaces the end the account remembers, which is the last grant's: it
	// goes into Claude Code's store with this login, and it is what tells a
	// rotation of this login from somebody else's. The last grant's end in
	// effect is forgotten with it (an empty value is how a token says so).
	end, ok := r.refreshEnd()
	if !ok {
		end = nowMS() + claudeLoginLife.Milliseconds()
	}
	if t.Extra == nil {
		t.Extra = map[string]string{}
	}
	t.Extra[claudeRefreshUntil] = strconv.FormatInt(end, 10)
	t.Extra[claudeLoginEnds] = ""
	t.Extra[claudeRefusedGrant] = "" // and what the home held that was refused is not this login's business
	return t, nil
}

// claudeProfile is the part of the profile endpoint's reply rota reads: who
// the token belongs to, and the plan and name of the organisation it is in.
type claudeProfile struct {
	Account *struct {
		UUID        string `json:"uuid"`
		Email       string `json:"email"`
		DisplayName string `json:"display_name"`
	} `json:"account"`
	Organization *struct {
		UUID          string `json:"uuid"`
		Name          string `json:"name"`
		Type          string `json:"organization_type"`
		RateLimitTier string `json:"rate_limit_tier"`
	} `json:"organization"`
}

func readClaudeProfile(ctx context.Context, access string) (*claudeProfile, error) {
	var p claudeProfile
	if err := getJSON(ctx, ClaudeEndpoints.Profile, access, &p, nil); err != nil {
		return nil, err
	}
	return &p, nil
}

// claudePlans maps the profile's organisation type onto the word Claude Code
// stores as subscriptionType. Anything else is left unsaid rather than
// guessed: an absent plan is one Claude Code looks up, a wrong one is a
// model list it believes.
var claudePlans = map[string]string{
	"claude_max": "max", "claude_pro": "pro", "claude_enterprise": "enterprise", "claude_team": "team",
}

// The account keeps what Claude Code's login carries beyond the tokens, so a
// login rota writes into a home later says everything the last one said.
const (
	claudeSubscription  = "subscription_type"
	claudeRateLimitTier = "rate_limit_tier"
	claudeRefreshUntil  = "refresh_token_expires_at"
	claudeLoginEnds     = "login_ends_at"
	claudeClient        = "client_id"
	claudeOrgName       = "organization_name"
	claudeDisplayName   = "display_name"
)

// into folds a profile into a fresh token: the plan for the credential
// store, the names for the identity Claude Code shows, and the identity
// itself when the exchange carried none.
func (p *claudeProfile) into(t *Token) {
	if t.Identity == nil && p.Account != nil && p.Account.UUID != "" {
		t.Identity = &Identity{UUID: p.Account.UUID, Email: p.Account.Email}
		if p.Organization != nil {
			t.Identity.Org = p.Organization.UUID
		}
	}
	set := func(k, v string) {
		if v == "" {
			return
		}
		if t.Extra == nil {
			t.Extra = map[string]string{}
		}
		t.Extra[k] = v
	}
	if o := p.Organization; o != nil {
		set(claudeSubscription, claudePlans[o.Type])
		set(claudeRateLimitTier, o.RateLimitTier)
		set(claudeOrgName, o.Name)
	}
	if p.Account != nil {
		set(claudeDisplayName, p.Account.DisplayName)
	}
}

// CompleteLong finishes a long login. One field more than the ordinary
// exchange — the life asked for — and what comes back is a token good for
// that long with no refresh anyone should keep.
func (p claudeProvider) CompleteLong(ctx context.Context, code string, state map[string]string) (*Token, error) {
	r, err := p.exchange(ctx, code, state, map[string]any{"expires_in": claudeLongSeconds})
	if err != nil {
		return nil, err
	}
	t := r.token()
	// The reply need not echo the life it granted. What was asked for is the
	// honest fallback: it is what the token was issued as, and an expiry
	// guessed too early only costs a token that still worked.
	if t.ExpiresAt == 0 {
		t.ExpiresAt = nowMS() + claudeLongSeconds*1000
	}
	// Dropped rather than stored: a refresh here belongs to a lineage
	// nothing will ever rotate, and a secret kept for no reason is a secret
	// that can leak for no reason. When that refresh would have ended goes
	// with it, unread: it is not when the account's own login ends.
	t.Refresh = ""
	return t, nil
}

// exchange is the authorization-code request both logins make. The body is
// map[string]any only because one caller adds a number to it; everything a
// provider sends is still written out in one place, where the shape of the
// request can be read at a glance.
func (claudeProvider) exchange(ctx context.Context, code string, state map[string]string, extra map[string]any) (*claudeTokenResp, error) {
	st := state["state"]
	// The callback page renders the code as "code#state"; accept either.
	if c, s, ok := strings.Cut(code, "#"); ok {
		code, st = c, s
	}
	body := map[string]any{
		"grant_type": "authorization_code", "code": code, "redirect_uri": claudeRedirectURI,
		"client_id": claudeClientID, "code_verifier": state["verifier"], "state": st,
	}
	for k, v := range extra {
		body[k] = v
	}
	var r claudeTokenResp
	err := postJSON(ctx, ClaudeEndpoints.Token, body, &r, nil)
	if err := r.verdict(err, grantCode); err != nil {
		return nil, err
	}
	return &r, nil
}

// Refresh presents the account's refresh token, unless its login has ended.
// Every refresh of a claude account comes through here, whatever asked for it,
// so this is where a login past its end is refused: nothing is sent, and the
// account is dead with the reason claudeEnded gives.
//
// A reply that says when the login ends moves the end in effect earlier when
// it is earlier, and never later; one that says nothing leaves it as it was.
// The grant's own end, its identity, is never touched here.
func (claudeProvider) Refresh(ctx context.Context, a *Account) (*Token, error) {
	if a.LoginEnded() {
		return nil, claudeEnded(a)
	}
	var r claudeTokenResp
	err := postJSON(ctx, ClaudeEndpoints.Token, map[string]string{
		"grant_type": "refresh_token", "refresh_token": a.Token.Refresh, "client_id": claudeClientID,
	}, &r, nil)
	if err := r.verdict(err, grantRefresh); err != nil {
		return nil, err
	}
	t := r.token()
	if end, ok := r.refreshEnd(); ok {
		if had := a.LoginUntil(); had.IsZero() || end < had.UnixMilli()-claudeEndNoise.Milliseconds() {
			if t.Extra == nil {
				t.Extra = map[string]string{}
			}
			t.Extra[claudeLoginEnds] = strconv.FormatInt(end, 10)
		}
	}
	return t, nil
}

func (claudeProvider) Identify(ctx context.Context, access string) (*Identity, error) {
	p, err := readClaudeProfile(ctx, access)
	if err != nil {
		return nil, err
	}
	if p.Account == nil || p.Account.UUID == "" {
		return nil, errors.New("profile carried no account uuid")
	}
	id := &Identity{UUID: p.Account.UUID, Email: p.Account.Email}
	if p.Organization != nil {
		id.Org = p.Organization.UUID
	}
	return id, nil
}

// claudeUsage mirrors the usage endpoint. Only scope.model is decoded from
// `limits`: every other field is left alone so an unexpected shape there
// cannot fail the whole reading.
//
// A figure is a pointer because Claude Code's own schema for this reply lets
// utilization be null, and a null decoded into a float64 is 0%: a window
// reported with no figure is left out (see Quota), not read as one with all
// its room left.
type claudeUsage struct {
	FiveHour *claudeWindow `json:"five_hour"`
	SevenDay *claudeWindow `json:"seven_day"`
	Limits   []struct {
		Percent  *float64 `json:"percent"`
		ResetsAt When     `json:"resets_at"`
		Scope    *struct {
			Model *struct {
				DisplayName string `json:"display_name"`
			} `json:"model"`
		} `json:"scope"`
	} `json:"limits"`
	Extra *struct {
		Enabled      bool     `json:"is_enabled"`
		UsedCredits  *float64 `json:"used_credits"`
		MonthlyLimit *float64 `json:"monthly_limit"`
		Currency     string   `json:"currency"`
	} `json:"extra_usage"`
}

// claudeWindow is one of the usage endpoint's own windows.
type claudeWindow struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    When     `json:"resets_at"`
}

// noFigure is the reading that failed because the endpoint reported windows
// and gave none of them a figure; the store backs off on it (nofigure.Err).
func noFigure(what []string) error {
	return fmt.Errorf("%w (%s), so no reading was taken", nofigure.Err, strings.Join(what, ", "))
}

func (claudeProvider) Quota(ctx context.Context, access string) (*Quota, error) {
	// Without a token the endpoint can only refuse, and asking at all tells
	// whoever watches the wire that rota runs here.
	if access == "" {
		return nil, failf(ErrReauth, "rota holds no access token for this account, so its usage is not asked")
	}
	var u claudeUsage
	if err := getJSON(ctx, ClaudeEndpoints.Usage, access, &u, map[string]string{"anthropic-beta": claudeBeta}); err != nil {
		return nil, err
	}
	// A window that is null or absent is a limit the account does not have:
	// an Ultra account has no five-hour window, a Team seat no seven-day one.
	// A window that is there with no figure is left out too, as Claude Code
	// leaves it out, and never read as 0%, which would make a spent window
	// look unspent: the windows that have a figure are the reading, so a
	// spent one still counts. A reply that leaves none with a figure is a
	// reading that failed, and the account keeps the last one it had; so is
	// one that reported the account's own windows and gave none of them a
	// figure, since a model's row alone reads the account as 0%.
	q := &Quota{}
	var without []string
	own, ownWithout := 0, 0
	for _, w := range []struct {
		key, name string
		w         *claudeWindow
	}{{"five_hour", "5h", u.FiveHour}, {"seven_day", "7d", u.SevenDay}} {
		switch {
		case w.w == nil:
		case w.w.Utilization == nil:
			without = append(without, w.key)
			ownWithout++
		default:
			q.Windows = append(q.Windows, Window{Name: w.name, Percent: *w.w.Utilization, ResetsAt: w.w.ResetsAt, Primary: w.name == "5h"})
			own++
		}
	}
	for _, l := range u.Limits {
		if l.Scope == nil || l.Scope.Model == nil || l.Scope.Model.DisplayName == "" {
			continue // unscoped limits already appear as 5h / 7d
		}
		if l.Percent == nil {
			without = append(without, "the "+l.Scope.Model.DisplayName+" window")
			continue
		}
		q.Windows = append(q.Windows, Window{Name: l.Scope.Model.DisplayName, Percent: *l.Percent, ResetsAt: l.ResetsAt, Scoped: true})
	}
	if len(q.Windows) == 0 && len(without) > 0 || own == 0 && ownWithout > 0 {
		return nil, noFigure(without)
	}
	if e := u.Extra; e != nil && e.Enabled && e.UsedCredits != nil && e.MonthlyLimit != nil {
		q.Note = fmt.Sprintf("extra usage %.2f / %.2f %s", *e.UsedCredits/100, *e.MonthlyLimit/100, e.Currency)
		q.Extra = &ExtraUsage{Used: *e.UsedCredits / 100, Limit: *e.MonthlyLimit / 100, Currency: e.Currency}
	}
	return q, nil
}

// Launch starts Claude Code on one of two routes, and claudehome.go is where
// both are described: a login of the account's own kept in home, which
// Claude Code refreshes for itself, or a token in the environment when there
// is no home to keep one in.
//
// On the first route Launch reads home before anything else — Claude Code
// may have rotated the login since — and writes the account's login there
// when the home does not already hold it. Writing is only safe while no
// Claude Code process is alive in that home, which this package cannot see;
// an application that runs several processes per home plans instead
// (StagePlan) and writes when it knows. rota's store does exactly that.
//
// On macOS Launch always takes the environment route: Claude Code keeps the
// login in a keychain item there, which this package cannot read, so it
// could not follow a rotation and would later present a spent refresh token.
// The stored route on macOS goes through StagePlan and AdoptFrom.
func (p claudeProvider) Launch(a *Account, home string) (*Command, error) {
	if !claudeStored(a, home) || !diskLoginPlatform {
		return claudeEnvCommand(a), nil
	}
	if err := p.AdoptFS(a, os.DirFS(home)); err != nil {
		return nil, err
	}
	// Adoption may have found that Claude Code blanked this very login, and
	// a dead login launches nothing — unless a long token takes over, which
	// is the environment route Plan now chooses.
	if err := launchable(a); err != nil {
		return nil, err
	}
	cmd, files, err := p.Plan(context.Background(), a, home)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if err := stageMerged(a, home, f); err != nil {
			return nil, err
		}
	}
	return cmd, nil
}

// Models are the Claude 5 family plus the aliases Claude Code resolves to
// "the latest of that line". Aliases are what people type; rota sends the
// full id so a run is reproducible even after an alias moves.
func (claudeProvider) Models() []Model { return copyModels(claudeModels) }

// claudeModels is built once. Models is called several times per run — by the
// command line, by the request check, by the form description — and
// rebuilding the table each time is pure waste; callers get a copy.
//
// The ids, labels and aliases are Claude Code 2.1.322's own, from the model
// catalog baked into it: each alias sits on the model that catalog resolves
// it to for a first-party login, and each line is listed newest first. The
// older ids stay because this list is strict, so a run that names one is
// still let through; Haiku 4.5 is among them because the table carried it.
var claudeModels = []Model{
	{ID: "claude-opus-5-5", Aliases: []string{"opus"}, Label: "Opus 5.5"},
	{ID: "claude-opus-5", Label: "Opus 5"},
	{ID: "claude-fable-5-2", Aliases: []string{"fable"}, Label: "Fable 5.2"},
	{ID: "claude-fable-5-1", Label: "Fable 5.1"},
	{ID: "claude-fable-5", Label: "Fable 5"},
	{ID: "claude-sonnet-5-5", Aliases: []string{"sonnet"}, Label: "Sonnet 5.5"},
	{ID: "claude-sonnet-5", Label: "Sonnet 5"},
	{ID: "claude-haiku-5-5", Aliases: []string{"haiku"}, Label: "Haiku 5.5"},
	{ID: "claude-haiku-4-5-20251001", Label: "Haiku 4.5"},
}

// Efforts are Claude Code's --effort levels.
func (claudeProvider) Efforts() []string {
	return []string{"low", "medium", "high", "xhigh", "max"}
}

// Defaults are deliberately mid-range: capable enough for real work,
// predictable in cost, and unaffected by the CLI changing its own default.
func (claudeProvider) Defaults() (string, string) { return "claude-opus-5-5", "high" }
