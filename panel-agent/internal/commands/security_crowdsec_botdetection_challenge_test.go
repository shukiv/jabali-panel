package commands

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/appseccfg"
)

func TestVersionAtLeastPatch(t *testing.T) {
	cases := []struct {
		v    string
		want bool
	}{
		{"v1.8.3-debian-pragmatic-amd64-cc76dbbc", true},
		{"1.8.3", true},
		{"1.8.10", true}, // numeric, not text: 10 > 3
		{"v1.9.0", true},
		{"v2.0.0", true},
		{"1.8.2", false},
		{"v1.8.0-debian-pragmatic-amd64-cc76dbbc", false},
		{"1.7.9", false},
		{"0.9.9", false},
		{"1.8", false}, // no patch number: not known to be >= 1.8.3
		{"1.8.x", false},
		{"", false},
		{"garbage", false},
	}
	for _, c := range cases {
		if got := versionAtLeastPatch(c.v, 1, 8, 3); got != c.want {
			t.Errorf("versionAtLeastPatch(%q, 1, 8, 3) = %v, want %v", c.v, got, c.want)
		}
	}
}

const (
	testChallengePage  = `<!DOCTYPE html><html><head><title>t</title></head><body><p>one</p>{{.CrowdsecChallenge}}</body></html>`
	testChallengePage2 = `<!DOCTYPE html><html><head><title>t</title></head><body><p>two</p>{{.CrowdsecChallenge}}</body></html>`
	challengeYAMLBlock = "challenge:\n  template_path: jabali/challenge.html\n"
)

// challengeEnv is a bot-detection-on host in a temp dir: the configs, the
// CrowdSec data dir and every exec the handlers make.
type challengeEnv struct {
	t       *testing.T
	version string          // what `cscli version` prints; "" = the command fails
	fail    map[string]bool // exec calls that exit non-zero
	out     map[string]string
	calls   []string
}

func newChallengeEnv(t *testing.T, version string) *challengeEnv {
	t.Helper()
	e := &challengeEnv{t: t, version: version, fail: map[string]bool{}, out: map[string]string{}}
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	prevExempt, prevAcquis, prevRule, prevPage, prevUID := botExemptConfigPath, appsecAcquisPath, appsecRulePath, challengePagePath, challengePageDirUID
	prevWebmail, prevExec, prevMasked, prevWatch := appsecWebmailHostsPath, execCommandContext, crowdsecMasked, appsecWatchExpected
	botExemptConfigPath = filepath.Join(dir, "appsec-configs", "jabali-bot-exempt.yaml")
	appsecRulePath = filepath.Join(dir, "appsec-configs", "jabali-appsec.yaml")
	appsecAcquisPath = filepath.Join(dir, "acquis.d", "jabali-appsec.yaml")
	challengePagePath = filepath.Join(dataDir, "jabali", "challenge.html")
	challengePageDirUID = uint32(os.Getuid())
	appsecWebmailHostsPath = filepath.Join(dir, "webmail-hosts.list")
	crowdsecMasked = func(context.Context) bool { return false }
	appsecWatchExpected = func() bool { return false }
	setLastEngineVersion("")
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		call := strings.Join(append([]string{name}, args...), " ")
		e.calls = append(e.calls, call)
		switch {
		case e.fail[call]:
			return exec.CommandContext(ctx, "false")
		case call == "cscli version":
			if e.version == "" {
				return exec.CommandContext(ctx, "false")
			}
			return exec.CommandContext(ctx, "printf", "%s", "version: "+e.version+"\nCodename: alphaga\n")
		}
		if o, ok := e.out[call]; ok {
			return exec.CommandContext(ctx, "printf", "%s", o)
		}
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() {
		botExemptConfigPath, appsecAcquisPath, appsecRulePath, challengePagePath, challengePageDirUID = prevExempt, prevAcquis, prevRule, prevPage, prevUID
		appsecWebmailHostsPath, execCommandContext, crowdsecMasked, appsecWatchExpected = prevWebmail, prevExec, prevMasked, prevWatch
		setLastEngineVersion("")
	})
	for _, d := range []string{filepath.Dir(botExemptConfigPath), filepath.Dir(appsecAcquisPath)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Bot detection on, as botdetection.set leaves it.
	e.write(appsecRulePath, renderJabaliAppsec("off", nil, "balanced", "all"))
	return e
}

func setLastEngineVersion(v string) {
	lastEngineVersionMu.Lock()
	lastEngineVersion = v
	lastEngineVersionMu.Unlock()
}

func (e *challengeEnv) write(path, body string) {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

// read returns a file's content and whether it exists.
func (e *challengeEnv) read(path string) (string, bool) {
	e.t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "", false
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return string(b), true
}

// refresh calls the handler; page nil is a panel that sends no page.
func (e *challengeEnv) refresh(page *string) (reloaded bool, err error) {
	e.t.Helper()
	e.calls = nil
	params := map[string]any{}
	if page != nil {
		params["challenge_page"] = *page
	}
	raw, merr := json.Marshal(params)
	if merr != nil {
		e.t.Fatal(merr)
	}
	out, err := csBotDetectionRefreshExemptHandler(context.Background(), raw)
	if err != nil {
		return false, err
	}
	return out.(map[string]any)["reloaded"].(bool), nil
}

func (e *challengeEnv) ran(call string) bool {
	for _, c := range e.calls {
		if c == call {
			return true
		}
	}
	return false
}

// assertPageInvariant: the exempt config names the page only while the page
// file is on disk.
func (e *challengeEnv) assertPageInvariant() {
	e.t.Helper()
	exempt, _ := e.read(botExemptConfigPath)
	if _, ok := e.read(challengePagePath); !ok && strings.Contains(exempt, "template_path") {
		e.t.Fatalf("the exempt config names a challenge page that is not on disk:\n%s", exempt)
	}
}

func strPtr(s string) *string { return &s }

// CrowdSec before 1.8.3 does not start with challenge.template_path, so there
// the page is not written and the key never is.
func TestBotDetectionRefreshExempt_OldEngineIgnoresChallengePage(t *testing.T) {
	for _, version := range []string{"v1.8.2-debian-pragmatic-amd64-abc", "v1.8.0", ""} {
		e := newChallengeEnv(t, version)
		reloaded, err := e.refresh(strPtr(testChallengePage))
		if err != nil {
			t.Fatalf("engine %q: %v", version, err)
		}
		if !reloaded {
			t.Errorf("engine %q: the first refresh writes the exemptions and reloads", version)
		}
		exempt, _ := e.read(botExemptConfigPath)
		if strings.Contains(exempt, "template_path") || strings.Contains(exempt, "challenge:") {
			t.Errorf("engine %q: the exempt config names a challenge page:\n%s", version, exempt)
		}
		if !strings.Contains(exempt, "jabali-acme-http01") {
			t.Errorf("engine %q: the exemptions were not written:\n%s", version, exempt)
		}
		if _, ok := e.read(challengePagePath); ok {
			t.Errorf("engine %q: the page was written", version)
		}
		// An invalid page is ignored too, not an error: nothing reads it.
		if _, err := e.refresh(strPtr("<p>no token</p>")); err != nil {
			t.Errorf("engine %q: an unused page failed the refresh: %v", version, err)
		}
	}
}

func TestBotDetectionRefreshExempt_WritesChallengePage(t *testing.T) {
	e := newChallengeEnv(t, "v1.8.3-debian-pragmatic-amd64-abc")
	reloaded, err := e.refresh(strPtr(testChallengePage))
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded {
		t.Fatal("reloaded = false, want true")
	}
	if got, _ := e.read(challengePagePath); got != testChallengePage {
		t.Fatalf("page on disk = %q, want the page sent", got)
	}
	if fi, err := os.Stat(challengePagePath); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("page mode = %v (err %v), want 0644", fi.Mode().Perm(), err)
	}
	if fi, err := os.Stat(filepath.Dir(challengePagePath)); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("page dir mode = %v (err %v), want 0755", fi.Mode().Perm(), err)
	}
	exempt, _ := e.read(botExemptConfigPath)
	if !strings.HasSuffix(exempt, challengeYAMLBlock) || strings.Count(exempt, "template_path") != 1 {
		t.Fatalf("the exempt config does not end with the challenge block:\n%s", exempt)
	}
	// crowdsec -t checks the pair before the reload.
	test, reload := -1, -1
	for i, c := range e.calls {
		switch c {
		case "crowdsec -t":
			test = i
		case "systemctl reload crowdsec":
			reload = i
		}
	}
	if test < 0 || reload < 0 || test > reload {
		t.Fatalf("want `crowdsec -t` then a reload, got %q", e.calls)
	}

	// Steady state: nothing differs, so nothing is validated or reloaded.
	reloaded, err = e.refresh(strPtr(testChallengePage))
	if err != nil || reloaded {
		t.Fatalf("second refresh: reloaded = %v, err = %v; want a no-op", reloaded, err)
	}
	if e.ran("crowdsec -t") || e.ran("systemctl reload crowdsec") {
		t.Fatalf("an unchanged refresh ran %q", e.calls)
	}

	// An edited page alone (same config) is validated and reloaded: CrowdSec
	// reads the file once, at load.
	reloaded, err = e.refresh(strPtr(testChallengePage2))
	if err != nil || !reloaded {
		t.Fatalf("edited page: reloaded = %v, err = %v; want a reload", reloaded, err)
	}
	if got, _ := e.read(challengePagePath); got != testChallengePage2 {
		t.Fatalf("page on disk = %q, want the edited page", got)
	}
	if !e.ran("crowdsec -t") {
		t.Fatal("the edited page was not validated")
	}
}

// A config CrowdSec refuses must leave both files exactly as they were, and
// the running CrowdSec alone.
func TestBotDetectionRefreshExempt_ValidationFailureRestoresBothFiles(t *testing.T) {
	t.Run("first page", func(t *testing.T) {
		e := newChallengeEnv(t, "1.8.3")
		const oldExempt = "name: crowdsecurity/jabali-bot-exempt\n# previous\n"
		e.write(botExemptConfigPath, oldExempt)
		e.fail["crowdsec -t"] = true
		if _, err := e.refresh(strPtr(testChallengePage)); err == nil {
			t.Fatal("want an error when crowdsec -t fails")
		}
		if got, _ := e.read(botExemptConfigPath); got != oldExempt {
			t.Fatalf("exempt config = %q, want the previous bytes", got)
		}
		if _, ok := e.read(challengePagePath); ok {
			t.Fatal("the page file was left behind; it did not exist before")
		}
		if e.ran("systemctl reload crowdsec") || e.ran("systemctl restart crowdsec") {
			t.Fatalf("crowdsec was reloaded after a failed validation: %q", e.calls)
		}
	})
	t.Run("edited page", func(t *testing.T) {
		e := newChallengeEnv(t, "1.8.3")
		if _, err := e.refresh(strPtr(testChallengePage)); err != nil {
			t.Fatal(err)
		}
		exemptBefore, _ := e.read(botExemptConfigPath)
		e.fail["crowdsec -t"] = true
		if _, err := e.refresh(strPtr(testChallengePage2)); err == nil {
			t.Fatal("want an error when crowdsec -t fails")
		}
		if got, _ := e.read(challengePagePath); got != testChallengePage {
			t.Fatalf("page = %q, want the previous page", got)
		}
		if got, _ := e.read(botExemptConfigPath); got != exemptBefore {
			t.Fatalf("exempt config changed:\n%s", got)
		}
		if e.ran("systemctl reload crowdsec") {
			t.Fatal("crowdsec was reloaded after a failed validation")
		}
		e.assertPageInvariant()
	})
}

func TestBotDetectionRefreshExempt_InvalidPageWritesNothing(t *testing.T) {
	e := newChallengeEnv(t, "1.8.3")
	if _, err := e.refresh(strPtr(testChallengePage)); err != nil {
		t.Fatal(err)
	}
	exemptBefore, _ := e.read(botExemptConfigPath)
	// A new exemption is pending too: it must wait with the page.
	if _, err := appseccfg.WriteWebmailHosts(appsecWebmailHostsPath, []string{"mail.example.com"}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "<html><body>no token</body></html>", "<html><body><!-- {{.CrowdsecChallenge}} --></body></html>"} {
		_, err := e.refresh(strPtr(bad))
		if err == nil || !strings.Contains(err.Error(), "bot challenge page refused") {
			t.Fatalf("page %q: err = %v, want the page refused", bad, err)
		}
		if got, _ := e.read(challengePagePath); got != testChallengePage {
			t.Fatalf("page %q replaced the page on disk with %q", bad, got)
		}
		if got, _ := e.read(botExemptConfigPath); got != exemptBefore {
			t.Fatalf("page %q: the exempt config changed", bad)
		}
		if e.ran("crowdsec -t") || e.ran("systemctl reload crowdsec") {
			t.Fatalf("page %q: ran %q", bad, e.calls)
		}
	}
}

// A panel from before the page sends no page: the file on disk stays, and
// decides whether the config names it.
func TestBotDetectionRefreshExempt_NoPageParamKeepsPageOnDisk(t *testing.T) {
	e := newChallengeEnv(t, "1.8.3")
	if _, err := e.refresh(nil); err != nil {
		t.Fatal(err)
	}
	if exempt, _ := e.read(botExemptConfigPath); strings.Contains(exempt, "template_path") {
		t.Fatalf("no page on disk, yet the config names one:\n%s", exempt)
	}
	if _, ok := e.read(challengePagePath); ok {
		t.Fatal("a page was written without a page param")
	}

	if _, err := e.refresh(strPtr(testChallengePage)); err != nil {
		t.Fatal(err)
	}
	reloaded, err := e.refresh(nil)
	if err != nil || reloaded {
		t.Fatalf("no param with a valid page on disk: reloaded = %v, err = %v; want a no-op", reloaded, err)
	}
	if got, _ := e.read(challengePagePath); got != testChallengePage {
		t.Fatalf("the page on disk changed to %q", got)
	}
	if exempt, _ := e.read(botExemptConfigPath); !strings.HasSuffix(exempt, challengeYAMLBlock) {
		t.Fatalf("the config dropped the page:\n%s", exempt)
	}

	// A page on disk that no longer passes is not named.
	e.write(challengePagePath, "<html><body>broken by hand</body></html>")
	if _, err := e.refresh(nil); err != nil {
		t.Fatal(err)
	}
	if exempt, _ := e.read(botExemptConfigPath); strings.Contains(exempt, "template_path") {
		t.Fatalf("the config names a page that fails the checks:\n%s", exempt)
	}
	// Empty params (other callers) are no page param either.
	if _, err := csBotDetectionRefreshExemptHandler(context.Background(), nil); err != nil {
		t.Fatalf("nil params: %v", err)
	}
}

// One failed `cscli version` must not drop the page for a pass; with no
// version ever read, the page is not used.
func TestBotDetectionRefreshExempt_VersionReadFailure(t *testing.T) {
	e := newChallengeEnv(t, "1.8.3")
	if _, err := e.refresh(strPtr(testChallengePage)); err != nil {
		t.Fatal(err)
	}
	e.version = "" // cscli version fails
	reloaded, err := e.refresh(strPtr(testChallengePage))
	if err != nil || reloaded {
		t.Fatalf("transient version failure: reloaded = %v, err = %v; want a no-op", reloaded, err)
	}
	if !e.ran("cscli version") {
		t.Fatal("the version was not read again")
	}
	if exempt, _ := e.read(botExemptConfigPath); !strings.HasSuffix(exempt, challengeYAMLBlock) {
		t.Fatalf("template_path was dropped on a failed version read:\n%s", exempt)
	}

	// A version that does read wins over the remembered one.
	e.version = "1.8.2"
	if reloaded, err := e.refresh(strPtr(testChallengePage)); err != nil || !reloaded {
		t.Fatalf("downgrade: reloaded = %v, err = %v; want the config rewritten", reloaded, err)
	}
	if exempt, _ := e.read(botExemptConfigPath); strings.Contains(exempt, "template_path") {
		t.Fatalf("template_path kept on 1.8.2:\n%s", exempt)
	}
	if got, _ := e.read(challengePagePath); got != testChallengePage {
		t.Fatal("the unreferenced page file should stay on disk")
	}

	// Nothing remembered and nothing readable: fail closed.
	setLastEngineVersion("")
	e.version = ""
	if _, err := e.refresh(strPtr(testChallengePage)); err != nil {
		t.Fatal(err)
	}
	if exempt, _ := e.read(botExemptConfigPath); strings.Contains(exempt, "template_path") {
		t.Fatalf("template_path written with no engine version known:\n%s", exempt)
	}
}

// The page directory must be a real directory owned by root.
func TestBotDetectionRefreshExempt_RefusesUnsafePageDir(t *testing.T) {
	t.Run("symlink", func(t *testing.T) {
		e := newChallengeEnv(t, "1.8.3")
		target := t.TempDir()
		if err := os.Symlink(target, filepath.Dir(challengePagePath)); err != nil {
			t.Fatal(err)
		}
		if _, err := e.refresh(strPtr(testChallengePage)); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("err = %v, want the symlink refused", err)
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Fatalf("wrote through the symlink: %v", entries)
		}
		if _, ok := e.read(botExemptConfigPath); ok {
			t.Fatal("the exempt config was written though the page was refused")
		}
		// A valid page behind the symlink is not used either.
		e.write(filepath.Join(target, "challenge.html"), testChallengePage)
		if _, err := e.refresh(nil); err != nil {
			t.Fatal(err)
		}
		if exempt, _ := e.read(botExemptConfigPath); strings.Contains(exempt, "template_path") {
			t.Fatalf("the config names a page behind a symlink:\n%s", exempt)
		}
	})
	t.Run("not owned by root", func(t *testing.T) {
		e := newChallengeEnv(t, "1.8.3")
		challengePageDirUID = uint32(os.Getuid()) + 1
		if _, err := e.refresh(strPtr(testChallengePage)); err == nil || !strings.Contains(err.Error(), "not owned by root") {
			t.Fatalf("err = %v, want the directory's owner refused", err)
		}
		if _, ok := e.read(challengePagePath); ok {
			t.Fatal("the page was written into a directory of the wrong owner")
		}
		e.assertPageInvariant()
	})
}

const botLeavesJSON = `{"appsec-configs":[{"name":"crowdsecurity/appsec-bot-challenge-scoring"},{"name":"crowdsecurity/appsec-bot-challenge-scoring-balanced"}]}`

// Turning detection on names the page by the refresh's rule, so the next
// refresh finds nothing to change.
func TestBotDetectionApplyOn_ChallengePage(t *testing.T) {
	e := newChallengeEnv(t, "1.8.3")
	e.out["cscli appsec-configs list -o json"] = botLeavesJSON
	if _, err := botDetectionApplyOn(context.Background(), "balanced", "all", "off", nil); err != nil {
		t.Fatal(err)
	}
	if exempt, _ := e.read(botExemptConfigPath); strings.Contains(exempt, "template_path") {
		t.Fatalf("no page on disk yet, but the config names one:\n%s", exempt)
	}
	if _, err := e.refresh(strPtr(testChallengePage)); err != nil {
		t.Fatal(err)
	}

	// Off and on again: the page file is still there, so it is named at once.
	if _, err := botDetectionApplyOn(context.Background(), "balanced", "all", "off", nil); err != nil {
		t.Fatal(err)
	}
	if exempt, _ := e.read(botExemptConfigPath); !strings.HasSuffix(exempt, challengeYAMLBlock) {
		t.Fatalf("the page on disk was not named:\n%s", exempt)
	}
	if reloaded, err := e.refresh(strPtr(testChallengePage)); err != nil || reloaded {
		t.Fatalf("refresh after set: reloaded = %v, err = %v; want a no-op (same bytes)", reloaded, err)
	}

	// On 1.8.2 the same page file is not named.
	setLastEngineVersion("")
	e.version = "1.8.2"
	if _, err := botDetectionApplyOn(context.Background(), "balanced", "all", "off", nil); err != nil {
		t.Fatal(err)
	}
	if exempt, _ := e.read(botExemptConfigPath); strings.Contains(exempt, "template_path") {
		t.Fatalf("template_path written on 1.8.2:\n%s", exempt)
	}
}

// A failed validation puts the exempt config back to its bytes, not only
// removes one that was new.
func TestBotDetectionApplyOn_RollbackRestoresExempt(t *testing.T) {
	e := newChallengeEnv(t, "1.8.3")
	e.out["cscli appsec-configs list -o json"] = botLeavesJSON
	const oldExempt = "name: crowdsecurity/jabali-bot-exempt\n# previous\n"
	const oldAcquis = "appsec_config: crowdsecurity/jabali-appsec\n"
	e.write(botExemptConfigPath, oldExempt)
	e.write(appsecAcquisPath, oldAcquis)
	oldAppsec, _ := e.read(appsecRulePath)
	e.fail["crowdsec -t"] = true

	if _, err := botDetectionApplyOn(context.Background(), "permissive", "selected", "off", nil); err == nil {
		t.Fatal("want an error when crowdsec -t fails")
	}
	if got, _ := e.read(botExemptConfigPath); got != oldExempt {
		t.Fatalf("exempt config = %q, want the previous bytes", got)
	}
	if got, _ := e.read(appsecAcquisPath); got != oldAcquis {
		t.Fatalf("acquis = %q, want the previous bytes", got)
	}
	if got, _ := e.read(appsecRulePath); got != oldAppsec {
		t.Fatal("jabali-appsec was not restored")
	}
	if e.ran("systemctl restart crowdsec") {
		t.Fatal("crowdsec was restarted after a failed validation")
	}

	// With no exempt config before, the new one is removed.
	if err := os.Remove(botExemptConfigPath); err != nil {
		t.Fatal(err)
	}
	if _, err := botDetectionApplyOn(context.Background(), "permissive", "selected", "off", nil); err == nil {
		t.Fatal("want an error when crowdsec -t fails")
	}
	if _, ok := e.read(botExemptConfigPath); ok {
		t.Fatal("a new exempt config was left behind after a failed validation")
	}
}

// Turning detection off with a failed validation puts every file back,
// the exempt config included: the restored acquis still names it.
func TestBotDetectionApplyOff_RollbackRestoresExempt(t *testing.T) {
	e := newChallengeEnv(t, "1.8.3")
	const oldExempt = "name: crowdsecurity/jabali-bot-exempt\n# previous\n"
	const oldAcquis = "appsec_configs:\n  - crowdsecurity/jabali-appsec\n  - crowdsecurity/jabali-bot-exempt\n"
	e.write(botExemptConfigPath, oldExempt)
	e.write(appsecAcquisPath, oldAcquis)
	oldAppsec, _ := e.read(appsecRulePath)
	e.fail["crowdsec -t"] = true

	if _, err := botDetectionApplyOff(context.Background(), "off", nil); err == nil {
		t.Fatal("want an error when crowdsec -t fails")
	}
	if got, ok := e.read(botExemptConfigPath); !ok || got != oldExempt {
		t.Fatalf("exempt config = %q (exists %v), want the previous bytes", got, ok)
	}
	if got, _ := e.read(appsecAcquisPath); got != oldAcquis {
		t.Fatalf("acquis = %q, want the previous bytes", got)
	}
	if got, _ := e.read(appsecRulePath); got != oldAppsec {
		t.Fatal("jabali-appsec was not restored")
	}
	if e.ran("systemctl restart crowdsec") {
		t.Fatal("crowdsec was restarted after a failed validation")
	}
}

// A page directory that group or others can write is refused: whoever can
// write it could swap the page CrowdSec publishes.
func TestBotDetectionChallengePageDir_RefusesGroupOrOtherWritable(t *testing.T) {
	mkPageDir := func(t *testing.T, mode os.FileMode) {
		t.Helper()
		dir := filepath.Dir(challengePagePath)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		// Chmod: the mode must not depend on the umask.
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []os.FileMode{0o775, 0o757} {
		t.Run("refresh "+mode.String(), func(t *testing.T) {
			e := newChallengeEnv(t, "1.8.3")
			mkPageDir(t, mode)
			if _, err := e.refresh(strPtr(testChallengePage)); err == nil || !strings.Contains(err.Error(), "is writable by group or others") {
				t.Fatalf("err = %v, want the directory's mode refused", err)
			}
			if _, ok := e.read(challengePagePath); ok {
				t.Fatal("the page was written into a directory others can write")
			}
			if _, ok := e.read(botExemptConfigPath); ok {
				t.Fatal("the exempt config was written though the page was refused")
			}
		})
		t.Run("write "+mode.String(), func(t *testing.T) {
			e := newChallengeEnv(t, "1.8.3")
			mkPageDir(t, mode)
			if err := writeChallengePage(testChallengePage); err == nil || !strings.Contains(err.Error(), "is writable by group or others") {
				t.Fatalf("err = %v, want the directory's mode refused", err)
			}
			if _, ok := e.read(challengePagePath); ok {
				t.Fatal("the page was written into a directory others can write")
			}
		})
	}
	t.Run("0755 passes", func(t *testing.T) {
		e := newChallengeEnv(t, "1.8.3")
		mkPageDir(t, 0o755)
		if err := writeChallengePage(testChallengePage); err != nil {
			t.Fatal(err)
		}
		if reloaded, err := e.refresh(strPtr(testChallengePage2)); err != nil || !reloaded {
			t.Fatalf("refresh: reloaded = %v, err = %v", reloaded, err)
		}
		if got, _ := e.read(challengePagePath); got != testChallengePage2 {
			t.Fatalf("page = %q, want the new page", got)
		}
	})
}
