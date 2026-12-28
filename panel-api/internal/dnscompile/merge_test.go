package dnscompile

import (
	"reflect"
	"testing"
)

func TestMergeChild_DropsSOAAndApexNS(t *testing.T) {
	parent := []Record{
		{Name: "example.com", Type: "SOA", Content: "ns1 h 1 2 3 4 5"},
		{Name: "example.com", Type: "NS", Content: "ns1.example.net"},
		{Name: "www.example.com", Type: "A", Content: "192.0.2.1"},
	}
	child := []Record{
		{Name: "blog.example.com", Type: "SOA", Content: "ns1 h 9 2 3 4 5"},
		{Name: "blog.example.com", Type: "NS", Content: "ns1.example.net"},
		{Name: "blog.example.com", Type: "A", Content: "192.0.2.9"},
		{Name: "blog.example.com", Type: "MX", Content: "mail.blog.example.com", Priority: 10},
		{Name: "www.blog.example.com", Type: "CNAME", Content: "blog.example.com"},
		{Name: "sub.blog.example.com", Type: "NS", Content: "ns.other.example"}, // delegation below the apex stays
	}
	got, conflict := MergeChild(parent, "blog.example.com", child)
	if conflict != "" {
		t.Fatalf("conflict = %q", conflict)
	}
	want := append(append([]Record{}, parent...), child[2:]...)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("merged = %+v\nwant %+v", got, want)
	}
	if len(parent) != 3 {
		t.Fatalf("parent slice was modified: %d", len(parent))
	}
}

func TestMergeChild_ConflictWithParentRecords(t *testing.T) {
	child := []Record{{Name: "blog.example.com", Type: "A", Content: "192.0.2.9"}}
	for _, name := range []string{"blog.example.com", "x.blog.example.com", "BLOG.Example.com"} {
		parent := []Record{{Name: "example.com", Type: "SOA"}, {Name: name, Type: "A", Content: "192.0.2.1"}}
		got, conflict := MergeChild(parent, "blog.example.com", child)
		if conflict != name || got != nil {
			t.Errorf("parent record %q: got (%v, %q), want conflict", name, got, conflict)
		}
	}
	// A look-alike name is not a conflict.
	parent := []Record{{Name: "myblog.example.com", Type: "A", Content: "192.0.2.1"}}
	if _, conflict := MergeChild(parent, "blog.example.com", child); conflict != "" {
		t.Errorf("myblog.example.com must not conflict, got %q", conflict)
	}
}

func TestMergeChild_EarlierMergedChildConflicts(t *testing.T) {
	parent := []Record{{Name: "example.com", Type: "SOA"}}
	first, c := MergeChild(parent, "b.a.example.com", []Record{{Name: "b.a.example.com", Type: "A", Content: "192.0.2.2"}})
	if c != "" {
		t.Fatal(c)
	}
	// "a.example.com" covers the name an earlier merged child already holds.
	if _, c := MergeChild(first, "a.example.com", []Record{{Name: "a.example.com", Type: "A", Content: "192.0.2.1"}}); c != "b.a.example.com" {
		t.Fatalf("conflict = %q, want b.a.example.com", c)
	}
}

func TestMergeChild_StableOrderForSortedChildren(t *testing.T) {
	parent := []Record{{Name: "example.com", Type: "SOA"}}
	a := []Record{{Name: "a.example.com", Type: "A", Content: "192.0.2.1"}}
	b := []Record{{Name: "b.example.com", Type: "A", Content: "192.0.2.2"}}
	run := func() []Record {
		out, _ := MergeChild(parent, "a.example.com", a)
		out, _ = MergeChild(out, "b.example.com", b)
		return out
	}
	if !reflect.DeepEqual(run(), run()) {
		t.Fatal("merge output not stable")
	}
}

// A child record named outside the child's apex and its subtree never reaches
// the parent's zone, whatever its owner typed as the name.
func TestMergeChild_DropsRecordsOutsideTheChildName(t *testing.T) {
	parent := []Record{{Name: "example.com", Type: "SOA"}}
	child := []Record{
		{Name: "blog.example.com", Type: "A", Content: "192.0.2.9"},
		{Name: "www.example.com", Type: "A", Content: "192.0.2.66"},
		{Name: "example.com", Type: "TXT", Content: "x"},
		{Name: "evilblog.example.com", Type: "A", Content: "192.0.2.67"},
		{Name: "_acme-challenge.blog.example.com", Type: "TXT", Content: "tok"},
	}
	got, conflict := MergeChild(parent, "blog.example.com", child)
	if conflict != "" {
		t.Fatal(conflict)
	}
	want := []Record{parent[0], child[0], child[4]}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("merged = %+v\nwant %+v", got, want)
	}
}
