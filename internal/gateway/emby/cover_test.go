package emby

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestUploadLibraryCoverFBZAndEmbyFallback(t *testing.T) {
	pngSample := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x01, 0x02}
	gifSample := []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;")

	// 1. FBZ server accepts POST /api/admin/libraries/{id}/cover with imageDataUrl.
	var fbzGotPath, fbzGotDataURL, fbzGotToken string
	fbzSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fbzGotPath = r.URL.Path
		fbzGotToken = r.Header.Get("X-Emby-Token")
		var body struct {
			ImageDataURL string `json:"imageDataUrl"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		fbzGotDataURL = body.ImageDataURL
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer fbzSrv.Close()

	fbzClient := NewClient(fbzSrv.URL+"/emby", "synthetic-api-key", 5*time.Second)
	target, err := fbzClient.UploadLibraryCover(context.Background(), "lib-01", gifSample, "image/gif", true)
	if err != nil {
		t.Fatalf("UploadLibraryCover(fbz): %v", err)
	}
	if target != "fbz" {
		t.Fatalf("target=%q, want fbz", target)
	}
	if fbzGotPath != "/api/admin/libraries/lib-01/cover" {
		t.Fatalf("fbz path=%q", fbzGotPath)
	}
	if fbzGotToken != "synthetic-api-key" {
		t.Fatalf("missing X-Emby-Token header")
	}
	wantPrefix := "data:image/gif;base64," + base64.StdEncoding.EncodeToString(gifSample)
	if fbzGotDataURL != wantPrefix {
		t.Fatalf("imageDataUrl=%q, want %q", fbzGotDataURL, wantPrefix)
	}

	// 1b. 32-char undashed hex library ID is normalized to dashed UUID for FBZ admin route.
	target, err = fbzClient.UploadLibraryCover(context.Background(), "0123456789abcdef0123456789abcdef", pngSample, "image/png", true)
	if err != nil {
		t.Fatalf("UploadLibraryCover(fbz hex uuid): %v", err)
	}
	if target != "fbz" || fbzGotPath != "/api/admin/libraries/01234567-89ab-cdef-0123-456789abcdef/cover" {
		t.Fatalf("expected normalized dashed UUID path, got target=%q path=%q", target, fbzGotPath)
	}

	// 2. Standard Emby server (FBZ admin route returns 404) falls back to POST /Items/{id}/Images/Primary.
	var embyGotPath, embyGotCT, embyGotBody string
	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/admin/libraries/") {
			http.NotFound(w, r)
			return
		}
		embyGotPath = r.URL.Path
		embyGotCT = r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		embyGotBody = string(b)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer embySrv.Close()

	embyClient := NewClient(embySrv.URL, "synthetic-emby-key", 5*time.Second)
	target, err = embyClient.UploadLibraryCover(context.Background(), "lib-02", pngSample, "image/png", true)
	if err != nil {
		t.Fatalf("UploadLibraryCover(emby fallback): %v", err)
	}
	if target != "emby" {
		t.Fatalf("target=%q, want emby", target)
	}
	if embyGotPath != "/Items/lib-02/Images/Primary" || embyGotCT != "image/png" {
		t.Fatalf("unexpected emby request: path=%q ct=%q", embyGotPath, embyGotCT)
	}
	if embyGotBody != base64.StdEncoding.EncodeToString(pngSample) {
		t.Fatalf("unexpected emby base64 body: %q", embyGotBody)
	}

	// 3. Oversized (> 8 MiB) or unsupported MIME rejected before hitting network.
	oversized := make([]byte, MaxLibraryCoverBytes+1)
	if _, err := embyClient.UploadLibraryCover(context.Background(), "lib-02", oversized, "image/png", true); !errors.Is(err, ErrCoverTooLarge) {
		t.Fatalf("expected ErrCoverTooLarge, got %v", err)
	}
	if _, err := embyClient.UploadLibraryCover(context.Background(), "lib-02", pngSample, "image/svg+xml", true); !errors.Is(err, ErrUnsupportedCoverMIME) {
		t.Fatalf("expected ErrUnsupportedCoverMIME, got %v", err)
	}
}

func TestFetchLibraryCoverAndVirtualFoldersCompat(t *testing.T) {
	pngBytes := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x11, 0x22}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Library/VirtualFolders":
			http.NotFound(w, r)
		case "/Library/VirtualFolders/Query":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Items":[{"Name":"合成电影库","ItemId":"lib-movies","CollectionType":"movies"}]}`))
		case "/Items/lib-movies/Images/Primary":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case "/Items/lib-empty/Images/Primary":
			http.NotFound(w, r)
		case "/Users":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "synthetic-key", 5*time.Second)
	folders, err := c.QueryVirtualFoldersCompat(context.Background())
	if err != nil {
		t.Fatalf("QueryVirtualFoldersCompat: %v", err)
	}
	if len(folders) != 1 || folders[0].ItemID != "lib-movies" {
		t.Fatalf("unexpected folders: %+v", folders)
	}

	got, mime, err := c.FetchLibraryCover(context.Background(), "lib-movies")
	if err != nil || mime != "image/png" || len(got) != len(pngBytes) {
		t.Fatalf("FetchLibraryCover(lib-movies): mime=%q len=%d err=%v", mime, len(got), err)
	}
	gotEmpty, mimeEmpty, err := c.FetchLibraryCover(context.Background(), "lib-empty")
	if err != nil || gotEmpty != nil || mimeEmpty != "" {
		t.Fatalf("FetchLibraryCover(lib-empty) expected (nil,'',nil), got (%d,%q,%v)", len(gotEmpty), mimeEmpty, err)
	}
}
