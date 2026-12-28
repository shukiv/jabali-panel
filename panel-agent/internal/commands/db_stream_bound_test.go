package commands

import (
	"bytes"
	"crypto/sha256"
	"hash"
	"io"
	"runtime"
	"strings"
	"testing"
)

// longLineReader serves n bytes of 'x', then tail, hashing what it serves and
// sampling the heap as it goes.
type longLineReader struct {
	left int64
	tail *strings.Reader
	h    hash.Hash
	peak uint64
	next int64
}

func (r *longLineReader) Read(p []byte) (int, error) {
	if r.left > 0 {
		n := int64(len(p))
		if n > r.left {
			n = r.left
		}
		for i := int64(0); i < n; i++ {
			p[i] = 'x'
		}
		r.left -= n
		r.h.Write(p[:n])
		if r.next -= n; r.next <= 0 {
			r.next = 4 << 20
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			if m.HeapAlloc > r.peak {
				r.peak = m.HeapAlloc
			}
		}
		return int(n), nil
	}
	n, err := r.tail.Read(p)
	r.h.Write(p[:n])
	return n, err
}

// A single 64 MiB line, then a short one: the reader passes everything on in
// bounded memory, and the output is the input (the short line rewritten
// where the reader rewrites it).
func checkBoundedStream(t *testing.T, tail, wantTail string, run func(io.Reader, io.Writer) error) {
	t.Helper()
	const size = 64 << 20
	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)

	src := &longLineReader{left: size, tail: strings.NewReader(tail), h: sha256.New()}
	src.next = 4 << 20
	out := sha256.New()
	if err := run(src, out); err != nil {
		t.Fatal(err)
	}

	want := sha256.New()
	xs := bytes.Repeat([]byte{'x'}, 1<<20)
	for i := 0; i < size>>20; i++ {
		want.Write(xs)
	}
	want.Write([]byte(wantTail))
	if !bytes.Equal(out.Sum(nil), want.Sum(nil)) {
		t.Error("output differs from the expected stream")
	}
	var end runtime.MemStats
	runtime.ReadMemStats(&end)
	peak := src.peak
	if end.HeapAlloc > peak {
		peak = end.HeapAlloc
	}
	if grew := int64(peak) - int64(base.HeapAlloc); grew > 8<<20 {
		t.Errorf("heap grew by %d MiB while reading one 64 MiB line, want under 8", grew>>20)
	}
}

func TestSanitizePgPlainDump_LongLineBoundedMemory(t *testing.T) {
	tail := "\nSELECT 1;\n"
	checkBoundedStream(t, tail, tail, sanitizePgPlainDump)
}

func TestDefinerRewritingReader_LongLineBoundedMemory(t *testing.T) {
	shadow := scopedShadowUser("shop_db")
	tail := "\nCREATE DEFINER=`root`@`%` VIEW v AS SELECT 1;\n"
	want := "\nCREATE DEFINER=`" + shadow + "`@`localhost` VIEW v AS SELECT 1;\n"
	checkBoundedStream(t, tail, want, func(r io.Reader, w io.Writer) error {
		_, err := io.Copy(w, newDefinerRewritingReader(r, shadow))
		return err
	})
}

func TestSanitizePgPlainDump_RestrictLinesOnlyAtTopLevel(t *testing.T) {
	in := "COPY public.t (id, body) FROM stdin;\n" +
		"1\t\\restrict x\n" +
		"\\restrict y\tz\n" +
		"\\.\n" +
		"CREATE FUNCTION f() RETURNS int AS $$\n" +
		"\\unrestrict k\n" +
		"SELECT 1 $$ LANGUAGE sql;\n" +
		"\\unrestrict k\n" +
		"SELECT 2;\n"
	want := "COPY public.t (id, body) FROM stdin;\n" +
		"1\t\\restrict x\n" +
		"\\restrict y\tz\n" +
		"\\.\n" +
		"CREATE FUNCTION f() RETURNS int AS $$\n" +
		"\\unrestrict k\n" +
		"SELECT 1 $$ LANGUAGE sql;\n" +
		"SELECT 2;\n"
	if got := sanitize(t, in); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// A COPY row longer than the buffer never ends the block, even when a chunk
// edge leaves `\.` at the start of a continuation chunk; a later row that
// starts with `\restrict` is data, not a key line.
func TestSanitizePgPlainDump_LongCopyRowDoesNotEndTheBlock(t *testing.T) {
	in := "COPY public.t (id, body) FROM stdin;\n" +
		strings.Repeat("x", 1<<20) + "\\.\n" +
		"\\restrict x\ty\n" +
		"\\.\n" +
		"\\unrestrict k\n" +
		"SELECT 1;\n"
	want := strings.Replace(in, "\\unrestrict k\n", "", 1)
	if got := sanitize(t, in); got != want {
		t.Errorf("COPY block mangled: got %d bytes, want %d", len(got), len(want))
	}
}

// A function body over the buffer, with its closing tag split across a chunk
// edge, still closes: the dump's own trailing key line is dropped.
func TestSanitizePgPlainDump_LongDollarBodyClosesAcrossAChunkEdge(t *testing.T) {
	in := "CREATE FUNCTION f() RETURNS text AS $fn$" + strings.Repeat("a", 3<<19) + "\n" +
		strings.Repeat("b", 1<<20-2) + "$fn$ LANGUAGE sql;\n" +
		"\\unrestrict k\n" +
		"SELECT 1;\n"
	want := strings.Replace(in, "\\unrestrict k\n", "", 1)
	if got := sanitize(t, in); got != want {
		t.Errorf("function body mangled: got %d bytes, want %d", len(got), len(want))
	}
}

// A long top-level line whose dollar body closes just before a chunk edge, with
// the line going on past it: the carried close tag must not be read again as an
// open tag, or the dump's own key line after it is no longer dropped.
func TestPgSanitize_CloseTagNearChunkEdgeDoesNotReopen(t *testing.T) {
	const edge = 1 << 20
	head := "CREATE FUNCTION f() RETURNS int AS $fn$"
	closeAt := edge - 10 // the close tag ends here
	line := head + strings.Repeat("a", closeAt-len(head)-len("$fn$")) + "$fn$" +
		" LANGUAGE sql; " + strings.Repeat("-", 1000) + "\n"
	if i := strings.LastIndex(line, "$fn$") + len("$fn$"); i != closeAt {
		t.Fatalf("close tag ends at %d, want %d", i, closeAt)
	}
	in := line + "\\unrestrict k\n" + "SELECT 1;\n"
	want := line + "SELECT 1;\n"
	if got := sanitize(t, in); got != want {
		t.Errorf("got %d bytes, want %d (key line kept?)", len(got), len(want))
	}
}

// From top level, an open tag split by a chunk edge still opens and then
// closes: a key line inside the body is data, the one after the close is dropped.
func TestPgSanitize_OpenTagSplitAtChunkEdgeFromTopLevel(t *testing.T) {
	const edge = 1 << 20
	pre := "SELECT 1 "
	line := pre + strings.Repeat(" ", edge-2-len(pre)) + "$fn$ body " + strings.Repeat("b", 100) + "\n"
	if i := strings.Index(line, "$fn$"); i != edge-2 {
		t.Fatalf("open tag at %d, want %d", i, edge-2)
	}
	in := line + "\\unrestrict inbody\n" + "$fn$ ;\n" + "\\unrestrict k\n" + "SELECT 2;\n"
	want := line + "\\unrestrict inbody\n" + "$fn$ ;\n" + "SELECT 2;\n"
	if got := sanitize(t, in); got != want {
		t.Errorf("got %d bytes, want %d", len(got), len(want))
	}
}
