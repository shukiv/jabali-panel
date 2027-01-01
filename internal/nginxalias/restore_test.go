package nginxalias

import "testing"

func TestFilterRestoredRules_AliasHomeWithoutSlash(t *testing.T) {
	const kept = `{"type":"static_alias","target":"/home/bob/"},{"type":"media_alias","target":"/home/bob/x"}`
	const raw = `[{"type":"media_alias","path":"/media/","target":"/home/bob"},` + kept + `]`
	filtered, removed, err := FilterRestoredRules(raw, "/home/bob")
	if err != nil {
		t.Fatal(err)
	}
	if filtered != "["+kept+"]" || removed != 1 {
		t.Fatalf("filtered = %s, removed = %d", filtered, removed)
	}
}
