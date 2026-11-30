package main

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	rota "github.com/professor93/rota/lib"
)

// The proxy and CA variables an install's environment sets are carried to
// the unit as they were, an empty one too, in one fixed order, and one that
// is not set is absent, so with none set the unit is what it always was.
func TestTheUnitCarriesProxyAndCAVariables(t *testing.T) {
	base := []string{"PATH=/usr/bin"}
	none := systemdUnit("/u/rota", "/s/.rota", base)
	if strings.Contains(none, "PROXY") || strings.Contains(none, "proxy") || strings.Contains(none, "CERT") || strings.Contains(none, "CA_CERTS") {
		t.Errorf("a variable carried while none is set:\n%s", none)
	}
	env := append(slices.Clone(base),
		"NODE_EXTRA_CA_CERTS=/ca/extra.pem", "no_proxy=", "HTTPS_PROXY=http://u:p%40ss@proxy:8080/\"x\"", "SSL_CERT_DIR=/c a", "ALL_PROXY=socks5://[::1]:1080", "HOME=/h", "NO_PROXY=localhost,.corp")
	got := systemdUnit("/u/rota", "/s/.rota", env)
	want := `Environment="PATH=/usr/bin"
Environment="ROTA_HOME=/s/.rota"
Environment="HTTPS_PROXY=http://u:p%%40ss@proxy:8080/\"x\""
Environment="ALL_PROXY=socks5://[::1]:1080"
Environment="NO_PROXY=localhost,.corp"
Environment="no_proxy="
Environment="SSL_CERT_DIR=/c a"
Environment="NODE_EXTRA_CA_CERTS=/ca/extra.pem"
KillMode=process
`
	if !strings.Contains(got, want) {
		t.Errorf("unit:\n%s\nwant it to contain:\n%s", got, want)
	}
	if strings.Contains(got, "HOME=/h") {
		t.Errorf("a variable that is not carried was:\n%s", got)
	}
	// With CLAUDE_CONFIG_DIR as well, the carried ones follow it.
	got = systemdUnit("/u/rota", "/s/.rota", append(slices.Clone(env), "CLAUDE_CONFIG_DIR=/c"))
	if !strings.Contains(got, "Environment=\"CLAUDE_CONFIG_DIR=/c\"\nEnvironment=\"HTTPS_PROXY=") {
		t.Errorf("config dir and carried variables misplaced:\n%s", got)
	}
	// The last entry of a name wins, as for PATH.
	if got := systemdUnit("/u/rota", "/s/.rota", append(slices.Clone(env), "HTTPS_PROXY=http://later:1")); !strings.Contains(got, `"HTTPS_PROXY=http://later:1"`) || strings.Contains(got, "p%%40ss") {
		t.Errorf("the first of two entries won:\n%s", got)
	}

	plist := launchdPlist("l", "/u/rota", "/s/<r>", env)
	for _, w := range []string{
		"<key>ROTA_HOME</key>\n\t\t<string>/s/&lt;r&gt;</string>\n\t\t<key>HTTPS_PROXY</key>\n\t\t<string>http://u:p%40ss@proxy:8080/&#34;x&#34;</string>\n",
		"<key>ALL_PROXY</key>\n\t\t<string>socks5://[::1]:1080</string>\n",
		"<key>no_proxy</key>\n\t\t<string></string>\n",
		"<key>SSL_CERT_DIR</key>\n\t\t<string>/c a</string>\n",
		"<key>NODE_EXTRA_CA_CERTS</key>\n\t\t<string>/ca/extra.pem</string>\n\t</dict>\n",
	} {
		if !strings.Contains(plist, w) {
			t.Errorf("missing %q in:\n%s", w, plist)
		}
	}
	if strings.Contains(plist, "<key>HOME</key>") {
		t.Errorf("a variable that is not carried was:\n%s", plist)
	}
	if p := launchdPlist("l", "/u/rota", "/s", base); strings.Contains(p, "PROXY") || strings.Contains(p, "CERT") {
		t.Errorf("a variable carried while none is set:\n%s", p)
	}
	if a := launchdPlist("l", "/u/rota", "/s", append(slices.Clone(base), "https_proxy=")); !strings.Contains(a, "<key>https_proxy</key>\n\t\t<string></string>") {
		t.Errorf("an empty variable not carried:\n%s", a)
	}
}

// What an install reads of its environment: each carried variable that is
// set, an empty one included, and none of those unset; the names alone are
// what is said of them.
func TestUnitEnvTakesTheCarriedVariablesThatAreSet(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has one variable for https_proxy and HTTPS_PROXY, and no unit to carry it into")
	}
	for _, k := range carriedVars {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	carried := func(e string) bool {
		k, _, _ := strings.Cut(e, "=")
		return slices.Contains(carriedVars, k)
	}
	if got := unitEnv(); slices.ContainsFunc(got, carried) {
		t.Fatalf("with none set, unitEnv = %q", got)
	}
	if n := carriedNames(unitEnv()); len(n) != 0 {
		t.Fatalf("with none set, names = %q", n)
	}
	t.Setenv("https_proxy", "")
	t.Setenv("HTTPS_PROXY", "http://user:hunter2@proxy:3128")
	t.Setenv("NODE_EXTRA_CA_CERTS", "/ca.pem")
	got := unitEnv()
	for _, w := range []string{"https_proxy=", "HTTPS_PROXY=http://user:hunter2@proxy:3128", "NODE_EXTRA_CA_CERTS=/ca.pem"} {
		if !slices.Contains(got, w) {
			t.Errorf("unitEnv lacks %q: %q", w, got)
		}
	}
	for _, e := range got {
		if k, _, _ := strings.Cut(e, "="); k != "PATH" && k != "CLAUDE_CONFIG_DIR" && !carried(e) {
			t.Errorf("unitEnv has %q", e)
		}
	}
	names := carriedNames(got)
	if want := []string{"HTTPS_PROXY", "https_proxy", "NODE_EXTRA_CA_CERTS"}; !slices.Equal(names, want) {
		t.Errorf("names = %q, want %q", names, want)
	}
	if strings.Contains(strings.Join(names, " "), "hunter2") {
		t.Error("a value among the names")
	}
}

// The file is 0644 as before unless it carries a variable, since a proxy
// URL can hold a password; then it is 0600, also when an earlier install
// left one more open.
func TestTheUnitFileIsPrivateWhenItCarriesAProxy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no file modes")
	}
	dir := t.TempDir()
	ref := filepath.Join(dir, "ref")
	if err := os.WriteFile(ref, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(ref)
	if err != nil {
		t.Fatal(err)
	}
	open := fi.Mode().Perm() // 0644 under this umask
	mode := func(path string) os.FileMode {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Mode().Perm()
	}
	plain, carried := filepath.Join(dir, "plain"), filepath.Join(dir, "carried")
	if err := writeUnitFile(plain, []byte("a"), []string{"PATH=/p"}); err != nil {
		t.Fatal(err)
	}
	if got := mode(plain); got != open {
		t.Errorf("without a carried variable the file is %v, want %v", got, open)
	}
	if err := writeUnitFile(carried, []byte("a"), []string{"PATH=/p", "no_proxy="}); err != nil {
		t.Fatal(err)
	}
	if got := mode(carried); got != 0o600 {
		t.Errorf("with a carried variable the file is %v, want 0600", got)
	}
	// One an earlier install wrote openly is made private.
	if err := writeUnitFile(plain, []byte("b"), []string{"PATH=/p", "HTTPS_PROXY=http://u:p@h"}); err != nil {
		t.Fatal(err)
	}
	if got := mode(plain); got != 0o600 {
		t.Errorf("an open file rewritten with a carried variable is %v, want 0600", got)
	}
	if raw, _ := os.ReadFile(plain); string(raw) != "b" {
		t.Errorf("content %q", raw)
	}
	// And one that is private stays so when nothing is carried now.
	if err := writeUnitFile(plain, []byte("c"), []string{"PATH=/p"}); err != nil {
		t.Fatal(err)
	}
	if got := mode(plain); got != 0o600 {
		t.Errorf("a private file rewritten with none carried is %v, want it left 0600", got)
	}
}

// A CLI the daemon holds is launched as any CLI is: of the variables a unit
// carries, only NO_PROXY and no_proxy reach it, whatever the daemon itself
// has. Its proxy is the one in Claude Code's own settings. So a unit that
// carries a proxy changes what the daemon reaches, never what a held CLI is
// given.
func TestAHeldCLIGetsNoCarriedProxyButTheNoProxyList(t *testing.T) {
	daemon := []string{"PATH=/usr/bin"}
	for _, k := range carriedVars {
		daemon = append(daemon, k+"=http://proxy.corp:3128")
	}
	p, err := rota.Lookup("claude")
	if err != nil {
		t.Fatal(err)
	}
	// A login, and an API key: each launch route drops the same ones.
	for name, a := range map[string]*rota.Account{
		"a login":       {ID: 1, Provider: "claude", Token: rota.Token{Access: "t"}},
		"a Console key": {ID: 2, Provider: "claude", Credential: "apikey", Token: rota.Token{Access: "sk-ant-api03-x"}},
	} {
		cmd, err := p.Launch(a, "")
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, e := range rota.Environ(daemon, cmd) {
			k, _, _ := strings.Cut(e, "=")
			seen[k] = true
		}
		for _, k := range carriedVars {
			keeps := k == "NO_PROXY" || k == "no_proxy"
			if keeps && !seen[k] {
				t.Errorf("%s: a held CLI lost %s", name, k)
			}
			if !keeps && seen[k] {
				t.Errorf("%s: a held CLI is given %s, which a launch drops", name, k)
			}
		}
		if !seen["PATH"] {
			t.Errorf("%s: a held CLI lost PATH", name)
		}
	}
}

// A carriage return in a value stays one line of the unit, written as \r,
// as a newline is.
func TestTheUnitWritesControlCharactersEscaped(t *testing.T) {
	got := systemdUnit("/u/rota", "/s/.rota", []string{"PATH=/p", "HTTPS_PROXY=http://h\r\nInjected=1\r"})
	if !strings.Contains(got, `Environment="HTTPS_PROXY=http://h\r\nInjected=1\r"`+"\n") {
		t.Errorf("unit:\n%q", got)
	}
	if strings.Contains(got, "\r") {
		t.Errorf("a raw carriage return in:\n%q", got)
	}
}
