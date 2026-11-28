package wire

import (
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"
)

// A credential is found where it stands as a word, and only there: a word
// that happens to contain the letters, and the prefixes messages name, are
// left exactly as they were.
func TestSecretsAreFoundOnlyWhereTheyStand(t *testing.T) {
	const key = "sk-ant-api03-TESTONLY-not-a-real-key-0000000000-WXYZ"
	for _, s := range []string{key, "error: " + key + " is bad", `"` + key + `"`, "--cwd=" + key, "/tmp/" + key} {
		if !HoldsSecret(s) {
			t.Fatalf("missed: %q", strings.ReplaceAll(s, key, "<key>"))
		}
		if got := Unsecret(s); strings.Contains(got, "TESTONLY") || !strings.Contains(got, "sk-ant-[not repeated]") {
			t.Fatalf("not taken out: %q", strings.ReplaceAll(got, key, "<key>"))
		}
	}
	// Every kind of Console key is taken out, whatever follows "sk-ant-", and
	// so are a refresh token, a session cookie and an Admin API key.
	for _, other := range []string{
		"sk-ant-usr-TESTONLY-not-a-real-personal-key-3333",
		"sk-ant-svc01-TESTONLY-not-a-real-service-key-4444",
		"sk-ant-ort01-TESTONLY-not-a-real-refresh-token-5555",
		"sk-ant-sid01-TESTONLY-not-a-real-session-cookie-6666",
		"sk-ant-admin01-TESTONLY-not-a-real-admin-key-7777",
	} {
		s := `error: "` + other + `" is bad`
		if !HoldsSecret(s) {
			t.Fatalf("missed a %s… credential", other[:10])
		}
		if got := Unsecret(s); strings.Contains(got, "TESTONLY") || got != `error: "sk-ant-[not repeated]" is bad` {
			t.Fatalf("a %s… credential is not taken out: %q", other[:10], strings.ReplaceAll(got, other, "<key>"))
		}
	}
	for _, s := range []string{
		"task-ant-colony-with-a-long-enough-tail",
		"/home/me/task-ant-colonies-and-more-of-them",
		"a key starts sk-ant-api... and a token sk-ant-oat...",
		"a Claude Console API key starts with sk-ant-, and a token from `claude setup-token` with sk-ant-oat; what was pasted is neither",
	} {
		if HoldsSecret(s) || Unsecret(s) != s {
			t.Fatalf("an ordinary string was taken for a key: %q -> %q", s, Unsecret(s))
		}
	}
}

// An Anthropic credential glued to a letter or digit is taken out too: its
// own prefix and a capital or an _ in what follows mark it, where a word
// boundary does not.
func TestAGluedAnthropicKeyIsTakenOut(t *testing.T) {
	const key = "sk-ant-api03-TESTONLY-not-a-real-key-0000000000-WXYZ"
	for _, c := range []struct{ in, want string }{
		{"token" + key, "tokensk-ant-[not repeated]"},
		{"Authorization: Bearer" + key + " was refused", "Authorization: Bearersk-ant-[not repeated] was refused"},
		{"9" + key, "9sk-ant-[not repeated]"},
		{"Xsk-ant-oat01-abcdefghijklmnop_qrst", "Xsk-ant-[not repeated]"},
		{"x" + key + " and y" + key, "xsk-ant-[not repeated] and ysk-ant-[not repeated]"},
		// A glued run with no mark of its own is a word; a key standing
		// inside it after a dash still is a key.
		{"task-ant-colony-sk-ant-abcdefghijklmnopq", "task-ant-colony-sk-ant-[not repeated]"},
		// Runs of glued prefixes: the first that holds a mark after it.
		{"xsk-ant-xsk-ant-xsk-ant-api03-ABCDEFGHIJKLMNOP", "xsk-ant-[not repeated]"},
	} {
		if got := Unsecret(c.in); got != c.want {
			t.Errorf("Unsecret(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// OpenAI and xAI keys, which codex and grok accounts use, are taken out
// where they stand as a word, each down to its prefix.
func TestOpenAIAndXAIKeysAreTakenOut(t *testing.T) {
	const (
		legacy  = "sk-TESTONLYabcdefghijklmnopqrstuvwxyz0123456789AB"
		project = "sk-proj-TESTONLY_not-a-real-project-key-0000000000"
		service = "sk-svcacct-TESTONLY-not-a-real-service-account-key-11"
		admin   = "sk-admin-TESTONLY-not-a-real-admin-key-2222222222"
		xai     = "xai-TESTONLYabcdefghijklmnopqrstuvwxyz0123456789AB"
	)
	for _, k := range []string{legacy, project, service, admin, xai} {
		prefix := k[:strings.IndexByte(k, '-')+1]
		for _, c := range []struct{ in, want string }{
			{k, prefix + "[not repeated]"},
			{"error: " + k + " is bad", "error: " + prefix + "[not repeated] is bad"},
			{`"` + k + `"`, `"` + prefix + `[not repeated]"`},
			{"OPENAI_API_KEY=" + k, "OPENAI_API_KEY=" + prefix + "[not repeated]"},
			{"/tmp/" + k + "/x", "/tmp/" + prefix + "[not repeated]/x"},
			{"Bearer " + k, "Bearer " + prefix + "[not repeated]"},
		} {
			if got := Unsecret(c.in); got != c.want {
				t.Errorf("Unsecret(%q) = %q, want %q", c.in, got, c.want)
			}
		}
	}
}

// Keys of services that copy OpenAI's shape, and an OpenAI key in lower
// case, are taken out where they stand as a word: a digit marks them. An
// sk-… glued to a letter, as an escape, %-encoding or a word left it, is
// taken out when it holds OpenAI's marker; an xai-… glued so is kept, and
// so is a glued sk-… without the marker.
func TestKeysOfEveryShapeAreTakenOut(t *testing.T) {
	// Built from pieces, so that no whole fake key stands in the source for
	// a secret scanner to take for a real one.
	var (
		hex        = "0f3a9c2d" + "4e5b6a7f" + "8091"
		marker     = "T3Blbk" + "FJ"
		deepseek   = "sk-" + hex + hex[:12]
		openrouter = "sk-" + "or-v1-" + hex + hex + hex + "aabbccdd"
		lowered    = "sk-" + "proj-testonly-abc123" + strings.ToLower(marker) + "xyz789-not-a-real-key"
		project    = "sk-" + "proj-TESTONLY_abc123" + marker + "xyz789-not-a-real-key"
		legacy     = "sk-" + "TESTONLYabcdefghij" + marker + "klmnopqrstuvwxyz0123"
	)
	for _, c := range []struct{ in, want string }{
		{"key " + deepseek + " refused", "key sk-[not repeated] refused"},
		{`"` + openrouter + `"`, `"sk-[not repeated]"`},
		{"OPENAI_API_KEY=" + lowered, "OPENAI_API_KEY=sk-[not repeated]"},
		{`"line\n` + project + `"`, `"line\nsk-[not repeated]"`},
		{`"\u001b[1m` + project + `"`, `"\u001b[1msk-[not repeated]"`},
		{"Bearer%20" + project, "Bearer%20sk-[not repeated]"},
		{"token" + project, "tokensk-[not repeated]"},
		{"x" + legacy, "xsk-[not repeated]"},
		{"x%0Axai-TESTONLYabcdefghijklmnop0123", "x%0Axai-TESTONLYabcdefghijklmnop0123"},
		{"tokensk-proj-TESTONLY-abcdefghijklmnop", "tokensk-proj-TESTONLY-abcdefghijklmnop"},
		// The marker is looked for last in a run: a glued xai- before it
		// does not hide the one after the glued sk-.
		{"mxai-a" + marker + "-xsk-bb" + marker + "cccccccccccc", "mxai-a" + marker + "-xsk-[not repeated]"},
	} {
		if got := Unsecret(c.in); got != c.want {
			t.Errorf("Unsecret(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// wireOrdinary is text a message holds that is no credential: words and
// paths that contain a prefix's letters, flags, hex ids, UUIDs, and the
// prefixes alone, as messages name them. wireGlue may stand right before
// one, and wireBetween between two.
var (
	wireOrdinary = []string{
		"risk-free", "task-", "desk-", "--disk-cache", "--disk-cache-size-limit-in-bytes", "disk-cache-dir",
		"task-ant-colony-0f3a9c2d4e5b6a7f8091", "task-ant-550e8400-e29b-41d4-a716-446655440000",
		"desk-550e8400-e29b-41d4-a716-446655440000", "risk-free-and-tasks-are-fine", "task-ant-colony-with-a-long-enough-tail",
		"sk-learn-notes-for-the-team", "xai-grok-integration-tests", "sk-telecom-billing-service",
		"0f3a9c2d4e5b6a7f80910f3a9c2d4e5b6a7f8091", "550e8400-e29b-41d4-a716-446655440000",
		"sk-ant-", "sk-ant-oat", "sk-ant-api...", "sk-", "sk-proj-", "sk-svcacct-", "xai-", "maxai-", "the-task-ant-",
		"/home/me/task-ant-colonies", "assistant-for-the-frontend-team", "kiosk-mode", "whisk-and-mask-",
		"Task-Ant-Colony", "TASK-ANT", "--no-sk-ant-check", "é", "日本", "a", "0",
	}
	wireGlue    = []string{"", "", "", "x", "token", "9", "the", "ma", "-", "_", "--"}
	wireBetween = []string{" ", "/", "=", ":", "\"", "\n", ", ", ".", "\t"}
)

// 300,000 strings built at random, with a fixed seed, from ordinary text
// are left exactly as they were (wireRandomStrings: fewer under -race).
func TestOrdinaryTextIsNeverTakenForAKey(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 8))
	for range wireRandomStrings {
		var b strings.Builder
		for n := r.IntN(8); n >= 0; n-- {
			b.WriteString(wireGlue[r.IntN(len(wireGlue))])
			b.WriteString(wireOrdinary[r.IntN(len(wireOrdinary))])
			b.WriteString(wireBetween[r.IntN(len(wireBetween))])
		}
		if s := b.String(); Unsecret(s) != s {
			t.Fatalf("an ordinary string was taken for a key: %q -> %q", s, Unsecret(s))
		}
	}
}

// Unsecret reads as its rules say, one start after another, on 300,000
// strings (wireRandomStrings) built at random with a fixed seed from what
// keys and their edges are made of: the same text as a reading that tries
// every place with the rules spelled out as patterns.
func TestUnsecretIsItsRules(t *testing.T) {
	alpha := []string{"s", "k", "-", "a", "n", "t", "x", "i", "_", "A", "z", "9", " ", ".", "é",
		"sk-", "sk-ant-", "sk-ant-api03-", "sk-proj-", "xai-", "AAAAAAAA", "abcdefgh", "/", "\t",
		"0", "T3BlbkFJ", "%20", `\n`}
	r := rand.New(rand.NewPCG(7, 9))
	for range wireRandomStrings {
		var b strings.Builder
		for n := r.IntN(14); n >= 0; n-- {
			b.WriteString(alpha[r.IntN(len(alpha))])
		}
		s := b.String()
		if got, want := Unsecret(s), wireUnsecretSlowly(s); got != want {
			t.Fatalf("Unsecret(%q) = %q, its rules give %q", s, got, want)
		}
	}
}

var (
	wireAnthropicAt = regexp.MustCompile(`^sk-ant-([A-Za-z0-9_-]{16,})`)
	wireOtherAt     = regexp.MustCompile(`^(sk|xai)-([A-Za-z0-9_-]{16,})`)
	wireUpper       = regexp.MustCompile(`[A-Z_]`)
	wireMark        = regexp.MustCompile(`[A-Z_0-9]`)
	wireAlnum       = regexp.MustCompile(`[A-Za-z0-9]`)
)

// wireUnsecretSlowly is Unsecret's comment, place by place.
func wireUnsecretSlowly(s string) string {
	var b strings.Builder
	for k := 0; k < len(s); {
		word := k == 0 || !wireAlnum.MatchString(s[k-1:k])
		if m := wireAnthropicAt.FindStringSubmatch(s[k:]); m != nil && (word || wireUpper.MatchString(m[1])) {
			b.WriteString("sk-ant-[not repeated]")
			k += len(m[0])
			continue
		}
		if m := wireOtherAt.FindStringSubmatch(s[k:]); m != nil && (word && wireMark.MatchString(m[2]) ||
			!word && m[1] == "sk" && strings.Contains(m[2], "T3BlbkFJ")) {
			b.WriteString(m[1] + "-[not repeated]")
			k += len(m[0])
			continue
		}
		b.WriteByte(s[k])
		k++
	}
	return b.String()
}

// However the text is built, Unsecret reads a run of key characters at most
// twice:
// 200,000 glued prefixes in one run take about as long as plain text.
func TestUnsecretStaysLinear(t *testing.T) {
	for _, s := range []string{
		strings.Repeat("xsk-ant-", 200000),
		strings.Repeat("sk-", 400000),
		strings.Repeat("xai-sk-", 200000),
		"x" + strings.Repeat("sk-ant-abc", 150000),
		strings.Repeat("tokensk-", 200000),
		"x" + strings.Repeat("sk-T3Blbk", 150000),
	} {
		if _, n := unsecret(s); n > 2*len(s) {
			t.Errorf("%d bytes of key characters read in %d of text starting %q", n, len(s), s[:12])
		}
	}
}
