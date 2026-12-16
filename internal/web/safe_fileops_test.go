package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mediahub-go/internal/domain/library"
)

func TestSafeLocalFileOpsDefenseInDepth(t *testing.T) {
	tmp := t.TempDir()
	strmPath := filepath.Join(tmp, "movie.strm")
	if err := os.WriteFile(strmPath, []byte("http://192.168.31.213:9527/d/abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	mkvPath := filepath.Join(tmp, "movie.mkv")
	if err := os.WriteFile(mkvPath, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}

	dryOps := NewSafeLocalFileOpsWithRoots(true, tmp)
	if err := dryOps.RemoveFile(context.Background(), mkvPath); err == nil {
		t.Fatalf("expected dry-run RemoveFile to block deletion")
	}

	// Default allowedRoots (/media, /volume1/media) must reject arbitrary temp/system paths.
	defaultLiveOps := NewSafeLocalFileOps(false)
	for _, outside := range []string{mkvPath, "/tmp/victim.mkv", "/etc/passwd", "/media_evil/movie.mkv"} {
		if err := defaultLiveOps.RemoveFile(context.Background(), outside); err == nil {
			t.Fatalf("expected default allowedRoots to reject outside path %q", outside)
		}
	}
	if _, err := os.Stat(mkvPath); err != nil {
		t.Fatalf("file outside allowedRoots must remain untouched: %v", err)
	}

	liveOps := NewSafeLocalFileOpsWithRoots(false, tmp)
	// Never allow deleting .strm directly even when dryRun=false inside allowed root.
	if err := liveOps.RemoveFile(context.Background(), strmPath); !errors.Is(err, library.ErrSTRMDirectDeleteForbidden) {
		t.Fatalf("expected ErrSTRMDirectDeleteForbidden for .strm, got %v", err)
	}
	if _, err := os.Stat(strmPath); err != nil {
		t.Fatalf(".strm file must remain untouched: %v", err)
	}

	// Never allow relative paths, root itself, or traversal segments.
	for _, bad := range []string{"", "relative/movie.mkv", tmp, filepath.Join(tmp, "..", "movie.mkv")} {
		if err := liveOps.RemoveFile(context.Background(), bad); err == nil {
			t.Fatalf("expected error for invalid/traversal path %q", bad)
		}
	}

	// Valid absolute non-.strm local file inside allowed root succeeds when dryRun=false.
	if err := liveOps.RemoveFile(context.Background(), mkvPath); err != nil {
		t.Fatalf("expected live RemoveFile on valid .mkv to succeed, got %v", err)
	}
}
