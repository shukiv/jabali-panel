package api

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/hostreserve"
)

// restoreReserveCheck is the host disk reserve check for staged restore
// archives. A var so a test can stand in for the free space of the machine it
// runs on.
var restoreReserveCheck = hostreserve.CheckReserve

// appendRestoreChunk writes one chunk of a staged restore archive. offset must
// be where the staged file ends now (0 starts a new upload), so chunks land in
// order: no chunk can leave a hole, and no restarted upload can keep a stale
// tail from an earlier one. The file stays at or under limit bytes. A chunk
// that would take the disk under the host reserve is refused with 507; size is
// the chunk's declared length (-1 when unknown). It is the rule
// uploadintake.Write and the database chunk upload already follow.
//
// On success it returns the bytes written and status 0. Otherwise it returns
// the status and body the handler should answer with.
func appendRestoreChunk(path string, offset, limit, size int64, body io.Reader) (int64, int, map[string]any) {
	flags := os.O_WRONLY
	if offset == 0 {
		flags |= os.O_CREATE
	}
	f, err := os.OpenFile(path, flags, 0o640)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, http.StatusConflict, map[string]any{"error": "upload_not_found"}
		}
		return 0, http.StatusInternalServerError, map[string]any{"error": "open_staging_failed"}
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0, http.StatusInternalServerError, map[string]any{"error": "open_staging_failed"}
	}
	if fi.Size() != offset {
		return 0, http.StatusConflict, map[string]any{"error": "bad_offset", "expected": fi.Size()}
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return 0, http.StatusInternalServerError, map[string]any{"error": "seek_failed"}
	}
	dir := filepath.Dir(path)
	if err := restoreReserveCheck(dir, size); err != nil {
		return reserveRefused(f, path, offset)
	}
	// LimitReader bounds the write so a chunk can't push the file past the cap;
	// the extractor enforces the real decompression-bomb budget later.
	remaining := limit - offset
	written, werr := io.Copy(hostreserve.GuardedWriter(f, dir), io.LimitReader(body, remaining))
	if werr != nil {
		// Back to the last whole chunk, so the next try at this offset fits.
		_ = f.Truncate(offset)
		if restoreReserveCheck(dir, 0) != nil {
			return reserveRefused(f, path, offset)
		}
		return 0, http.StatusBadRequest, map[string]any{"error": "write_failed", "detail": werr.Error()}
	}
	// If we wrote exactly up to the cap AND the body still has bytes, the chunk
	// would have been silently truncated — reject instead so no partial archive
	// is ever restored.
	if written == remaining {
		var probe [1]byte
		if n, _ := body.Read(probe[:]); n > 0 {
			_ = os.Remove(path)
			return 0, http.StatusRequestEntityTooLarge, map[string]any{"error": "archive_too_large"}
		}
	}
	return written, 0, nil
}

// reserveRefused leaves the staged file at the last whole chunk (no file at all
// for a first chunk) and returns the answer for a write the host reserve
// refused.
func reserveRefused(f *os.File, path string, offset int64) (int64, int, map[string]any) {
	_ = f.Truncate(offset)
	if offset == 0 {
		_ = os.Remove(path)
	}
	return 0, http.StatusInsufficientStorage, map[string]any{
		"error":  "insufficient_storage",
		"detail": "the server is low on disk space; try again later",
	}
}
