package commands

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// The list names only real folders called like a job id. A link, a file such
// as a full-server package and any other name are left out.
func TestListMaterialized_OnlyJobFolders(t *testing.T) {
	root := t.TempDir()
	elsewhere := t.TempDir()
	job := "01HZ0000000000000000000ABC"
	other := "01HZ0000000000000000000DEF"
	for _, d := range []string{job, other, "not-a-job-id"} {
		if err := os.Mkdir(filepath.Join(root, d), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	// A link with a job id's name that points at a folder elsewhere.
	if err := os.Symlink(elsewhere, filepath.Join(root, "01HZ0000000000000000000GHJ")); err != nil {
		t.Fatal(err)
	}
	// A file with a job id's name, and a full-server package.
	for _, f := range []string{"01HZ0000000000000000000KMN", "fullpkg-01HZ0000000000000000000ABC.tar"} {
		if err := os.WriteFile(filepath.Join(root, f), []byte("x"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-10 * time.Hour)
	if err := os.Chtimes(filepath.Join(root, other), old, old); err != nil {
		t.Fatal(err)
	}

	got := listMaterialized(root)

	var ids []string
	byID := map[string]int64{}
	for _, tr := range got {
		ids = append(ids, tr.JobID)
		byID[tr.JobID] = tr.Modified
	}
	sort.Strings(ids)
	if len(ids) != 2 || ids[0] != job || ids[1] != other {
		t.Fatalf("listed %v, want only %s and %s", ids, job, other)
	}
	if byID[other] != old.Unix() {
		t.Fatalf("modified for %s = %d, want %d", other, byID[other], old.Unix())
	}
}

// The panel's side of the backup.materialize_list contract: the reply the
// panel's reaper decodes is what this handler returns, every field kept.
func TestMaterializeList_PanelContract(t *testing.T) {
	raw, err := os.ReadFile("../../../panel-api/internal/agent/testdata/backup_materialize_list_response.json")
	if err != nil {
		t.Fatal(err)
	}
	var resp backupMaterializeListResult
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&resp); err != nil {
		t.Fatal(err)
	}
	again, _ := json.Marshal(resp)
	var got, want any
	_ = json.Unmarshal(again, &got)
	_ = json.Unmarshal(raw, &want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the agent drops or renames fields:\nwant %s\ngot  %s", raw, again)
	}
}

func TestListMaterialized_MissingRootIsEmpty(t *testing.T) {
	got := listMaterialized(filepath.Join(t.TempDir(), "nothing"))
	if got == nil || len(got) != 0 {
		t.Fatalf("want an empty (non-nil) list, got %#v", got)
	}
}
