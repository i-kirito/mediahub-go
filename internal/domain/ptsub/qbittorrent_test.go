package ptsub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestQBPusher_Login204NoContentSucceeds(t *testing.T) {
	ctx := context.Background()
	var loginCalls, addCalls atomic.Int32

	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			loginCalls.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "QBT_SID_test", Value: "sid-204-ok", Path: "/"})
			w.WriteHeader(http.StatusNoContent)
		case "/api/v2/torrents/add":
			addCalls.Add(1)
			if c, err := r.Cookie("QBT_SID_test"); err != nil || c.Value != "sid-204-ok" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("Ok."))
		default:
			http.NotFound(w, r)
		}
	}))
	defer qbServer.Close()

	pusher := NewQBPusher(qbServer.Client())
	client := DownloadClientInfo{
		ID:         1,
		Name:       "QB530",
		ClientType: "qbittorrent",
		BaseURL:    qbServer.URL,
		Username:   "admin",
		Password:   "synthetic-pass-530",
		Enabled:    true,
	}

	if err := pusher.AddMagnet(ctx, client, "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", "/downloads", "pt"); err != nil {
		t.Fatalf("AddMagnet with 204 login failed: %v", err)
	}
	if err := pusher.AddTorrentFile(ctx, client, "sample.torrent", sampleBencodeTorrent("sample"), "/downloads", "pt"); err != nil {
		t.Fatalf("AddTorrentFile with 204 login failed: %v", err)
	}
	if loginCalls.Load() != 2 || addCalls.Load() != 2 {
		t.Fatalf("expected 2 login and 2 add calls, got login=%d add=%d", loginCalls.Load(), addCalls.Load())
	}
}

func TestQBPusher_LoginRejectsCiphertextBeforeNetworkIO(t *testing.T) {
	ctx := context.Background()
	var hits atomic.Int32

	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("Ok."))
	}))
	defer qbServer.Close()

	pusher := NewQBPusher(qbServer.Client())
	for _, cipherPass := range []string{
		"ENC2:syntheticLegacyCiphertext==",
		"  ENC2:paddedLegacyCiphertext==  ",
		"enc:v1:syntheticNativeCiphertext",
		"  enc:v1:paddedNativeCiphertext  ",
	} {
		client := DownloadClientInfo{
			ID:         1,
			Name:       "CipherQB",
			ClientType: "qbittorrent",
			BaseURL:    qbServer.URL,
			Username:   "admin",
			Password:   cipherPass,
			Enabled:    true,
		}
		if err := pusher.AddMagnet(ctx, client, "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", "", ""); err == nil || !strings.Contains(err.Error(), "拒绝发送密文") {
			t.Fatalf("expected ciphertext rejection for %q in AddMagnet, got %v", cipherPass, err)
		}
		if err := pusher.AddTorrentFile(ctx, client, "sample.torrent", sampleBencodeTorrent("sample"), "", ""); err == nil || !strings.Contains(err.Error(), "拒绝发送密文") {
			t.Fatalf("expected ciphertext rejection for %q in AddTorrentFile, got %v", cipherPass, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 network calls for ciphertext passwords, got %d", hits.Load())
	}
}
