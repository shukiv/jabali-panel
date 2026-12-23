package commands

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// setupAuditWatchCritical points the verb's second source at a temp file.
func setupAuditWatchCritical(t *testing.T) string {
	t.Helper()
	setupAuditWatch(t)
	old, oldCap := auditWatchCriticalPath, auditWatchCriticalScanCap
	auditWatchCriticalPath = filepath.Join(filepath.Dir(auditWatchLogPath), "audit-critical.log")
	t.Cleanup(func() { auditWatchCriticalPath, auditWatchCriticalScanCap = old, oldCap })
	return auditWatchCriticalPath
}

func TestAuditWatchReadsCriticalLogWhenAuditLogLostTheEvent(t *testing.T) {
	crit := setupAuditWatchCritical(t)
	// audit.log was flooded: it holds only a tmp_exec event. The identity
	// change survives in audit-critical.log (live and rotated) with a summary.
	writeAuditLog(t, auditWatchLogPath,
		auditSample{at: ago(time.Minute), serial: 9, key: `"jabali_tmp_exec"`, uid: "1001", exe: `"/tmp/x"`, paths: []string{`"/tmp/x"`}})
	writeAuditLog(t, crit+".1",
		auditSample{at: ago(5 * time.Hour), serial: 1, key: `"jabali_identity"`, exe: `"/usr/sbin/useradd"`, paths: []string{`"/etc/passwd"`}})
	writeAuditLog(t, crit,
		auditSample{at: ago(2 * time.Hour), serial: 2, key: `"jabali_privilege"`, exe: `"/usr/sbin/visudo"`, paths: []string{`"/etc/sudoers"`}})
	f, err := os.OpenFile(crit, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("jabali_critical_summary time=1 uid=1000 suppressed=95 window=60\n")
	f.Close()

	r, err := callAuditWatch(t, `{}`)
	if err != nil || len(r.Events) != 3 {
		t.Fatalf("events = %+v err=%v", r.Events, err)
	}
	if r.Events[0].Key != "jabali_tmp_exec" || r.Events[1].Key != "jabali_privilege" || r.Events[2].Key != "jabali_identity" {
		t.Errorf("order/keys: %+v", r.Events)
	}
	if r.Truncated || r.Limited {
		t.Errorf("truncated=%v limited=%v", r.Truncated, r.Limited)
	}
	// only the requested key
	r, err = callAuditWatch(t, `{"keys":["jabali_identity"]}`)
	if err != nil || len(r.Events) != 1 || r.Events[0].Exe != "/usr/sbin/useradd" {
		t.Fatalf("identity only: %+v err=%v", r.Events, err)
	}
}

func TestAuditWatchEventInBothLogsReturnedOnce(t *testing.T) {
	crit := setupAuditWatchCritical(t)
	s := auditSample{at: ago(time.Minute), serial: 4, key: `"jabali_identity"`, exe: `"/usr/sbin/useradd"`, paths: []string{`"/etc/passwd"`}}
	writeAuditLog(t, auditWatchLogPath, s)
	writeAuditLog(t, crit, s)
	r, err := callAuditWatch(t, `{}`)
	if err != nil || len(r.Events) != 1 {
		t.Fatalf("events = %+v err=%v", r.Events, err)
	}
	if r.Limited {
		t.Error("limited set for a duplicate")
	}
}

func TestAuditWatchCriticalLogNotOpenedForOtherKeys(t *testing.T) {
	setupAuditWatch(t)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := auditWatchCriticalPath
	auditWatchCriticalPath = filepath.Join(blocker, "audit-critical.log") // ENOTDIR on open
	t.Cleanup(func() { auditWatchCriticalPath = old })
	writeAuditLog(t, auditWatchLogPath,
		auditSample{at: ago(time.Minute), serial: 1, key: `"jabali_tmp_exec"`, uid: "1001", exe: `"/tmp/x"`, paths: []string{`"/tmp/x"`}})

	for _, k := range []string{"jabali_tmp_exec", "jabali_cron", "jabali_php_bypass"} {
		if _, err := callAuditWatch(t, `{"keys":["`+k+`"]}`); err != nil {
			t.Errorf("key %s opened the critical log: %v", k, err)
		}
	}
	// control: a forwarded key does reach the path
	if _, err := callAuditWatch(t, `{"keys":["jabali_identity"]}`); err == nil {
		t.Error("control: the critical log was not read for a forwarded key")
	}
}

func TestAuditWatchFileKeepsOnlyNewest2xLimitGroups(t *testing.T) {
	setupAuditWatch(t)
	var buf bytes.Buffer
	for i := 1; i <= 30; i++ {
		buf.WriteString(auditSample{at: ago(time.Hour).Add(time.Duration(i) * time.Second), serial: i, key: `"jabali_identity"`, paths: []string{`"/etc/passwd"`}}.text())
	}
	evs, evicted, err := scanAuditWatchFile(context.Background(), &buf, false,
		map[string]bool{"jabali_identity": true}, ago(2*time.Hour), map[string]string{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 20 || !evicted {
		t.Fatalf("held %d groups, evicted=%v; want 20, true", len(evs), evicted)
	}
	min := int64(1 << 62)
	for _, e := range evs {
		if e.serial < min {
			min = e.serial
		}
	}
	if min != 11 {
		t.Errorf("oldest kept serial = %d, want 11 (the newest 20 of 30)", min)
	}

	// through the verb: limited is true, the newest events win.
	var samples []auditSample
	for i := 1; i <= 30; i++ {
		samples = append(samples, auditSample{at: ago(time.Hour).Add(time.Duration(i) * time.Second), serial: i, key: `"jabali_identity"`, paths: []string{`"/etc/passwd"`}})
	}
	writeAuditLog(t, auditWatchLogPath, samples...)
	r, err := callAuditWatch(t, `{"limit":5}`)
	if err != nil || len(r.Events) != 5 || !r.Limited {
		t.Fatalf("events=%d limited=%v err=%v", len(r.Events), r.Limited, err)
	}
	if r.Events[0].serial != 30 {
		t.Errorf("newest event serial = %d, want 30", r.Events[0].serial)
	}
}
