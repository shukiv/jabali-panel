package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/filesafe"
)

// files.ingest — take a file in the upload staging dir (written by panel-api
// from an incoming chunked or streaming upload) and move it into the user's
// scope at the requested destination path.
//
// The `tmp_path` must start with "/var/lib/jabali-uploads/jabali-upload-".
// panel-api writes uploads into that prefix, so this check keeps the source in
// the expected staging location.
// The staging directory belongs to the panel's service user. The agent opens each
// upload once without following a link, requires a regular file with one link
// owned by that user, and works from that descriptor.
//
// Why /var/lib/jabali-uploads and not /tmp: panel-api has its own /tmp, which
// is invisible to the agent.

type filesIngestParams struct {
	UserID    string `json:"user_id"`
	Username  string `json:"username"`
	AdminRoot bool   `json:"admin_root"` // GH #1184 admin FM
	TmpPath   string `json:"tmp_path"`
	DestPath  string `json:"dest_path"`
	Overwrite bool   `json:"overwrite,omitempty"`
}

type filesIngestResponse struct {
	DestPath string `json:"dest_path"`
	Bytes    int64  `json:"bytes"`
}

// tmpUploadPrefix is mutable for tests that use a temporary staging directory.
var tmpUploadPrefix = "/var/lib/jabali-uploads/jabali-upload-"

var renameIngestIntoScope = func(scope *filesafe.Scope, src, dst string) error {
	return scope.RenameIntoInScope(src, dst)
}

var ingestFileScopeFor = fileScopeFor
var ingestOwnerIDs = fileOwnerIDs

func filesIngestHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p filesIngestParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("failed to parse params: %v", err),
		}
	}
	if p.Username == "" {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "username required"}
	}
	if p.TmpPath == "" || p.DestPath == "" {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "tmp_path and dest_path required"}
	}
	if !strings.HasPrefix(p.TmpPath, tmpUploadPrefix) || strings.Contains(p.TmpPath[len(tmpUploadPrefix):], "/") {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "tmp_path must be a jabali-upload scratch file",
		}
	}
	peer, havePeer := peerUID(ctx)
	in, err := os.OpenFile(p.TmpPath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		_ = os.Remove(p.TmpPath)
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "tmp_path is not an upload file"}
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		_ = os.Remove(p.TmpPath)
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "tmp_path is not an upload file"}
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !havePeer || !ok || !fi.Mode().IsRegular() || st.Nlink != 1 || st.Uid != peer {
		_ = os.Remove(p.TmpPath)
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "tmp_path is not an upload file"}
	}
	dev, ino := uint64(st.Dev), st.Ino

	scope, err := ingestFileScopeFor(ctx, p.UserID, p.Username, p.AdminRoot)
	if err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("scope: %v", err),
		}
	}
	// JAB-358: confine the ingest destination to the admin write allow-list.
	scope = scope.WriteScope()
	dst, err := scope.Clean(p.DestPath)
	if err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("dest_path validation failed: %v", err),
		}
	}

	// Existence/collision check through the escape-proof parent fd.
	existing, serr := scope.ExistsInScope(dst)
	if serr != nil {
		_ = os.Remove(p.TmpPath)
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("stat dest: %v", serr)}
	}
	if existing != nil {
		// Never replace a directory with an uploaded file.
		if existing.IsDir {
			_ = os.Remove(p.TmpPath)
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeFailedPrecondition,
				Message: "target is a directory",
			}
		}
		if !p.Overwrite {
			_ = os.Remove(p.TmpPath)
			// "already_exists" token lets panel-api map this to HTTP 409 so the
			// upload UI can offer overwrite / keep-both / cancel (GH #188).
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeAlreadyExists,
				Message: "already_exists: target path already exists",
			}
		}
		// Overwrite: unlink the existing leaf (file or symlink) escape-proof so
		// the rename/create below lands a fresh file, never writes THROUGH a
		// planted symlink.
		if rerr := scope.RemoveInScope(dst, false); rerr != nil && !os.IsNotExist(rerr) {
			_ = os.Remove(p.TmpPath)
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("prepare overwrite: %v", rerr)}
		}
	}

	uid, gid := ingestOwnerIDs(ctx, p.Username, p.AdminRoot)

	// Try rename first — same filesystem, atomic. The destination parent is an
	// openat2 fd. The source was opened and checked by descriptor above, and
	// finalizeIngest confirms the renamed file is that same inode.
	if err := renameIngestIntoScope(scope, p.TmpPath, dst); err == nil {
		size, cerr := finalizeIngest(scope, dst, uid, gid, dev, ino)
		if cerr != nil {
			return nil, cerr
		}
		return &filesIngestResponse{DestPath: dst, Bytes: size}, nil
	}

	// Cross-filesystem fallback: copy the bytes into a fresh escape-proof file,
	// then unlink the source.
	out, err := scope.CreateExclInScope(dst, 0o644)
	if err != nil {
		return nil, classifyFSWriteErr("open_dst", err)
	}
	size, err := io.Copy(out, in)
	outInfo, statErr := out.Stat()
	var outDev, outIno uint64
	if statErr == nil {
		if outSt, ok := outInfo.Sys().(*syscall.Stat_t); ok {
			outDev, outIno = uint64(outSt.Dev), outSt.Ino
		} else {
			statErr = fmt.Errorf("destination stat unavailable")
		}
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = statErr
	}
	if err != nil {
		_ = scope.RemoveInScope(dst, false)
		return nil, classifyFSWriteErr("copy_dst", err)
	}
	_ = os.Remove(p.TmpPath)
	if _, cerr := finalizeIngest(scope, dst, uid, gid, outDev, outIno); cerr != nil {
		return nil, cerr
	}
	return &filesIngestResponse{DestPath: dst, Bytes: size}, nil
}

// finalizeIngest reopens the ingested file escape-proof and sets its
// owner/group to <user>:www-data and mode 0644 via the fd (no path
// re-resolution). chown is where an over-quota target surfaces EDQUOT — it is
// classified so panel-api returns a clear 'quota exceeded' instead of 500.
func finalizeIngest(scope *filesafe.Scope, dst string, uid, gid int, expectedDev, expectedIno uint64) (int64, *agentwire.AgentError) {
	f, err := openRegularInScope(scope, dst, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		_ = scope.RemoveInScope(dst, false)
		if aerr := notRegularAgentErr(err); aerr != nil {
			return 0, aerr
		}
		return 0, classifyFSWriteErr("reopen_ingest", err)
	}
	defer f.Close()
	var size int64
	fi, serr := f.Stat()
	if serr != nil {
		_ = scope.RemoveInScope(dst, false)
		return 0, classifyFSWriteErr("stat_ingest", serr)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || uint64(st.Dev) != expectedDev || st.Ino != expectedIno {
		_ = scope.RemoveInScope(dst, false)
		return 0, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "tmp_path is not an upload file"}
	}
	size = fi.Size()
	if err := f.Chown(uid, gid); err != nil {
		_ = scope.RemoveInScope(dst, false)
		return 0, classifyFSWriteErr("chown_ingest", err)
	}
	_ = f.Chmod(sensitiveFileMode(dst, 0o644))
	return size, nil
}

func init() {
	Default.Register("files.ingest", filesIngestHandler)
}
