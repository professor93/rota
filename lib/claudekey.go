package rota

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// A claude account can also run on a credential somebody pastes, in two
// kinds, and this file is both.
//
// An API key from the Claude Console makes an account of its own. Claude Code
// takes it in ANTHROPIC_API_KEY and sends it as X-Api-Key; the work is billed
// to the Console's API credit, per token, with no plan behind it — so there is
// no usage endpoint to read, nothing to refresh and nothing that expires.
// Claude Code asks once, in its first interactive session, whether to use the
// key; a headless run uses it without asking. Remote Control refuses it.
//
// A token from `claude setup-token` is a year-long, inference-only token for a
// claude.ai login — the very credential BeginLong obtains. It cannot say whose
// it is (the profile endpoint refuses it), so it never makes an account: the
// caller puts it on one already logged in, as that account's long-lived token.
//
// Every Anthropic credential starts "sk-ant-", and the characters after it
// say what kind it is: "oat" an OAuth access token, which is what `claude
// setup-token` prints, and three kinds that are neither of the two and are
// refused (claudeRefused). Every other kind is a Console key: "api" for the
// first of them, and other letters for personal and service-account keys.
// Claude Code takes any of them in ANTHROPIC_API_KEY and checks only its
// characters, so rota lists no kinds of key either: the prefix says which of
// the two was pasted, and refuses the rest, and anything that is not an
// Anthropic credential, with a sentence; the provider is what says a key is
// good.
const (
	claudeKeyPrefix   = "sk-ant-"
	claudeSetupPrefix = "sk-ant-oat"
	// claudeAPIVersion is the API version a key is checked with.
	claudeAPIVersion = "2023-06-01"
	// claudeKeyCheckTime bounds the one request that checks a pasted key. A
	// caller wanting less passes a context with an earlier deadline; the
	// check fails open, so a short one costs only the check.
	claudeKeyCheckTime = 5 * time.Second
)

// claudeRefused are the Anthropic credentials refused by their prefix, each
// with what is said of it, before they go anywhere: none is a key Claude Code
// can run on, the API would only refuse it, and a refresh token or a session
// cookie is a whole claude.ai login, which a check that fails open would
// otherwise store as a key and hand to every run.
var claudeRefused = []struct{ prefix, why string }{
	{"sk-ant-ort", "this is a refresh token, not a key or a setup token"},
	{"sk-ant-sid", "this is a claude.ai session cookie, not a key or a setup token"},
	{"sk-ant-admin", "this is an Admin API key, which cannot run Claude Code; use a Console API key"},
}

// paste takes either credential. A Console API key is checked with one
// question to the API, which only a 401 or a 403 answers with a refusal. A
// token `claude setup-token` printed is good for a year from when it was
// made, which is about now: the person ran it to paste it.
func (claudeProvider) paste(ctx context.Context, s string) (*Token, error, error) {
	key, err := claudeKeyShaped(s)
	if err != nil {
		return nil, nil, err
	}
	if !key {
		return claudeSetupToken(s), nil, nil
	}
	refused, unverified := checkClaudeKey(ctx, s)
	if refused != nil {
		return nil, nil, refused
	}
	return &Token{
		Access:     s,
		Credential: credentialAPIKey,
		Identity:   &Identity{UUID: "apikey-" + fingerprint(s)},
	}, unverified, nil
}

// pasteLong takes a token from `claude setup-token` alone: anything that does
// not start sk-ant-oat is refused, each kind with a sentence that names it. A
// Console API key pasted where one belongs is refused by its prefix, before
// it goes anywhere: a key is asked about only when somebody meant it as a key.
func (claudeProvider) pasteLong(s string) (*Token, error) {
	key, err := claudeKeyShaped(s)
	if err != nil {
		return nil, err
	}
	if key {
		return nil, failf(ErrInvalidRequest, "that is a Console API key, not a token from `claude setup-token`: "+
			"a key is an account of its own, made with `rota login --key`")
	}
	return claudeSetupToken(s), nil
}

// claudeKeyShaped reads the prefix alone: true for a Console API key, false
// for a token from `claude setup-token`, and a refusal in a sentence for each
// of claudeRefused, whatever the case of its kind, for anything that is
// neither, and for a paste that holds "sk-ant-" twice: two credentials run
// together, which would go out as one key, or as a setup token carrying the
// other.
func claudeKeyShaped(s string) (bool, error) {
	lower := strings.ToLower(s)
	switch {
	case s == "":
		return false, failf(ErrInvalidRequest, "nothing was pasted; a Claude Console API key starts with %s, "+
			"and a token from `claude setup-token` with %s", claudeKeyPrefix, claudeSetupPrefix)
	case strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_") != "":
		return false, failf(ErrInvalidRequest,
			"a key or a token is letters, digits, - and _ only, and what was pasted has something else in it")
	case strings.Count(lower, claudeKeyPrefix) > 1:
		return false, failf(ErrInvalidRequest, "that holds two keys; paste one")
	case strings.HasPrefix(s, claudeSetupPrefix):
		return false, nil
	case !strings.HasPrefix(s, claudeKeyPrefix):
		return false, failf(ErrInvalidRequest, "a Claude Console API key starts with %s, and a token from "+
			"`claude setup-token` with %s; what was pasted is neither", claudeKeyPrefix, claudeSetupPrefix)
	}
	for _, r := range claudeRefused {
		if strings.HasPrefix(lower, r.prefix) {
			return false, failf(ErrInvalidRequest, "%s", r.why)
		}
	}
	return true, nil
}

// claudeSetupToken is a pasted `claude setup-token` token as the long-lived
// token BeginLong would have obtained, its year counted from now.
func claudeSetupToken(s string) *Token {
	return &Token{Access: s, Credential: credentialSetupToken, ExpiresAt: nowMS() + claudeLongSeconds*1000}
}

// checkClaudeKey asks the API's model list whether a key is good. refused is
// the API's own refusal; unverified is any other reason the question got no
// answer. Neither carries the key, nor anything the server said: a body may
// quote what it was sent.
//
// The request follows no redirect. The key travels in a header of its own,
// which Go's client would carry along to wherever a redirect pointed.
func checkClaudeKey(ctx context.Context, key string) (refused, unverified error) {
	ctx, cancel := context.WithTimeout(ctx, claudeKeyCheckTime)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", ClaudeModelsEndpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("the key was not checked: %v", scrub(err, key))
	}
	req.Header.Set("x-api-key", key)
	req.Header.Set("anthropic-version", claudeAPIVersion)
	req.Header.Set("Accept", "application/json")
	client := *HTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	_, err = doWith(&client, req)
	var he *HTTPError
	switch {
	case err == nil:
		return nil, nil
	case errors.As(err, &he) && (he.Status == http.StatusUnauthorized || he.Status == http.StatusForbidden):
		return failf(ErrInvalidRequest, "the Claude API refused this key (%d %s): it is wrong, revoked or disabled, "+
			"or its organisation is", he.Status, http.StatusText(he.Status)), nil
	case errors.As(err, &he):
		return nil, fmt.Errorf("the Claude API answered %d %s when asked about the key, so it was not checked",
			he.Status, http.StatusText(he.Status))
	}
	return nil, fmt.Errorf("the Claude API could not be asked about the key, so it was not checked: %v", scrub(err, key))
}

// What the API and Claude Code say when a key's organisation has no credit
// left. The API refuses the request with a 400 that reads claudeNoCreditAPI
// and goes on "Please go to Plans & Billing to upgrade or purchase credits.";
// Claude Code ends the turn on it, an API error of the kind its SDK calls
// billing_error, and its print mode reports an error result whose whole
// answer is its own sentence for it, claudeNoCredit (read in Claude Code
// 2.1.319). Nothing was charged: the API refused before any work.
const (
	claudeNoCredit    = "Credit balance is too low"
	claudeNoCreditAPI = "Your credit balance is too low to access the Anthropic API"
)

// OutOfCredit reports whether this run ended because the account's API key has
// no credit left. Only the CLI's own verdict counts: its result event says it
// is an error, and its answer is Claude Code's sentence for this refusal and
// nothing else, or carries the API's own. A run that failed for any other
// reason — a non-zero exit, a limit rota stopped it for — over an answer that
// quotes either is not this, and every other CLI says other things.
//
// The run is over either way. What it means for the account is the caller's to
// decide — it is no window that resets, and the credit is back only when
// somebody buys more — and Account.NoCreditUntil is where to keep that.
func (r *Result) OutOfCredit() bool {
	if r == nil || !r.cliError || Flavor(r.Provider) != "claude" {
		return false
	}
	text := strings.TrimSpace(r.Result)
	return strings.EqualFold(text, claudeNoCredit) ||
		strings.Contains(strings.ToLower(text), strings.ToLower(claudeNoCreditAPI))
}

// scrub is an error's text with a secret taken out, for an error whose words
// this package did not choose.
func scrub(err error, secret string) string {
	if secret == "" {
		return err.Error()
	}
	return strings.ReplaceAll(err.Error(), secret, "[key]")
}
