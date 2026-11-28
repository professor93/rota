package wire

import (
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
