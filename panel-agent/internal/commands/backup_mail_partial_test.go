package commands

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

// A backup whose mail stage was skipped or partly failed must not read as
// succeeded: the agent reports the stage so the job finishes as partial, while
// the mailboxes that did export stay restorable.

const (
	partialJobID  = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	partialUserID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
)

type fakeFolder struct {
	id, name, role string
	msgs           int
	fail           bool // Email/query for this folder returns a JMAP error
}

// startFakeStalwart serves a minimal JMAP API: one account per local part, a
// fixed folder list per account, and a blob download for every message.
func startFakeStalwart(t *testing.T, accounts map[string][]fakeFolder) {
	t.Helper()
	folders := func(accountID string) []fakeFolder { return accounts[strings.TrimPrefix(accountID, "acct-")] }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/jmap/download/") {
			_, _ = w.Write([]byte("Subject: x\r\n\r\nbody\r\n"))
			return
		}
		var req jmapRequestBody
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.MethodCalls) != 1 {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		call := req.MethodCalls[0]
		raw, _ := json.Marshal(call.Args)
		var a struct {
			AccountID string         `json:"accountId"`
			Filter    map[string]any `json:"filter"`
			IDs       []string       `json:"ids"`
		}
		_ = json.Unmarshal(raw, &a)
		var result any
		switch call.Name {
		case "x:Domain/query":
			result = map[string]any{"ids": []string{"dom1"}}
		case "x:Account/query":
			name, _ := a.Filter["name"].(string)
			ids := []string{}
			if _, ok := accounts[name]; ok {
				ids = append(ids, "acct-"+name)
			}
			result = map[string]any{"ids": ids}
		case "Mailbox/get":
			list := []map[string]string{}
			for _, fo := range folders(a.AccountID) {
				list = append(list, map[string]string{"id": fo.id, "name": fo.name, "role": fo.role})
			}
			result = map[string]any{"list": list}
		case "Email/query":
			box, _ := a.Filter["inMailbox"].(string)
			ids := []string{}
			for _, fo := range folders(a.AccountID) {
				if fo.id != box {
					continue
				}
				if fo.fail {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(jmapResponseBody{MethodResponses: []jmapMethodCall{
						{Name: "error", Args: map[string]string{"type": "serverFail", "description": "folder unreadable"}, CallID: call.CallID},
					}})
					return
				}
				for i := 0; i < fo.msgs; i++ {
					ids = append(ids, fo.id+"-m"+string(rune('a'+i)))
				}
			}
			result = map[string]any{"ids": ids}
		case "Email/get":
			list := []map[string]any{}
			for _, id := range a.IDs {
				list = append(list, map[string]any{
					"id": id, "blobId": "blob-" + id, "size": 20,
					"receivedAt": "2026-01-02T03:04:05Z", "keywords": map[string]bool{"$seen": true},
				})
			}
			result = map[string]any{"list": list}
		default:
			http.Error(w, "no route "+call.Name, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jmapResponseBody{MethodResponses: []jmapMethodCall{{Name: call.Name, Args: result, CallID: call.CallID}}})
	}))
	t.Cleanup(srv.Close)
	wireJMAP(t, srv)
}

// stalwartState stubs systemctl is-active for the mail server; every other
// command runs as normal.
func stalwartState(t *testing.T, state string) {
	t.Helper()
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name == "systemctl" {
			return exec.CommandContext(ctx, "sh", "-c", "echo "+state)
		}
		return prev(ctx, name, args...)
	}
	t.Cleanup(func() { execCommandContext = prev })
}

func threeFolders(failMiddle bool) []fakeFolder {
	return []fakeFolder{
		{id: "f1", name: "Inbox", role: "inbox", msgs: 2},
		{id: "f2", name: "Receipts", msgs: 1, fail: failMiddle},
		{id: "f3", name: "Sent", role: "sent", msgs: 1},
	}
}

// localRepo makes an empty restic repository and returns where it is and its
// password file.
func localRepo(t *testing.T) (repo, pwFile string) {
	t.Helper()
	if _, err := exec.LookPath("restic"); err != nil {
		t.Fatalf("restic is required for this test: %v", err)
	}
	dir := t.TempDir()
	repo, pwFile = filepath.Join(dir, "repo"), filepath.Join(dir, "pw")
	if err := os.WriteFile(pwFile, []byte("test-password\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("restic", "-r", repo, "--password-file", pwFile, "init").CombinedOutput(); err != nil {
		t.Fatalf("restic init: %v: %s", err, out)
	}
	return repo, pwFile
}

func mailStageReq(repo, pwFile string, mailboxes ...string) backupCreateParams {
	return backupCreateParams{
		JobID: partialJobID, UserID: partialUserID, Username: "alice",
		Mailboxes: mailboxes, RepoURL: repo, PasswordFile: pwFile,
	}
}

func useTempStaging(t *testing.T) {
	t.Helper()
	prev := backupStagingRoot
	backupStagingRoot = filepath.Join(t.TempDir(), "run", "jabali-backup")
	t.Cleanup(func() { backupStagingRoot = prev })
}

func stubImport(t *testing.T) *[]string {
	t.Helper()
	var imported []string
	prev := importOneMailboxFn
	importOneMailboxFn = func(_ context.Context, email, _ string, _ []string) (int64, int64, []string, error) {
		imported = append(imported, email)
		return 1, 0, nil, nil
	}
	t.Cleanup(func() { importOneMailboxFn = prev })
	return &imported
}

func TestMailStage_StalwartDownWithMailboxesIsFailed(t *testing.T) {
	stalwartState(t, "inactive")
	st := runMailStage(context.Background(), mailStageReq("", "", "a@example.org", "b@example.org"))
	if st.Status != backup.StageStatusFailed {
		t.Fatalf("status = %q, want failed (warnings %v)", st.Status, st.Warnings)
	}
	if !hasWarning(st.Warnings, "mailbox_export_skipped:stalwart_down") {
		t.Errorf("warnings %v should name stalwart_down", st.Warnings)
	}
	if st.SnapshotID != "" {
		t.Errorf("no snapshot was taken, got %q", st.SnapshotID)
	}
}

func TestMailStage_NoMailboxesStaysSkipped(t *testing.T) {
	stalwartState(t, "inactive")
	st := runMailStage(context.Background(), mailStageReq("", ""))
	if st.Status != backup.StageStatusSkipped {
		t.Fatalf("status = %q, want skipped", st.Status)
	}
}

func TestExportMailbox_FolderErrorKeepsTheOtherFolders(t *testing.T) {
	startFakeStalwart(t, map[string][]fakeFolder{"bob": threeFolders(true)})
	dest := t.TempDir()

	msgs, _, err := exportMailboxToMaildir(context.Background(), "bob@example.org", dest)
	if err == nil {
		t.Fatal("want an error naming the failed folder")
	}
	if !strings.Contains(err.Error(), "Receipts") || !strings.Contains(err.Error(), "1 folder(s)") {
		t.Errorf("error %q should list the failed folder and the count", err)
	}
	if strings.Contains(err.Error(), "Sent") || strings.Contains(err.Error(), "Inbox") {
		t.Errorf("error %q lists a folder that exported fine", err)
	}
	if msgs != 3 {
		t.Errorf("msgs = %d, want 3 (Inbox 2 + Sent 1)", msgs)
	}
	root := filepath.Join(dest, "example.org", "bob")
	for _, d := range []string{"cur", ".Sent/cur"} {
		ents, _ := os.ReadDir(filepath.Join(root, d))
		if len(ents) == 0 {
			t.Errorf("%s has no exported messages", d)
		}
	}
}

// fakeRestic replaces the three restic calls of the mail stage with a
// directory copy: "backup" stores the staged tree under a snapshot id,
// "restore" lays it back under Target at the same absolute path, as restic
// does. It returns the snapshot id the next backup will get.
func fakeRestic(t *testing.T) string {
	t.Helper()
	store := t.TempDir()
	const snap = "snap-fake-1"
	prevBin, prevBackup, prevRestore := mailResticBinFn, mailResticBackupFn, mailResticRestoreFn
	mailResticBinFn = func() (string, error) { return "restic", nil }
	mailResticBackupFn = func(_ context.Context, _ *backup.Client, o backup.BackupOpts) (*backup.BackupSummary, error) {
		for _, p := range o.Paths {
			if err := copyTree(p, filepath.Join(store, snap, p)); err != nil {
				return nil, err
			}
		}
		return &backup.BackupSummary{SnapshotID: snap}, nil
	}
	mailResticRestoreFn = func(_ context.Context, _ *backup.Client, o backup.RestoreOpts) error {
		if o.SnapshotID != snap {
			return os.ErrNotExist
		}
		return copyTree(filepath.Join(store, snap), o.Target)
	}
	t.Cleanup(func() { mailResticBinFn, mailResticBackupFn, mailResticRestoreFn = prevBin, prevBackup, prevRestore })
	return snap
}

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		out := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(out, 0o750)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(out, b, 0o640)
	})
}

// One mailbox of three fails to export: the stage stays ok with its snapshot,
// names only that mailbox, and the restore (selective and full) brings back the
// other two. Needs no restic binary.
func TestMailStage_OneOfThreeMailboxesFails(t *testing.T) {
	stalwartState(t, "active")
	useTempStaging(t)
	startFakeStalwart(t, map[string][]fakeFolder{
		"alice": threeFolders(false), "bob": threeFolders(true), "carol": threeFolders(false),
	})
	snap := fakeRestic(t)
	all := []string{"alice@example.org", "bob@example.org", "carol@example.org"}

	st := runMailStage(context.Background(), mailStageReq("repo", "pw", all...))

	if st.Status != backup.StageStatusOK || st.SnapshotID != snap {
		t.Fatalf("stage must stay ok with its snapshot so the exported mailboxes restore: status %q snapshot %q", st.Status, st.SnapshotID)
	}
	if len(st.Warnings) != 1 || !strings.Contains(st.Warnings[0], "bob@example.org") ||
		strings.Contains(st.Warnings[0], "alice") || strings.Contains(st.Warnings[0], "carol") {
		t.Fatalf("warnings %v should name bob only", st.Warnings)
	}
	if len(st.FailedItems) != 1 || st.FailedItems[0] != "bob@example.org" {
		t.Errorf("FailedItems = %v, want [bob@example.org]", st.FailedItems)
	}

	// Selective restore of all three from the snapshot: every mailbox with an
	// exported tree comes back; bob lost only the folder the warning names.
	imported := stubImport(t)
	c := backup.New(backup.ResticConfig{Repo: "repo", PasswordFile: "pw"})
	_, warnings := applySelectiveMail(context.Background(), t.TempDir(), all, &st, c)
	sort.Strings(*imported)
	if got := strings.Join(*imported, ","); got != strings.Join(all, ",") {
		t.Errorf("selective restore imported %v (warnings %v), want %v", *imported, warnings, all)
	}

	// Full restore of the same snapshot.
	root := t.TempDir()
	// restic keeps the backup-time path; the full restore expects the tree at
	// <root>/mail/run/jabali-backup/<job>/mail (backupStagingRoot is a temp dir here).
	raw := t.TempDir()
	if err := mailResticRestoreFn(context.Background(), c, backup.RestoreOpts{SnapshotID: snap, Target: raw}); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(backupStagingRoot, partialJobID, "mail")
	if err := copyTree(filepath.Join(raw, staged), filepath.Join(root, "mail", "run", "jabali-backup", partialJobID, "mail")); err != nil {
		t.Fatal(err)
	}
	*imported = nil
	me := currentUsername(t)
	results := []backupRestoreStage{{Name: backup.StageMail, Status: backup.StageStatusOK}}
	applyAccountRestore(context.Background(), root, me, backup.ManifestUser{Username: me}, []backup.ManifestStage{st}, results, restoreEnforcement{})
	sort.Strings(*imported)
	if got := strings.Join(*imported, ","); got != strings.Join(all, ",") {
		t.Errorf("full restore imported %v, want %v", *imported, all)
	}
}

// backup.status reads the stored manifest back from a real repository, so this
// part needs the restic binary.
func TestMailStage_OneOfThreeMailboxesFails_StatusListsMailAsFailed(t *testing.T) {
	if _, err := exec.LookPath("restic"); err != nil {
		t.Skip("restic not installed")
	}
	stalwartState(t, "active")
	useTempStaging(t)
	startFakeStalwart(t, map[string][]fakeFolder{
		"alice": threeFolders(false), "bob": threeFolders(true), "carol": threeFolders(false),
	})
	repo, pw := localRepo(t)
	st := runMailStage(context.Background(), mailStageReq(repo, pw, "alice@example.org", "bob@example.org", "carol@example.org"))

	cfg, _ := bkResticConfigWithPassword(repo, "", pw, nil)
	c := backup.New(cfg)
	mj, _ := json.Marshal(backup.AccountManifest{
		SchemaVersion: backup.ManifestSchemaVersion, Kind: backup.KindAccountBackup, JobID: partialJobID,
		Stages: []backup.ManifestStage{st},
	})
	if _, err := c.Backup(context.Background(), backup.BackupOpts{
		Tags:  backup.AccountBackupTags(partialJobID, partialUserID, "", backup.StageManifest),
		Stdin: strings.NewReader(string(mj)), StdinName: "manifest.json",
	}); err != nil {
		t.Fatalf("store manifest: %v", err)
	}
	raw, _ := json.Marshal(map[string]string{"job_id": partialJobID, "repo_url": repo, "password_file": pw})
	out, err := backupStatusHandler(context.Background(), raw)
	if err != nil {
		t.Fatalf("backup.status: %v", err)
	}
	res := out.(backupStatusResult)
	if len(res.FailedStages) != 1 || res.FailedStages[0] != backup.StageMail {
		t.Fatalf("FailedStages = %v, want [mail]", res.FailedStages)
	}
	if !hasWarning(res.Warnings, "bob@example.org") {
		t.Errorf("status warnings %v should name bob", res.Warnings)
	}
}

// The full restore reads the mail tree of an "ok" stage: a stage that kept its
// snapshot after a mailbox failed is read like any other and brings back every
// mailbox that was exported.
func TestFullRestore_BringsBackTheExportedMailboxes(t *testing.T) {
	stalwartState(t, "active")
	me := currentUsername(t)
	root := t.TempDir()
	tree := filepath.Join(root, "mail", "run", "jabali-backup", partialJobID, "mail", "example.org")
	for _, local := range []string{"alice", "carol"} { // bob's export failed before its tree was written
		mustWrite(t, filepath.Join(tree, local, "cur", "1"), "x")
	}
	imported := stubImport(t)
	stages := []backup.ManifestStage{{
		Name: backup.StageMail, Status: backup.StageStatusOK, SnapshotID: "snap1",
		Items:       []string{"alice@example.org", "bob@example.org", "carol@example.org"},
		FailedItems: []string{"bob@example.org"},
	}}
	results := []backupRestoreStage{{Name: backup.StageMail, Status: backup.StageStatusOK}}

	applied, warnings := applyAccountRestore(context.Background(), root, me, backup.ManifestUser{Username: me}, stages, results, restoreEnforcement{})

	sort.Strings(*imported)
	if got := strings.Join(*imported, ","); got != "alice@example.org,carol@example.org" {
		t.Errorf("imported %v (applied %v, warnings %v), want alice and carol", *imported, applied, warnings)
	}
}
