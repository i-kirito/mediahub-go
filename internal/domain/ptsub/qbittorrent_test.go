package ptsub

import (
	"context"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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

func TestQBPusher_AddResponseLegacyAndV53JSON(t *testing.T) {
	ctx := context.Background()
	torrentData := sampleBencodeTorrent("qb53-sample")
	magnet := "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"

	cases := []struct {
		name        string
		statusCode  int
		contentType string
		body        string
		wantErr     bool
		errContains string
	}{
		{
			name:       "legacy Ok.",
			statusCode: http.StatusOK,
			body:       "Ok.",
			wantErr:    false,
		},
		{
			name:       "204 empty response",
			statusCode: http.StatusNoContent,
			body:       "",
			wantErr:    false,
		},
		{
			name:       "200 empty response",
			statusCode: http.StatusOK,
			body:       "",
			wantErr:    false,
		},
		{
			name:        "qB v5.3.0 JSON success_count=1",
			statusCode:  http.StatusOK,
			contentType: "application/json",
			body:        `{"added_torrent_ids":["abc"],"failure_count":0,"pending_count":0,"success_count":1}`,
			wantErr:     false,
		},
		{
			name:        "qB v5.3.0 JSON pending_count=1",
			statusCode:  http.StatusOK,
			contentType: "application/json",
			body:        `{"added_torrent_ids":[],"failure_count":0,"pending_count":1,"success_count":0}`,
			wantErr:     false,
		},
		{
			name:        "qB v5.3.0 JSON failure_count=1",
			statusCode:  http.StatusOK,
			contentType: "application/json",
			body:        `{"added_torrent_ids":[],"failure_count":1,"pending_count":0,"success_count":0}`,
			wantErr:     true,
			errContains: "failure=1",
		},
		{
			name:        "qB v5.3.0 JSON partial failure",
			statusCode:  http.StatusOK,
			contentType: "application/json",
			body:        `{"added_torrent_ids":["abc"],"failure_count":1,"pending_count":0,"success_count":1}`,
			wantErr:     true,
			errContains: "failure=1",
		},
		{
			name:        "unknown JSON object rejected",
			statusCode:  http.StatusOK,
			contentType: "application/json",
			body:        `{"ok":true}`,
			wantErr:     true,
			errContains: "异常响应",
		},
		{
			name:        "all-zero JSON rejected",
			statusCode:  http.StatusOK,
			contentType: "application/json",
			body:        `{"added_torrent_ids":[],"failure_count":0,"pending_count":0,"success_count":0}`,
			wantErr:     true,
			errContains: "未添加任何种子",
		},
		{
			name:        "HTML response rejected",
			statusCode:  http.StatusOK,
			contentType: "text/html; charset=utf-8",
			body:        `<!DOCTYPE html><html><body>Login Required</body></html>`,
			wantErr:     true,
			errContains: "HTML",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/auth/login":
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte("Ok."))
				case "/api/v2/torrents/add":
					if tc.contentType != "" {
						w.Header().Set("Content-Type", tc.contentType)
					}
					w.WriteHeader(tc.statusCode)
					if tc.body != "" {
						_, _ = w.Write([]byte(tc.body))
					}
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
				Password:   "pw-530",
				Enabled:    true,
			}

			errMag := pusher.AddMagnet(ctx, client, magnet, "/downloads", "115")
			errFile := pusher.AddTorrentFile(ctx, client, "sample.torrent", torrentData, "/downloads", "115")

			for label, err := range map[string]error{"AddMagnet": errMag, "AddTorrentFile": errFile} {
				if tc.wantErr {
					if err == nil {
						t.Fatalf("%s: expected error, got nil", label)
					}
					if tc.errContains != "" && !strings.Contains(err.Error(), tc.errContains) {
						t.Fatalf("%s: expected error containing %q, got %v", label, tc.errContains, err)
					}
				} else if err != nil {
					t.Fatalf("%s: unexpected error: %v", label, err)
				}
			}
		})
	}
}

func TestQBPusher_LoginRejectsJSONStrictly(t *testing.T) {
	ctx := context.Background()
	secretPass := "super-secret-login-pw-999"

	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/auth/login" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"added_torrent_ids":["abc"],"failure_count":0,"pending_count":0,"success_count":1,"echo":"` + secretPass + `"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer qbServer.Close()

	pusher := NewQBPusher(qbServer.Client())
	client := DownloadClientInfo{
		ID:         1,
		Name:       "StrictLoginQB",
		ClientType: "qbittorrent",
		BaseURL:    qbServer.URL,
		Username:   "admin",
		Password:   secretPass,
		Enabled:    true,
	}

	err := pusher.AddMagnet(ctx, client, "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", "/downloads", "115")
	if err == nil {
		t.Fatalf("expected login JSON response to be strictly rejected, got nil")
	}
	if !strings.Contains(err.Error(), "登录认证") {
		t.Fatalf("expected login error message, got %v", err)
	}
	if strings.Contains(err.Error(), secretPass) {
		t.Fatalf("login error leaked password: %v", err)
	}
}

func TestQBPusher_Conflict409Verification(t *testing.T) {
	ctx := context.Background()
	torrentData := sampleBencodeTorrent("conflict-409-sample")
	torrentHash := ExtractTorrentInfoHash(torrentData)
	if len(torrentHash) != 40 {
		t.Fatalf("unexpected sample torrent hash %q", torrentHash)
	}

	hexHash := "abcdef0123456789abcdef0123456789abcdef01"
	rawBytes, err := hex.DecodeString(hexHash)
	if err != nil {
		t.Fatalf("decode hex: %v", err)
	}
	base32Hash := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(rawBytes)

	t.Run("409 + matching torrents/info returns ErrTorrentAlreadyInClient for torrent file and magnets", func(t *testing.T) {
		var infoCalls atomic.Int32
		var lastHashesQuery atomic.Value
		var lastReferer atomic.Value

		qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v2/auth/login":
				http.SetCookie(w, &http.Cookie{Name: "QBT_SID", Value: "sid-409", Path: "/"})
				w.WriteHeader(http.StatusNoContent)
			case "/api/v2/torrents/add":
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte("Conflict"))
			case "/api/v2/torrents/info":
				infoCalls.Add(1)
				if c, err := r.Cookie("QBT_SID"); err != nil || c.Value != "sid-409" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				lastHashesQuery.Store(r.URL.Query().Get("hashes"))
				lastReferer.Store(r.Header.Get("Referer"))
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode([]map[string]string{{"hash": r.URL.Query().Get("hashes")}})
			default:
				http.NotFound(w, r)
			}
		}))
		defer qbServer.Close()

		pusher := NewQBPusher(qbServer.Client())
		client := DownloadClientInfo{
			ID: 1, Name: "QB530", ClientType: "qbittorrent", BaseURL: qbServer.URL,
			Username: "admin", Password: "pw", Enabled: true,
		}

		// 1) AddTorrentFile
		if err := pusher.AddTorrentFile(ctx, client, "dup.torrent", torrentData, "/downloads", "115"); !errors.Is(err, ErrTorrentAlreadyInClient) {
			t.Fatalf("AddTorrentFile: want ErrTorrentAlreadyInClient, got %v", err)
		}
		if got := lastHashesQuery.Load().(string); got != torrentHash {
			t.Fatalf("torrents/info hashes = %q, want %q", got, torrentHash)
		}
		if got := lastReferer.Load().(string); got != qbServer.URL {
			t.Fatalf("torrents/info Referer = %q, want %q", got, qbServer.URL)
		}

		// 2) AddMagnet with 40-char hex (uppercase normalized to lowercase)
		if err := pusher.AddMagnet(ctx, client, "magnet:?xt=urn:btih:"+strings.ToUpper(hexHash)+"&dn=Test", "/downloads", "115"); !errors.Is(err, ErrTorrentAlreadyInClient) {
			t.Fatalf("AddMagnet(hex): want ErrTorrentAlreadyInClient, got %v", err)
		}
		if got := lastHashesQuery.Load().(string); got != hexHash {
			t.Fatalf("torrents/info hashes(hex) = %q, want %q", got, hexHash)
		}

		// 3) AddMagnet with 32-char base32 decoded to 40-char lowercase hex
		if err := pusher.AddMagnet(ctx, client, "magnet:?xt=urn:btih:"+base32Hash+"&dn=TestBase32", "/downloads", "115"); !errors.Is(err, ErrTorrentAlreadyInClient) {
			t.Fatalf("AddMagnet(base32): want ErrTorrentAlreadyInClient, got %v", err)
		}
		if got := lastHashesQuery.Load().(string); got != hexHash {
			t.Fatalf("torrents/info hashes(base32) = %q, want %q", got, hexHash)
		}

		if infoCalls.Load() != 3 {
			t.Fatalf("expected 3 torrents/info calls, got %d", infoCalls.Load())
		}
	})

	t.Run("409 fail-closed on empty list, mismatched hash, 500, or unparseable hash", func(t *testing.T) {
		failCases := []struct {
			name       string
			infoStatus int
			infoBody   string
		}{
			{name: "empty array", infoStatus: http.StatusOK, infoBody: `[]`},
			{name: "mismatched hash", infoStatus: http.StatusOK, infoBody: `[{"hash":"0000000000000000000000000000000000000000"}]`},
			{name: "http 500", infoStatus: http.StatusInternalServerError, infoBody: `internal error`},
		}

		for _, fc := range failCases {
			t.Run(fc.name, func(t *testing.T) {
				qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/v2/auth/login":
						w.WriteHeader(http.StatusOK)
						_, _ = w.Write([]byte("Ok."))
					case "/api/v2/torrents/add":
						w.WriteHeader(http.StatusConflict)
						_, _ = w.Write([]byte("Conflict"))
					case "/api/v2/torrents/info":
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(fc.infoStatus)
						_, _ = w.Write([]byte(fc.infoBody))
					default:
						http.NotFound(w, r)
					}
				}))
				defer qbServer.Close()

				pusher := NewQBPusher(qbServer.Client())
				client := DownloadClientInfo{
					ID: 1, Name: "QB530", ClientType: "qbittorrent", BaseURL: qbServer.URL,
					Username: "admin", Password: "pw", Enabled: true,
				}

				if err := pusher.AddTorrentFile(ctx, client, "dup.torrent", torrentData, "/downloads", "115"); err == nil || errors.Is(err, ErrTorrentAlreadyInClient) || !strings.Contains(err.Error(), "409") {
					t.Fatalf("AddTorrentFile(%s): expected fail-closed 409 error, got %v", fc.name, err)
				}
				if err := pusher.AddMagnet(ctx, client, "magnet:?xt=urn:btih:"+hexHash, "/downloads", "115"); err == nil || errors.Is(err, ErrTorrentAlreadyInClient) || !strings.Contains(err.Error(), "409") {
					t.Fatalf("AddMagnet(%s): expected fail-closed 409 error, got %v", fc.name, err)
				}
			})
		}

		// Unparseable hash must not call torrents/info and must redact secrets from 409 body.
		var infoHits atomic.Int32
		secretPass := "qb-secret-pass-409"
		secretPasskey := "PASSKEY_SECRET_XYZ_999"
		qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v2/auth/login":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("Ok."))
			case "/api/v2/torrents/add":
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(fmt.Sprintf("Conflict pass=%s passkey=%s", secretPass, secretPasskey)))
			case "/api/v2/torrents/info":
				infoHits.Add(1)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`[{"hash":"` + hexHash + `"}]`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer qbServer.Close()

		pusher := NewQBPusher(qbServer.Client())
		client := DownloadClientInfo{
			ID: 1, Name: "QB530", ClientType: "qbittorrent", BaseURL: qbServer.URL,
			Username: "admin", Password: secretPass, Enabled: true,
		}
		badMagnet := "magnet:?xt=urn:btih:invalidhash&tr=https://tr.example/announce?passkey=" + secretPasskey
		err := pusher.AddMagnet(ctx, client, badMagnet, "/downloads", "115")
		if err == nil || errors.Is(err, ErrTorrentAlreadyInClient) || !strings.Contains(err.Error(), "409") {
			t.Fatalf("expected fail-closed 409 error for invalid magnet hash, got %v", err)
		}
		if strings.Contains(err.Error(), secretPass) || strings.Contains(err.Error(), secretPasskey) {
			t.Fatalf("409 error leaked secrets: %v", err)
		}
		if infoHits.Load() != 0 {
			t.Fatalf("expected 0 torrents/info calls for unparseable hash, got %d", infoHits.Load())
		}
	})

	t.Run("409 pure v2 magnet queries 40-char torrent ID and enforces full infohash_v2 match", func(t *testing.T) {
		v2Hash := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		v2TorrentID := v2Hash[:40]
		v2Magnet := "magnet:?xt=urn:btmh:1220" + strings.ToUpper(v2Hash) + "&dn=PureV2"

		subCases := []struct {
			name        string
			respInfoV2  string
			wantAlready bool
		}{
			{
				name:        "exact infohash_v2 match",
				respInfoV2:  v2Hash,
				wantAlready: true,
			},
			{
				name:        "same 40-char prefix but mismatched infohash_v2 fails closed",
				respInfoV2:  v2TorrentID + "ffffffffffffffffffffffff",
				wantAlready: false,
			},
			{
				name:        "same 40-char prefix but empty infohash_v2 fails closed",
				respInfoV2:  "",
				wantAlready: false,
			},
		}

		for _, sc := range subCases {
			t.Run(sc.name, func(t *testing.T) {
				var gotHashes atomic.Value
				var infoCalls atomic.Int32

				qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/v2/auth/login":
						w.WriteHeader(http.StatusNoContent)
					case "/api/v2/torrents/add":
						w.WriteHeader(http.StatusConflict)
						_, _ = w.Write([]byte("Conflict"))
					case "/api/v2/torrents/info":
						infoCalls.Add(1)
						q := r.URL.Query().Get("hashes")
						gotHashes.Store(q)
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusOK)
						if q == v2TorrentID {
							_ = json.NewEncoder(w).Encode([]map[string]string{{
								"hash":        v2TorrentID,
								"infohash_v1": "",
								"infohash_v2": sc.respInfoV2,
							}})
							return
						}
						_, _ = w.Write([]byte(`[]`))
					default:
						http.NotFound(w, r)
					}
				}))
				defer qbServer.Close()

				pusher := NewQBPusher(qbServer.Client())
				client := DownloadClientInfo{
					ID: 1, Name: "QB530", ClientType: "qbittorrent", BaseURL: qbServer.URL,
					Username: "admin", Password: "pw", Enabled: true,
				}

				err := pusher.AddMagnet(ctx, client, v2Magnet, "/downloads", "115")
				if infoCalls.Load() != 1 {
					t.Fatalf("expected 1 torrents/info call, got %d", infoCalls.Load())
				}
				if got := gotHashes.Load().(string); got != v2TorrentID {
					t.Fatalf("torrents/info hashes = %q (len=%d), want strictly 40-char %q", got, len(got), v2TorrentID)
				}
				if sc.wantAlready {
					if !errors.Is(err, ErrTorrentAlreadyInClient) {
						t.Fatalf("want ErrTorrentAlreadyInClient, got %v", err)
					}
					if !strings.Contains(err.Error(), v2Hash) {
						t.Fatalf("expected matched full v2 hash in error, got %v", err)
					}
				} else {
					if err == nil || errors.Is(err, ErrTorrentAlreadyInClient) || !strings.Contains(err.Error(), "409") {
						t.Fatalf("expected fail-closed 409 error, got %v", err)
					}
				}
			})
		}
	})

	t.Run("409 hybrid magnet includes v2 truncated ID in query and returns ErrTorrentAlreadyInClient", func(t *testing.T) {
		v1Hash := "1111111111222222222233333333334444444444"
		v2Hash := "aaaaaaaabbbbbbbbccccccccddddddddeeeeeeee111111112222222233333333"
		v2TorrentID := v2Hash[:40]
		hybridMagnet := "magnet:?xt=urn:btih:" + v1Hash + "&xt=urn:btmh:1220" + v2Hash + "&dn=Hybrid"

		var gotHashes atomic.Value
		var infoCalls atomic.Int32

		qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v2/auth/login":
				w.WriteHeader(http.StatusNoContent)
			case "/api/v2/torrents/add":
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte("Conflict"))
			case "/api/v2/torrents/info":
				infoCalls.Add(1)
				q := r.URL.Query().Get("hashes")
				gotHashes.Store(q)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				matchedV2ID := false
				for _, part := range strings.Split(q, "|") {
					if part == v2TorrentID {
						matchedV2ID = true
						break
					}
				}
				if matchedV2ID {
					_ = json.NewEncoder(w).Encode([]map[string]string{{
						"hash":        v2TorrentID,
						"infohash_v1": v1Hash,
						"infohash_v2": v2Hash,
					}})
					return
				}
				_, _ = w.Write([]byte(`[]`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer qbServer.Close()

		pusher := NewQBPusher(qbServer.Client())
		client := DownloadClientInfo{
			ID: 1, Name: "QB530", ClientType: "qbittorrent", BaseURL: qbServer.URL,
			Username: "admin", Password: "pw", Enabled: true,
		}

		err := pusher.AddMagnet(ctx, client, hybridMagnet, "/downloads", "115")
		if !errors.Is(err, ErrTorrentAlreadyInClient) {
			t.Fatalf("AddMagnet(hybrid): want ErrTorrentAlreadyInClient, got %v", err)
		}
		if infoCalls.Load() != 1 {
			t.Fatalf("expected 1 torrents/info call, got %d", infoCalls.Load())
		}
		got := gotHashes.Load().(string)
		if !strings.Contains(got, v2TorrentID) || got != v1Hash+"|"+v2TorrentID {
			t.Fatalf("torrents/info hashes = %q, want %q containing v2[:40]", got, v1Hash+"|"+v2TorrentID)
		}
	})

	t.Run("409 invalid 64-char urn:btih magnet skips torrents/info and fails closed", func(t *testing.T) {
		invalidBtih64 := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		badMagnet := "magnet:?xt=urn:btih:" + invalidBtih64 + "&dn=InvalidBtih64"

		var infoHits atomic.Int32
		qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v2/auth/login":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("Ok."))
			case "/api/v2/torrents/add":
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte("Conflict"))
			case "/api/v2/torrents/info":
				infoHits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode([]map[string]string{{
					"hash":        invalidBtih64[:40],
					"infohash_v1": "",
					"infohash_v2": invalidBtih64,
				}})
			default:
				http.NotFound(w, r)
			}
		}))
		defer qbServer.Close()

		pusher := NewQBPusher(qbServer.Client())
		client := DownloadClientInfo{
			ID: 1, Name: "QB530", ClientType: "qbittorrent", BaseURL: qbServer.URL,
			Username: "admin", Password: "pw", Enabled: true,
		}

		err := pusher.AddMagnet(ctx, client, badMagnet, "/downloads", "115")
		if err == nil || errors.Is(err, ErrTorrentAlreadyInClient) || !strings.Contains(err.Error(), "409") {
			t.Fatalf("expected fail-closed 409 error for 64-char urn:btih, got %v", err)
		}
		if infoHits.Load() != 0 {
			t.Fatalf("expected 0 torrents/info calls for invalid 64-char urn:btih, got %d", infoHits.Load())
		}
	})
}

func TestService_PushTorrent_QB409DuplicateAndFailClosed(t *testing.T) {
	ctx := context.Background()
	mgr, subSvc := openTestDB(t)

	torrentBytes := sampleBencodeTorrent("service-409-movie")
	torrentHash := ExtractTorrentInfoHash(torrentBytes)
	hexHash := "1234567890abcdef1234567890abcdef12345678"
	rawHex, _ := hex.DecodeString(hexHash)
	base32Hash := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(rawHex)

	torrentSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(torrentBytes)
	}))
	defer torrentSrv.Close()

	var infoMode atomic.Value
	infoMode.Store("match")

	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			w.WriteHeader(http.StatusNoContent)
		case "/api/v2/torrents/add":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte("Conflict"))
		case "/api/v2/torrents/info":
			mode := infoMode.Load().(string)
			w.Header().Set("Content-Type", "application/json")
			switch mode {
			case "match":
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode([]map[string]string{{"hash": r.URL.Query().Get("hashes")}})
			case "empty":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`[]`))
			case "mismatch":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`[{"hash":"ffffffffffffffffffffffffffffffffffffffff"}]`))
			case "500":
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`boom`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer qbServer.Close()

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-secret-key-32-bytes-long!!!")),
		WithSubscriptionService(subSvc),
		WithDownloadClientProvider(&staticClientsProvider{
			clients: []DownloadClientInfo{{
				ID: 1, Name: "qb115-oracle", ClientType: "qbittorrent", BaseURL: qbServer.URL,
				Username: "admin", Password: "pw", Enabled: true, IsDefault: true,
			}},
		}),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	dryFalse := false
	// 1) Torrent file 409 + match -> StatusSkippedDuplicate with backfilled infoHash
	resFile, err := svc.PushCandidate(ctx, PushRequest{
		Title:       "The.Body.2012.1080p",
		DownloadURL: torrentSrv.URL + "/the-body.torrent",
		GUID:        "guid-file-409-match",
		DryRun:      &dryFalse,
	})
	if err != nil {
		t.Fatalf("PushCandidate(file match): %v", err)
	}
	if resFile.Status != StatusSkippedDuplicate || resFile.InfoHash != torrentHash {
		t.Fatalf("PushCandidate(file match) = %+v, want status=%s infoHash=%s", resFile, StatusSkippedDuplicate, torrentHash)
	}
	if resFile.Message != "qBittorrent 中已存在相同种子，已跳过重复推送" {
		t.Fatalf("unexpected duplicate message: %q", resFile.Message)
	}

	// 2) Magnet (base32) 409 + match -> StatusSkippedDuplicate with backfilled canonical hex infoHash
	resMag, err := svc.PushCandidate(ctx, PushRequest{
		Title:     "Dr.STONE.S04E01.1080p",
		MagnetURL: "magnet:?xt=urn:btih:" + base32Hash + "&dn=DrStone",
		GUID:      "guid-mag-409-match",
		DryRun:    &dryFalse,
	})
	if err != nil {
		t.Fatalf("PushCandidate(magnet match): %v", err)
	}
	if resMag.Status != StatusSkippedDuplicate || resMag.InfoHash != hexHash {
		t.Fatalf("PushCandidate(magnet match) = %+v, want status=%s infoHash=%s", resMag, StatusSkippedDuplicate, hexHash)
	}

	// 3) 409 + empty / mismatch / 500 -> fail-closed StatusFailed
	for _, mode := range []string{"empty", "mismatch", "500"} {
		infoMode.Store(mode)
		resFailFile, err := svc.PushCandidate(ctx, PushRequest{
			Title:       "FailCase-" + mode,
			DownloadURL: torrentSrv.URL + "/fail-" + mode + ".torrent",
			GUID:        "guid-file-fail-" + mode,
			DryRun:      &dryFalse,
		})
		if err != nil {
			t.Fatalf("PushCandidate(file %s) returned unexpected err: %v", mode, err)
		}
		if resFailFile.Status != StatusFailed {
			t.Fatalf("PushCandidate(file %s): want StatusFailed, got %+v", mode, resFailFile)
		}

		resFailMag, err := svc.PushCandidate(ctx, PushRequest{
			Title:     "FailMag-" + mode,
			MagnetURL: "magnet:?xt=urn:btih:" + hexHash,
			GUID:      "guid-mag-fail-" + mode,
			DryRun:    &dryFalse,
		})
		if err != nil {
			t.Fatalf("PushCandidate(magnet %s) returned unexpected err: %v", mode, err)
		}
		if resFailMag.Status != StatusFailed {
			t.Fatalf("PushCandidate(magnet %s): want StatusFailed, got %+v", mode, resFailMag)
		}
	}

	// Verify dispatch history counts: 2 skipped_duplicate and 6 failed
	hist, err := svc.ListHistory(ctx, HistoryFilter{Page: 1, PageSize: 50})
	if err != nil {
		t.Fatalf("ListHistory: %v", err)
	}
	var dupCount, failCount int
	for _, item := range hist.Items {
		switch item.Status {
		case StatusSkippedDuplicate:
			dupCount++
		case StatusFailed:
			failCount++
		}
	}
	if dupCount != 2 || failCount != 6 {
		t.Fatalf("history counts = (dup=%d, failed=%d), want (2, 6)", dupCount, failCount)
	}
}
