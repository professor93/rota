package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/professor93/rota/store"
)

// The daemon as a supervised service. These renderers are pure: env is the
// installer's environment as KEY=VALUE entries, of which only PATH,
// CLAUDE_CONFIG_DIR and the carried variables (carriedVars) are read;
// ROTA_HOME is always the store.

const (
	defaultUnit  = "rota.service"
	defaultLabel = "com.github.professor93.rota"
)

// unitRun runs a supervisor command (systemctl, launchctl). Tests replace it.
var unitRun = runSupervisor

// runSupervisor runs one supervisor command, and when it fails names the
// command and says what the supervisor said, not only its exit status: of
// several that failed, each is told apart. The command, which names a unit
// file, is said on one line and what the supervisor said on as many as it
// took, each with a space for a control character (see printable). As
// env(1) takes them, leading NAME=VALUE words are set in its environment,
// over what it inherits, and are said with it.
func runSupervisor(name string, args ...string) error {
	words := append([]string{name}, args...)
	argv := words
	for len(argv) > 1 && strings.Contains(argv[0], "=") {
		argv = argv[1:]
	}
	c := exec.Command(argv[0], argv[1:]...)
	if env := words[:len(words)-len(argv)]; len(env) > 0 {
		c.Env = append(os.Environ(), env...)
	}
	out, err := c.CombinedOutput()
	if err == nil {
		return nil
	}
	cmd := oneLine(strings.Join(words, " "))
	if m := strings.TrimSpace(string(out)); m != "" {
		return fmt.Errorf("%s: %w: %s", cmd, err, printable(m))
	}
	return fmt.Errorf("%s: %w", cmd, err)
}

// serveInstall is `rota serve install`: this store's daemon as a systemd
// user unit or a launchd agent, which starts it at login and keeps its
// sessions through a restart.
func (c *cli) serveInstall(args []string) error {
	fs := flag.NewFlagSet("serve install", flag.ContinueOnError)
	if ok, err := c.daemonFlags(fs, args); !ok {
		return err
	}
	return c.installDaemon()
}

// serveUninstall is `rota serve uninstall`: the unit or agent taken away,
// and the daemon it ran stopped; every session goes on.
func (c *cli) serveUninstall(args []string) error {
	fs := flag.NewFlagSet("serve uninstall", flag.ContinueOnError)
	if ok, err := c.daemonFlags(fs, args); !ok {
		return err
	}
	return c.uninstallDaemon()
}

// carriedVars are the proxy and CA variables a supervised daemon is given as
// the installing process had them, since behind a proxy or a private CA it
// could otherwise neither refresh nor read usage nor fetch model lists,
// while the same commands work from the shell that installed it. A variable
// set to nothing is carried too: it can cancel its other-case twin. They are
// the daemon's own: a CLI it holds, on a login or on an API key, is launched
// as any CLI is, with the proxy and certificate variables a launch drops
// (lib's networkRedirecting) taken out, so only NO_PROXY and no_proxy reach
// it, and its proxy is the one in Claude Code's own settings (env in its
// settings.json).
var carriedVars = []string{
	"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy",
	"NO_PROXY", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS",
}

// carriedIn gives the carried variables env sets, empty ones included, in
// carriedVars' order, as KEY=VALUE entries; the last entry of a name wins,
// as it does for envValue.
func carriedIn(env []string) []string {
	var out []string
	for _, k := range carriedVars {
		for i := len(env) - 1; i >= 0; i-- {
			if name, v, ok := strings.Cut(env[i], "="); ok && name == k {
				out = append(out, k+"="+v)
				break
			}
		}
	}
	return out
}

// carriedNames is the names carriedIn gives, without their values, which
// may hold a proxy's password.
func carriedNames(env []string) []string {
	got := carriedIn(env)
	for i, e := range got {
		got[i], _, _ = strings.Cut(e, "=")
	}
	return got
}

// writeUnitFile writes the unit's or the agent's file: 0644, as before,
// unless env carries a variable, whose proxy URL may hold a password, and
// then 0600, made so before the new content goes in, on a file an earlier
// install wrote more openly as well as on a new one.
func writeUnitFile(path string, data []byte, env []string) error {
	if len(carriedIn(env)) == 0 {
		return os.WriteFile(path, data, 0o644)
	}
	if err := os.Chmod(path, 0o600); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// unitEnv is what of this environment a supervised daemon is given: PATH,
// and the person's own Claude Code directory as CLAUDE_CONFIG_DIR when a
// variable names one, by absolute path, since a daemon runs in /. Which
// directory is the person's is the store's rule, PersonalClaudeWorld:
// inside a CLI rota launched, CLAUDE_CONFIG_DIR is the account's mirror,
// never written here. The carried proxy and CA variables follow, each only
// when set. Nothing else is, ROTA_TOKEN least of all; ROTA_HOME is the
// store's, written by the renderers.
func unitEnv() []string {
	env := []string{"PATH=" + os.Getenv("PATH")}
	if d, named := store.PersonalClaudeWorld(); named && d != "" {
		if abs, err := filepath.Abs(d); err == nil {
			d = abs
		}
		env = append(env, "CLAUDE_CONFIG_DIR="+d)
	}
	for _, k := range carriedVars {
		if v, set := os.LookupEnv(k); set {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// unitName gives the systemd unit and the launchd label for a store: the
// plain names for ~/.rota, and for any other store the same names with the
// first 8 hex of sha256(absolute store) added, so two stores never collide.
func unitName(store string) (systemd, label string) {
	abs, err := filepath.Abs(store)
	if err != nil {
		abs = store
	}
	if home, err := os.UserHomeDir(); err == nil && abs == filepath.Join(home, ".rota") {
		return defaultUnit, defaultLabel
	}
	sum := sha256.Sum256([]byte(abs))
	h := hex.EncodeToString(sum[:])[:8]
	return "rota-" + h + ".service", defaultLabel + "-" + h
}

func envValue(env []string, key string) string {
	v := ""
	for _, e := range env {
		if k, val, ok := strings.Cut(e, "="); ok && k == key {
			v = val
		}
	}
	return v
}

// unitEscape makes s safe inside a double-quoted systemd word: backslash and
// quote are escaped, % doubled (specifiers), and a newline and a carriage
// return written as \n and \r. $ has no meaning in Environment=, so it is
// left alone there.
func unitEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "\n", `\n`, "\r", `\r`).Replace(s)
}

// unitProgram is the program ExecStart runs, quoted where it needs to be.
// Its $ is left single: systemd expands variables in the arguments only,
// and execs the program's path as written, so a $$ there would be two.
func unitProgram(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n\"'\\%;") {
		return s
	}
	return `"` + unitEscape(s) + `"`
}

func systemdUnit(exe, store string, env []string) string {
	var b strings.Builder
	b.WriteString("[Unit]\nDescription=rota daemon for " + strings.NewReplacer("%", "%%", "\n", " ").Replace(store) + "\n\n")
	b.WriteString("[Service]\nType=simple\n")
	b.WriteString("ExecStart=" + unitProgram(exe) + " serve start --foreground\n")
	b.WriteString(`Environment="PATH=` + unitEscape(envValue(env, "PATH")) + "\"\n")
	b.WriteString(`Environment="ROTA_HOME=` + unitEscape(store) + "\"\n")
	if d := envValue(env, "CLAUDE_CONFIG_DIR"); d != "" {
		b.WriteString(`Environment="CLAUDE_CONFIG_DIR=` + unitEscape(d) + "\"\n")
	}
	for _, e := range carriedIn(env) {
		b.WriteString(`Environment="` + unitEscape(e) + "\"\n")
	}
	// TimeoutStopSec, as the plist's ExitTimeOut: a stopping daemon may be
	// waiting for a refresh's answer, and the manager's default is the
	// administrator's to change.
	b.WriteString("KillMode=process\nTimeoutStopSec=60\nRestart=on-failure\nRestartSec=5\n\n[Install]\nWantedBy=default.target\n")
	return b.String()
}

// userManagerRuns says whether a systemd user manager may be running for
// uid, as can be told without the bus, which is the only way to ask it what
// its units are doing: it is the process of uid's whose argv is systemd
// --user, under procDir, and its cgroup is user@uid.service, under
// cgroupDir on the unified layout or in its systemd tree on the legacy one.
// Only when neither shows one is it taken to be gone; a procDir that cannot
// be read may be hiding one, and so may one with no self in it, which is
// not a /proc that shows even this process: an empty mount point, say.
func userManagerRuns(procDir, cgroupDir string, uid int) bool {
	slice := fmt.Sprintf("user.slice/user-%d.slice/user@%d.service", uid, uid)
	for _, p := range []string{filepath.Join(cgroupDir, slice), filepath.Join(cgroupDir, "systemd", slice)} {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}
	if _, err := os.Lstat(filepath.Join(procDir, "self")); err != nil {
		return true
	}
	entries, err := os.ReadDir(procDir)
	if err != nil {
		return true
	}
	owner := fmt.Sprintf("Uid:\t%d\t", uid)
	for _, e := range entries {
		if strings.Trim(e.Name(), "0123456789") != "" {
			continue
		}
		status, err := os.ReadFile(filepath.Join(procDir, e.Name(), "status"))
		if err != nil || !strings.Contains(string(status), "\n"+owner) {
			continue // gone meanwhile, or somebody else's
		}
		raw, err := os.ReadFile(filepath.Join(procDir, e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		argv := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
		if filepath.Base(argv[0]) == "systemd" && slices.Contains(argv[1:], "--user") {
			return true
		}
	}
	return false
}

func xmlEsc(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func launchdPlist(label, exe, store string, env []string) string {
	var b strings.Builder
	str := func(k, v string) {
		b.WriteString("\t<key>" + xmlEsc(k) + "</key>\n\t<string>" + xmlEsc(v) + "</string>\n")
	}
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
`)
	str("Label", label)
	b.WriteString("\t<key>ProgramArguments</key>\n\t<array>\n")
	for _, a := range []string{exe, "serve", "start", "--foreground"} {
		b.WriteString("\t\t<string>" + xmlEsc(a) + "</string>\n")
	}
	b.WriteString("\t</array>\n\t<key>EnvironmentVariables</key>\n\t<dict>\n")
	ev := func(k, v string) { b.WriteString("\t\t<key>" + k + "</key>\n\t\t<string>" + xmlEsc(v) + "</string>\n") }
	ev("PATH", envValue(env, "PATH"))
	ev("ROTA_HOME", store)
	if d := envValue(env, "CLAUDE_CONFIG_DIR"); d != "" {
		ev("CLAUDE_CONFIG_DIR", d)
	}
	for _, e := range carriedIn(env) {
		k, v, _ := strings.Cut(e, "=")
		ev(k, v)
	}
	b.WriteString("\t</dict>\n")
	b.WriteString("\t<key>RunAtLoad</key>\n\t<true/>\n")
	b.WriteString("\t<key>KeepAlive</key>\n\t<dict>\n\t\t<key>SuccessfulExit</key>\n\t\t<false/>\n\t</dict>\n")
	// Interactive, as measured: with no ProcessType, launchd's default, the
	// daemon, its holders and every held CLI, which inherit it, ran at
	// priority 20 under a ceiling of 20 at UTILITY QoS; with Interactive at
	// 31 under 63, as under a daemon started by hand. Held CLIs are typed
	// into by people.
	str("ProcessType", "Interactive")
	b.WriteString("\t<key>AbandonProcessGroup</key>\n\t<true/>\n")
	// launchd kills what has not exited twenty seconds after SIGTERM by
	// default, and a stopping daemon may be waiting for a refresh's answer.
	b.WriteString("\t<key>ExitTimeOut</key>\n\t<integer>60</integer>\n")
	str("StandardOutPath", "/dev/null")
	str("StandardErrorPath", "/dev/null")
	b.WriteString("</dict>\n</plist>\n")
	return b.String()
}
