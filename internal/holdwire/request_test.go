package holdwire

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	rota "github.com/professor93/rota/lib"
)

// A claude terminal on the account's own stored login runs until the login
// itself ends — Claude Code refreshes the token inside — and one on a token
// runs until that token does.
func TestATerminalOnItsOwnLoginLapsesWhenTheLoginEnds(t *testing.T) {
	ends := time.Now().Add(20 * 24 * time.Hour).Truncate(time.Millisecond)
	access := time.Now().Add(time.Hour).Truncate(time.Millisecond)
	a := &rota.Account{Provider: "claude", Token: rota.Token{Access: "A", Refresh: "R", ExpiresAt: access.UnixMilli()},
		Extra: map[string]string{"refresh_token_expires_at": strconv.FormatInt(ends.UnixMilli(), 10)}}
	if got := LoginUntil(a, []string{"CLAUDE_CONFIG_DIR=/h"}); !got.Equal(ends) {
		t.Fatalf("on its own login, the login's end: %v", got)
	}
	if got := LoginUntil(a, []string{"CLAUDE_CODE_OAUTH_TOKEN=A"}); !got.Equal(access) {
		t.Fatalf("on a token, the token's: %v", got)
	}
	delete(a.Extra, "refresh_token_expires_at")
	if got := LoginUntil(a, nil); !got.IsZero() {
		t.Fatalf("an end nobody recorded is not shown: %v", got)
	}
}

// A holder that could not start says why in a word the daemon maps to a
// status, whatever the sentence around it.
func TestClassifyNamesTheKind(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{nil, ""},
		{rota.ErrBusy, KindBusy},
		{fmt.Errorf("account 3: %w", rota.ErrBusy), KindBusy},
		{rota.ErrReauth, KindReauth},
		{rota.ErrDeadToken, KindReauth},
		{rota.WrapNoAccount(9), KindNoAccount},
		{rota.WrapNoBinary("codex", errors.New("not found")), KindUnsupported},
		{rota.ErrOutsideRoots, KindOutside},
		{errors.New("the disk is full"), KindOther},
	}
	for _, c := range cases {
		if got := Classify(c.err); got != c.want {
			t.Errorf("Classify(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

// A request may name the conversation the session is to be on, the folder
// that conversation lives in and the offset its output goes on from. One
// that names none of them says nothing of them on the wire, and decodes as
// one that asks for nothing of the kind. It is written as the daemon writes
// it (rota.Encode) and read as the holder reads it (encoding/json).
func TestRequestCarriesTheConversationAndTheOffset(t *testing.T) {
	in := Request{ID: "0123456789abcdef", Kind: KindAccount, Account: 1,
		Conversation: "c1", ConversationCwd: "/w/t", Offset: 1 << 40}
	raw, err := rota.Encode(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"conversation":"c1"`, `"conversation_cwd":"/w/t"`, `"offset":1099511627776`} {
		if !strings.Contains(string(raw), key) {
			t.Fatalf("%s is not in %s", key, raw)
		}
	}
	var out Request
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.Conversation != "c1" || out.ConversationCwd != "/w/t" || out.Offset != 1<<40 {
		t.Fatalf("the request round-trips as %+v from %s", out, raw)
	}

	raw, err = rota.Encode(Request{ID: "0123456789abcdef", Kind: KindAccount})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"conversation`, `"offset"`} {
		if strings.Contains(string(raw), key) {
			t.Fatalf("a request that asks for nothing of the kind says %s: %s", key, raw)
		}
	}
	var none Request
	if err := json.Unmarshal([]byte(`{"id":"0123456789abcdef","kind":"account","account":1}`), &none); err != nil {
		t.Fatal(err)
	}
	if none.Conversation != "" || none.ConversationCwd != "" || none.Offset != 0 {
		t.Fatalf("their absence decodes as zero: %+v", none)
	}
}
