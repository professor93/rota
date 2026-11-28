package tui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/professor93/rota/api"
	"github.com/professor93/rota/internal/fakecli"
	rota "github.com/professor93/rota/lib"
)

// The goldens here are drawn from a throwaway store, through the real API
// served in this process as the local TUI serves it, over HTTP: what the
// person sees is what the store holds, the API says and the TUI makes of
// it, with nothing faked in between. The clock is fixed, for the TUI and
// for the store alike, so no reading is stale, no token due and no reset
// past, and nothing is read from a provider.

// storeGoldenDoc is the store's accounts.json: the design's three accounts.
// work is at 62% and 21% under its own threshold of 75, its login ending in
// 20 days; home at 12% and 7%; and a dead codex account, whose usage rota
// does not read. Every time is counted from now.
func storeGoldenDoc(t *testing.T, now time.Time) string {
	t.Helper()
	ms := func(d time.Duration) int64 { return now.Add(d).UnixMilli() }
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	type win = map[string]any
	doc := map[string]any{"nextId": 4, "ordered": true, "accounts": []map[string]any{
		{"id": 1, "provider": "claude", "email": "work@example.com", "uuid": "u1", "order": 1, "threshold": 75,
			"token": map[string]any{"accessToken": "tok-1", "refreshToken": "ref-1", "expiresAt": ms(8 * time.Hour)},
			"extra": map[string]string{"refresh_token_expires_at": strconv.FormatInt(ms(20*24*time.Hour), 10)},
			"quota": map[string]any{"windows": []win{
				{"name": "5h", "percent": 62, "resetsAt": at(time.Hour + 3*time.Minute), "primary": true},
				{"name": "7d", "percent": 21, "resetsAt": at(4*24*time.Hour + 2*time.Hour)},
			}},
			"quotaAt": ms(-2 * time.Minute)},
		{"id": 2, "provider": "claude", "email": "home@example.com", "uuid": "u2", "order": 2,
			"token": map[string]any{"accessToken": "tok-2", "refreshToken": "ref-2", "expiresAt": ms(8 * time.Hour)},
			"quota": map[string]any{"windows": []win{
				{"name": "5h", "percent": 12, "resetsAt": at(4*time.Hour + 10*time.Minute), "primary": true},
				{"name": "7d", "percent": 7, "resetsAt": at(6*24*time.Hour + 3*time.Hour)},
			}},
			"quotaAt": ms(-time.Minute)},
		{"id": 3, "provider": "codex", "email": "cdx@example.com", "uuid": "u3", "order": 3,
			"dead": true, "deadReason": "the provider refused the refresh token: invalid_grant",
			"token": map[string]any{"accessToken": "tok-3", "refreshToken": "ref-3", "expiresAt": ms(-time.Hour)}},
	}}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// storeGoldenModel is the TUI over the real API on a throwaway store holding
// the three accounts, at w×h, on the fixed clock and in UTC, drawn at the
// colour depth with sets (Ascii unless it says otherwise). The store's
// clock is the TUI's for the test, so the API judges the readings as the
// TUI does.
func storeGoldenModel(t *testing.T, now time.Time, w, h int, with ...func(*Options)) (*Model, *backendHTTPRig) {
	t.Helper()
	saved := rota.Now
	rota.Now = func() time.Time { return now }
	// Registered first, so it runs last: after the API has stopped.
	t.Cleanup(func() { rota.Now = saved })
	r := backendHTTPServe(t, api.RoleControl, seedStore(t, storeGoldenDoc(t, now)))
	// A terminal to hand over, as bare rota has, so the footer offers ⏎;
	// nothing here runs it.
	m := shellModel(t, r.b, &fakeTicks{clock: now}, append([]func(*Options){accountsCanRun}, with...)...)
	loginSettle(t, m, tea.BatchMsg{m.Init()}, size(w, h))
	return m, r
}

// storeGoldenScreen is the whole screen as text, each line without the
// spaces that pad it. Each screen is held to the terminal's size, in this
// run's East Asian mode, before it is taken.
func storeGoldenScreen(t *testing.T, m *Model) string {
	t.Helper()
	fits(t, m.View().Content, m.e.width, m.e.height)
	return accountsPlain(m.View().Content)
}

func TestStoreGoldenAccountsAtThreeSizes(t *testing.T) {
	for _, sz := range [][2]int{{60, 20}, {80, 24}, {120, 40}} {
		t.Run(fmt.Sprintf("%dx%d", sz[0], sz[1]), func(t *testing.T) {
			m, _ := storeGoldenModel(t, accountsNow, sz[0], sz[1])
			screen := storeGoldenScreen(t, m)
			if !strings.Contains(screen, "work@example") || !strings.Contains(screen, "dead") {
				t.Fatalf("the store's accounts are not drawn:\n%s", screen)
			}
			goldenNarrow(t, fmt.Sprintf("store-accounts-%dx%d", sz[0], sz[1]), screen)
		})
	}
}

// storeGoldenAuthorize is where the goldens' logins are approved: a page of
// no provider's, so the link drawn is the same on every machine.
const storeGoldenAuthorize = "https://claude.example/oauth/authorize"

// storeGoldenHide draws every character of v on screen as x, wherever the
// screen wraps it: the state and the challenge a login's link carries are
// new each time, and a golden keeps their place and length alone.
func storeGoldenHide(screen, v string) string {
	var b strings.Builder
	for i, r := range v {
		if i > 0 {
			b.WriteString(`(?:\n *)?`)
		}
		b.WriteString(regexp.QuoteMeta(string(r)))
	}
	return regexp.MustCompile(b.String()).ReplaceAllStringFunc(screen, func(s string) string {
		return strings.Map(func(r rune) rune {
			if r == ' ' || r == '\n' {
				return r
			}
			return 'x'
		}, s)
	})
}

// storeGoldenRandom are the values of the link's query that are new for
// each login.
var storeGoldenRandom = regexp.MustCompile(`[?&](?:state|code_challenge)=([^&]+)`)

// storeGoldenTook is how long a run took, on the line its answer ends with.
var storeGoldenTook = regexp.MustCompile(`(?m)^(#\d+ · )\d+\.\d`)

// storeGoldenLoginEnd is a login's end in the details, as a day and a time.
var storeGoldenLoginEnd = regexp.MustCompile(`(login until +)\d{4}-\d{2}-\d{2} \d{2}:\d{2}`)

// n in the flow, at 80×24: which provider, which kind, the code step with
// its link, a code the provider turns down, and the account a good one
// adds, selected in the table.
func TestStoreGoldenTheFlowAt80x24(t *testing.T) {
	approvals(t, map[string][2]string{"GOOD-CODE": {"u4", "new@example.com"}})
	saved := rota.ClaudeEndpoints.Authorize
	rota.ClaudeEndpoints.Authorize = storeGoldenAuthorize
	t.Cleanup(func() { rota.ClaudeEndpoints.Authorize = saved })
	// The store keeps a parked login for 15 minutes of the machine's own
	// clock, so this one is fixed at the minute the test runs: the screens
	// draw no time of day, only spans.
	m, _ := storeGoldenModel(t, time.Now().Truncate(time.Minute), 80, 24)

	var screens []string
	shot := func() { screens = append(screens, storeGoldenScreen(t, m)) }
	loginSettle(t, m, press("n")...)
	shot()
	loginSettle(t, m, press("enter")...)
	shot()
	loginSettle(t, m, press("enter")...)
	l := loginFlowOf(t, m).Pending()
	if l == nil || !strings.HasPrefix(l.URL, storeGoldenAuthorize+"?") {
		t.Fatalf("no login was begun, or not at the page it should be: %+v\n%s", l, plain(m))
	}
	shot()
	loginSettle(t, m, tea.PasteMsg{Content: "WRONG-CODE"})
	shot()
	seen := loginSettle(t, m, tea.PasteMsg{Content: "GOOD-CODE"})
	loginToasted(t, seen, "Added #4 new@example.com")
	if loginOf(m) != nil || accountsOf(m).sel != 4 {
		t.Fatalf("the flow is still open, or account 4 is not selected:\n%s", plain(m))
	}
	shot()

	out := strings.Join(screens, "----\n")
	for _, v := range storeGoldenRandom.FindAllStringSubmatch(l.URL, -1) {
		out = storeGoldenHide(out, v[1])
	}
	// The new login's end is a day of this run's; how long is left is not.
	out = storeGoldenLoginEnd.ReplaceAllString(out, "${1}YYYY-MM-DD hh:mm")
	// The provider this package's tests register is no provider of rota's:
	// its row of the pick is drawn as the empty row the program draws there.
	out = strings.Replace(out, "   "+backendHTTPDevice{}.Name()+"\n", "\n", 1)
	goldenNarrow(t, "store-login-80x24", out)
}

// Ask at 80×24: a question to the account the rotation picks, answered by
// a fake claude through the real API.
func TestStoreGoldenAskAt80x24(t *testing.T) {
	backendHTTPClaude(t, fakecli.Lines(
		`{"type":"system","subtype":"init","session_id":"s-1","model":"m"}`,
		`{"type":"assistant","session_id":"s-1","message":{"content":[{"type":"text","text":"Let me check."}]}}`,
		`{"type":"assistant","session_id":"s-1","message":{"content":[{"type":"tool_use","id":"t-1","name":"Bash","input":{"command":"echo $((2+2))"}}]}}`,
		`{"type":"assistant","session_id":"s-1","message":{"content":[{"type":"text","text":"2 + 2 is four."}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"session_id":"s-1","result":"2 + 2 is four.","num_turns":1,"duration_ms":4210,"total_cost_usd":0.0371}`))
	m, r := storeGoldenModel(t, accountsNow, 80, 24)
	loginSettle(t, m, press("3")...)
	loginSettle(t, m, askAsk("what is 2+2? check it in a shell")...)
	askSettle(t, m)
	if c := r.rec.last(t, "POST", "/v1/run"); !strings.Contains(c.Body, `"prompt":"what is 2+2? check it in a shell"`) {
		t.Fatalf("sent %s", c.Body)
	}
	// How long the run took is this machine's, and is drawn as N.N.
	screen := storeGoldenTook.ReplaceAllString(storeGoldenScreen(t, m), "${1}N.N")
	goldenNarrow(t, "store-ask-80x24", screen)
}

// Accounts at 80×24 in each colour depth, written as Bubble Tea writes it,
// through colorprofile: truecolor, 256 colours, 16, and none at all where
// NO_COLOR asks for none. Each depth draws otherwise, and under NO_COLOR no
// colour is set, foreground or background.
func TestStoreGoldenStyledAccounts(t *testing.T) {
	depths := []struct {
		name string
		with func(*Options)
	}{
		{"truecolor", storeGoldenDepth(colorprofile.TrueColor)},
		{"256", storeGoldenDepth(colorprofile.ANSI256)},
		{"ansi", storeGoldenDepth(colorprofile.ANSI)},
		{"nocolor", func(o *Options) { o.Profile, o.Env = nil, []string{"NO_COLOR=1"} }},
	}
	seen := map[string]string{}
	for _, d := range depths {
		t.Run(d.name, func(t *testing.T) {
			m, _ := storeGoldenModel(t, accountsNow, 80, 24, d.with)
			fits(t, m.View().Content, 80, 24)
			var b bytes.Buffer
			w := &colorprofile.Writer{Forward: &b, Profile: m.e.th.Profile}
			if _, err := w.WriteString(m.View().Content); err != nil {
				t.Fatal(err)
			}
			got := b.String() + "\n"
			if d.name == "nocolor" {
				if m.e.th.Profile != colorprofile.Ascii {
					t.Errorf("NO_COLOR drew at %v", m.e.th.Profile)
				}
				if strings.Contains(got, "38;") || strings.Contains(got, "48;") || storeGoldenColour.MatchString(got) {
					t.Errorf("NO_COLOR set a colour:\n%q", got)
				}
			}
			for other, s := range seen {
				if s == got {
					t.Errorf("%s draws as %s does", d.name, other)
				}
			}
			seen[d.name] = got
			goldenNarrow(t, "styled-accounts-80x24-"+d.name, got)
		})
	}
}

// storeGoldenColour finds a 16-colour code, foreground or background, among
// the parameters of a style sequence.
var storeGoldenColour = regexp.MustCompile(`\x1b\[(?:[0-9]+;)*(?:3[0-7]|4[0-7]|9[0-7]|10[0-7])(?:;[0-9]+)*m`)

// storeGoldenDepth draws at p.
func storeGoldenDepth(p colorprofile.Profile) func(*Options) {
	return func(o *Options) { o.Profile = &p }
}
