package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

func TestStaleOptionsLogsRepairWithoutValues(t *testing.T) {
	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	previousRunner := runStaleOptionsWP
	runStaleOptionsWP = func(context.Context, string, string, ...string) (string, error) {
		return `{"ext":true,"stale":2,"names":["active_plugins","home"],"repaired":true,"value":"SENSITIVE_OPTION_VALUE"}`, nil
	}
	t.Cleanup(func() { runStaleOptionsWP = previousRunner })

	_, err := wordpressCacheStaleOptionsHandler(context.Background(), json.RawMessage(`{"os_user":"tenant","install_path":"/site","repair":true}`))
	if err != nil {
		t.Fatal(err)
	}
	output := logs.String()
	for _, expected := range []string{"wp stale options repaired", "os_user=tenant", "install_path=/site", "stale=2", "active_plugins", "home"} {
		if !strings.Contains(output, expected) {
			t.Errorf("log %q does not contain %q", output, expected)
		}
	}
	if strings.Contains(output, "SENSITIVE_OPTION_VALUE") {
		t.Fatalf("log leaked an option value: %s", output)
	}
}

func TestStaleOptionsParamsValidation(t *testing.T) {
	for _, raw := range []string{`{}`, `{"os_user":"u"}`, `{"install_path":"/site"}`} {
		_, err := wordpressCacheStaleOptionsHandler(context.Background(), json.RawMessage(raw))
		var agentErr *agentwire.AgentError
		if !errors.As(err, &agentErr) || agentErr.Code != agentwire.CodeInvalidArgument {
			t.Errorf("input %s: got error %v, want invalid argument", raw, err)
		}
	}
}

func TestStaleOptionsRepairPrefixAndOutputHandling(t *testing.T) {
	plain, err := staleOptionsPHP(false)
	if err != nil {
		t.Fatal(err)
	}
	repair, err := staleOptionsPHP(true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(plain, "$") || strings.HasPrefix(repair, "$") || strings.Contains(plain, "${") || strings.Contains(repair, "${") {
		t.Fatalf("unexpected repair prefix: plain=%q repair=%q", plain[:min(40, len(plain))], repair[:min(60, len(repair))])
	}

	oldRunner := runStaleOptionsWP
	t.Cleanup(func() { runStaleOptionsWP = oldRunner })
	seenCode := ""
	runStaleOptionsWP = func(_ context.Context, _ string, _ string, args ...string) (string, error) {
		seenCode = args[1]
		return `{"ext":true,"stale":0,"names":[],"repaired":false}`, nil
	}
	if _, err := wordpressCacheStaleOptionsHandler(context.Background(), json.RawMessage(`{"os_user":"u","install_path":"/site"}`)); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(seenCode, "$") {
		t.Fatal("non-repair request selected repair PHP")
	}
	if _, err := wordpressCacheStaleOptionsHandler(context.Background(), json.RawMessage(`{"os_user":"u","install_path":"/site","repair":true}`)); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(seenCode, "if (true) { $jabali_repair = true; }") {
		t.Fatal("repair request did not select repair PHP")
	}

	runStaleOptionsWP = func(context.Context, string, string, ...string) (string, error) {
		return strings.Repeat("x", maxStaleOptionsOutput+1), nil
	}
	got, err := wordpressCacheStaleOptionsHandler(context.Background(), json.RawMessage(`{"os_user":"u","install_path":"/site"}`))
	if err != nil || got.(map[string]any)["checked"] != false {
		t.Fatalf("oversize output = %#v, %v; want unchecked result", got, err)
	}
	runStaleOptionsWP = func(context.Context, string, string, ...string) (string, error) { return "not json", nil }
	got, err = wordpressCacheStaleOptionsHandler(context.Background(), json.RawMessage(`{"os_user":"u","install_path":"/site"}`))
	if err != nil || got.(map[string]any)["checked"] != false {
		t.Fatalf("bad JSON = %#v, %v; want unchecked result", got, err)
	}
	runStaleOptionsWP = func(context.Context, string, string, ...string) (string, error) {
		return "wp failed", errors.New("exit status 1")
	}
	got, err = wordpressCacheStaleOptionsHandler(context.Background(), json.RawMessage(`{"os_user":"u","install_path":"/site"}`))
	result, ok := got.(map[string]any)
	if err != nil || !ok || result["checked"] != false || result["detail"] != "wp failed" {
		t.Fatalf("wp failure = %#v, %v; want unchecked result with detail", got, err)
	}
}

func TestRunWPAsTenantOutRejectsUnsafeEvalCode(t *testing.T) {
	for _, code := range []string{"$flag = true;", "if (${FLAG}) {}"} {
		_, err := runWPAsTenantOut(context.Background(), "tenant", "/site", "eval", code)
		if err == nil || !strings.Contains(err.Error(), "unsafe for systemd-run argv expansion") {
			t.Errorf("code %q: error = %v, want clear argv-expansion rejection", code, err)
		}
	}
}

func TestStaleOptionsRepairCodeIsSingleSafeSystemdArgvElement(t *testing.T) {
	code, err := staleOptionsPHP(true)
	if err != nil {
		t.Fatal(err)
	}
	cmd := buildSystemdRunCmd(context.Background(), "tenant", "wp", "eval", code, "--skip-plugins", "--skip-themes", "--path=/site")
	idx := -1
	for i, arg := range cmd.Args {
		if arg == code {
			if idx != -1 {
				t.Fatal("repair PHP appears multiple times in systemd-run argv")
			}
			idx = i
		}
	}
	if idx < 0 || strings.HasPrefix(cmd.Args[idx], "$") || strings.Contains(cmd.Args[idx], "${") {
		t.Fatalf("repair PHP is not one safe systemd-run argv element: %q", cmd.Args)
	}
}

func TestStaleOptionsPHP(t *testing.T) {
	php, err := exec.LookPath("php")
	if err != nil {
		t.Skip("php CLI not installed")
	}
	script, err := staleOptionsPHP(false)
	if err != nil {
		t.Fatal(err)
	}
	repairScript, err := staleOptionsPHP(true)
	if err != nil {
		t.Fatal(err)
	}
	base := `<?php
define('ARRAY_A', 'ARRAY_A');
$cache = array(); $dbRows = array(); $deleted = array(); $ext = true; $queries = array(); $prepared = array(); $notoptionRows = array();
function wp_using_ext_object_cache() { global $ext; return $ext; }
function wp_cache_get($key, $group) { global $cache; return isset($cache[$key]) ? $cache[$key] : false; }
function wp_cache_delete($key, $group) { global $deleted; $deleted[] = $key; return true; }
function wp_autoload_values_to_autoload() { return array('yes', 'on'); }
function maybe_serialize($value) { return is_string($value) ? $value : serialize($value); }
class StubDB {
    public $options = 'wp_options';
    function prepare($sql, $args) { global $prepared; $prepared[] = array('sql' => $sql, 'args' => $args); return $sql; }
    function get_results($sql, $format) { global $dbRows, $queries; $queries[] = $sql; return $dbRows; }
    function get_col($sql) { global $notoptionRows, $queries; $queries[] = $sql; return $notoptionRows; }
}
$wpdb = new StubDB();
`
	cases := []struct {
		name          string
		setup         string
		repair        bool
		stale         int
		names         string
		deletes       int
		value         string
		checkValueSQL bool
		checkNameSQL  bool
	}{
		{name: "no external cache", setup: "$ext = false;", stale: 0},
		{name: "nothing cached", setup: "$dbRows = array(array('option_name'=>'a','option_value'=>'1','autoload'=>'yes'), array('option_name'=>'b','option_value'=>'2','autoload'=>'yes')); $cache = array('alloptions' => false);", stale: 0},
		{name: "equal", setup: "$dbRows = array(array('option_name'=>'a','option_value'=>'v','autoload'=>'yes')); $cache = array('alloptions'=>array('a'=>'v'));", stale: 0},
		{name: "cached true scalar", setup: "$dbRows = array(array('option_name'=>'a','option_value'=>'1','autoload'=>'yes')); $cache = array('alloptions'=>array('a'=>true));", stale: 0},
		{name: "cached false scalar", setup: "$dbRows = array(array('option_name'=>'a','option_value'=>'','autoload'=>'yes')); $cache = array('alloptions'=>array('a'=>false));", stale: 0},
		{name: "cached integer scalar", setup: "$dbRows = array(array('option_name'=>'a','option_value'=>'5','autoload'=>'yes')); $cache = array('alloptions'=>array('a'=>5));", stale: 0},
		{name: "cached array matches serialized database value", setup: "$dbRows = array(array('option_name'=>'a','option_value'=>'a:1:{i:0;s:1:\"x\";}','autoload'=>'yes')); $cache = array('alloptions'=>array('a'=>array('x')));", stale: 0},
		{name: "differing strings", setup: "$dbRows = array(array('option_name'=>'a','option_value'=>'b','autoload'=>'yes')); $cache = array('alloptions'=>array('a'=>'a'));", stale: 1, names: "a"},
		{name: "differing value", setup: "$dbRows = array(array('option_name'=>'secret','option_value'=>'DB_SECRET','autoload'=>'yes')); $cache = array('alloptions'=>array('secret'=>'OLD_SECRET'));", stale: 1, names: "secret", value: "OLD_SECRET"},
		{name: "stale array option", setup: "$dbRows = array(array('option_name'=>'active_plugins','option_value'=>'a:1:{i:0;s:3:\"old\";}','autoload'=>'yes')); $cache = array('alloptions'=>array('active_plugins'=>array('new')));", stale: 1, names: "active_plugins", checkValueSQL: true},
		{name: "serialized object value does not fatal", setup: "$object = (object) array('x'=>1); $serialized = serialize($object); $dbRows = array(array('option_name'=>'object_opt','option_value'=>$serialized,'autoload'=>'yes')); $cache = array('alloptions'=>array('object_opt'=>$object));", stale: 0, checkValueSQL: true},
		{name: "extra cached key", setup: "$dbRows = array(); $cache = array('alloptions'=>array('extra'=>'v'));", stale: 1, names: "extra"},
		{name: "missing key", setup: "$dbRows = array(array('option_name'=>'missing','option_value'=>'v','autoload'=>'yes')); $cache = array('alloptions'=>array());", stale: 1, names: "missing"},
		{name: "notoptions hit", setup: "$cache = array('alloptions'=>array(), 'notoptions'=>array('nope'=>true)); $notoptionRows = array('nope');", stale: 1, names: "nope", checkNameSQL: true},
		{name: "repair clears both", setup: "$dbRows = array(array('option_name'=>'a','option_value'=>'v','autoload'=>'yes')); $cache = array('alloptions'=>array());", repair: true, stale: 1, names: "a", deletes: 2},
		{name: "repair leaves clean cache", setup: "$dbRows = array(array('option_name'=>'a','option_value'=>'v','autoload'=>'yes')); $cache = array('alloptions'=>array('a'=>'v'));", repair: true, stale: 0, deletes: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := script
			if tc.repair {
				body = repairScript
			}
			dir := t.TempDir()
			embedded := filepath.Join(dir, "embedded.php")
			file := filepath.Join(dir, "case.php")
			if err := os.WriteFile(embedded, []byte("<?php\n"+body), 0o600); err != nil {
				t.Fatal(err)
			}
			content := base + tc.setup + "\ninclude " + phpQuote(embedded) + ";\necho json_encode(array('queries' => $queries, 'prepared' => $prepared)), \"\\n\";\necho json_encode(array('deleted' => $deleted)), \"\\n\";\n"
			if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command(php, file).CombinedOutput()
			if err != nil {
				t.Fatalf("php: %v: %s", err, out)
			}
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			var result struct {
				Ext      bool     `json:"ext"`
				Stale    int      `json:"stale"`
				Names    []string `json:"names"`
				Repaired bool     `json:"repaired"`
			}
			if err := json.Unmarshal([]byte(lines[0]), &result); err != nil {
				t.Fatalf("decode %q: %v", out, err)
			}
			if tc.name == "no external cache" {
				if result.Ext {
					t.Fatal("ext=true, want false")
				}
				return
			}
			if result.Stale != tc.stale {
				t.Fatalf("stale=%d, want %d", result.Stale, tc.stale)
			}
			if result.Repaired != (tc.repair && tc.stale > 0) {
				t.Fatalf("repaired=%v, want %v", result.Repaired, tc.repair && tc.stale > 0)
			}
			if tc.names != "" && strings.Join(result.Names, ",") != tc.names {
				t.Fatalf("names=%v, want %s", result.Names, tc.names)
			}
			if tc.name == "differing value" && strings.Contains(string(out), tc.value) {
				t.Fatalf("output leaked option value: %s", out)
			}
			var queryResult struct {
				Queries  []string `json:"queries"`
				Prepared []struct {
					SQL  string   `json:"sql"`
					Args []string `json:"args"`
				} `json:"prepared"`
			}
			if err := json.Unmarshal([]byte(lines[1]), &queryResult); err != nil {
				t.Fatalf("decode query trace %q: %v", out, err)
			}
			if tc.checkValueSQL {
				if len(queryResult.Prepared) == 0 || !strings.Contains(queryResult.Prepared[0].SQL, "SELECT option_name, option_value FROM wp_options WHERE autoload IN (%s,%s)") {
					t.Fatalf("value query is not autoload-filtered/prepared: %+v", queryResult.Prepared)
				}
			}
			if tc.checkNameSQL {
				if len(queryResult.Prepared) != 2 || queryResult.Prepared[1].SQL != "SELECT option_name FROM wp_options WHERE option_name IN (%s)" {
					t.Fatalf("notoptions query is not name-only/prepared: %+v", queryResult.Prepared)
				}
			}
			var deleteResult struct {
				Deleted []string `json:"deleted"`
			}
			if err := json.Unmarshal([]byte(lines[2]), &deleteResult); err != nil {
				t.Fatalf("decode deletes %q: %v", out, err)
			}
			if len(deleteResult.Deleted) != tc.deletes {
				t.Fatalf("deleted=%v, want %d deletes", deleteResult.Deleted, tc.deletes)
			}
			if tc.repair && tc.deletes > 0 && strings.Join(deleteResult.Deleted, ",") != "alloptions,notoptions" {
				t.Fatalf("deleted=%v, want both option caches", deleteResult.Deleted)
			}
		})
	}
}

func phpQuote(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}
