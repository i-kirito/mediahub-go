package cloud115

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"mediahub-go/internal/platform/throttle"
)

func TestGetVideoPlayInfoMultiShapeAndOriginalGuard(t *testing.T) {
	const cookie = "UID=synthetic_uid_001; CID=synthetic_cid_001; SEID=synthetic_seid_001"

	cases := []struct {
		name       string
		payload    map[string]any
		wantWidth  int
		wantHeight int
		wantVDI    int
		wantCodec  string
	}{
		{
			name: "video_url_single_object_map",
			payload: map[string]any{
				"state":     true,
				"file_name": "Sample.Movie.2024.mkv",
				"file_size": 8500000000,
				"play_long": 7200,
				"video_url": map[string]any{
					"url":        "https://cdn.example.invalid/stream/sample.m3u8",
					"width":      3840,
					"height":     2160,
					"definition": 5,
				},
			},
			wantWidth:  3840,
			wantHeight: 2160,
			wantVDI:    5,
		},
		{
			name: "video_url_keyed_dictionary_of_objects_and_strings",
			payload: map[string]any{
				"state":     true,
				"file_name": "Episode.S01E01.HEVC.mkv",
				"file_size": 1500000000,
				"play_long": 1440,
				"video_url": map[string]any{
					"2":   "https://cdn.example.invalid/720p.m3u8",
					"4":   map[string]any{"title": "1080P", "url": "https://cdn.example.invalid/1080p.m3u8"},
					"100": map[string]any{"title": "原画", "url": "https://cdn.example.invalid/raw.mkv", "width": 0, "height": 0},
				},
			},
			wantWidth:  1920,
			wantHeight: 1080,
			wantVDI:    4,
			wantCodec:  "hevc",
		},
		{
			name: "definition_list_and_definition_list_new_explicit_labels",
			payload: map[string]any{
				"state":               true,
				"file_name":           "Untranscoded.Name.mp4",
				"file_size":           4200000000,
				"play_long":           5400,
				"width":               0,
				"height":              0,
				"definition_list":     map[string]any{"2": "HD", "100": "原画"},
				"definition_list_new": map[string]any{"uhd": "2160P", "orig": "original"},
			},
			wantWidth:  3840,
			wantHeight: 2160,
			wantVDI:    5,
		},
		{
			name: "pure_original_only_never_fakes_1080p_or_4k",
			payload: map[string]any{
				"state":               true,
				"file_name":           "RawUpload.S01E03.mkv",
				"file_size":           2100000000,
				"play_long":           1500,
				"width":               0,
				"height":              0,
				"definition":          100,
				"vdi":                 100,
				"definition_list":     map[string]any{"100": "原画", "4": "原画"},
				"definition_list_new": []any{"original", map[string]any{"definition": 100, "title": "原画", "width": 0, "height": 0}},
				"video_url": map[string]any{
					"100": map[string]any{"title": "原画", "url": "https://cdn.example.invalid/orig.mkv", "width": 0, "height": 0, "definition": 100},
				},
			},
			wantWidth:  0,
			wantHeight: 0,
			wantVDI:    0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/files/video" {
					http.NotFound(w, r)
					return
				}
				_ = json.NewEncoder(w).Encode(tc.payload)
			}))
			defer srv.Close()

			client, err := NewClientWithOptions(Options{
				Cookie:     cookie,
				BaseURL:    srv.URL,
				HTTPClient: srv.Client(),
			})
			if err != nil {
				t.Fatalf("NewClientWithOptions: %v", err)
			}
			got, err := client.GetVideoPlayInfo(context.Background(), "synthetic_pick_code_001")
			if err != nil {
				t.Fatalf("GetVideoPlayInfo: %v", err)
			}
			if got.Width != tc.wantWidth || got.Height != tc.wantHeight || got.VideoDefinition != tc.wantVDI {
				t.Fatalf("got width=%d height=%d vdi=%d, want width=%d height=%d vdi=%d",
					got.Width, got.Height, got.VideoDefinition, tc.wantWidth, tc.wantHeight, tc.wantVDI)
			}
			if tc.wantCodec != "" && got.VideoCodec != tc.wantCodec {
				t.Fatalf("got codec=%q, want %q", got.VideoCodec, tc.wantCodec)
			}
		})
	}
}

func TestM115RoundTripAndCorruptInputSafety(t *testing.T) {
	// Corrupt / truncated inputs must return clean errors without panicking.
	var zeroKey m115Key
	for _, bad := range []string{"", "not-base64!!!", base64.StdEncoding.EncodeToString([]byte("short")), base64.StdEncoding.EncodeToString(make([]byte, 128))} {
		_, err := m115Decode(bad, zeroKey)
		if err == nil {
			// 128 zero bytes decrypts to 0, which has no 0x00 separator after index 0 -> empty plain < 16 bytes -> error!
			t.Fatalf("expected error on corrupt m115 input %q", bad)
		}
	}

	// Verify full client <-> server m115 RSA+XOR round-trip using a synthetic 1024-bit RSA keypair.
	priv, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	pubParams := m115RSAParams{
		n:      priv.N,
		e:      big.NewInt(int64(priv.E)),
		keyLen: (priv.N.BitLen() + 7) / 8,
	}
	privParams := m115RSAParams{
		n:      priv.N,
		e:      priv.D, // Server uses private exponent D for decrypting request and signing response
		keyLen: pubParams.keyLen,
	}

	clientKey, err := generateM115Key()
	if err != nil {
		t.Fatalf("generateM115Key: %v", err)
	}
	reqPlain := []byte(`{"pickcode":"synthetic_pick_code_001"}`)
	cipherReq := m115EncodeWithRSA(reqPlain, clientKey, pubParams)

	// Server-side decode of client request:
	rawReqBytes, err := base64.StdEncoding.DecodeString(cipherReq)
	if err != nil {
		t.Fatalf("base64 decode req: %v", err)
	}
	decReqBuf := m115RSADecrypt(rawReqBytes, privParams)
	if len(decReqBuf) < m115KeySize {
		t.Fatalf("server decrypted buffer too short: %d", len(decReqBuf))
	}
	recoveredKey := decReqBuf[:m115KeySize]
	recoveredBody := append([]byte(nil), decReqBuf[m115KeySize:]...)
	m115XORTransform(recoveredBody, m115XORClientKey)
	m115ReverseBytes(recoveredBody)
	m115XORTransform(recoveredBody, m115XORDeriveKey(recoveredKey, 4))
	if string(recoveredBody) != string(reqPlain) {
		t.Fatalf("server recovered %q, want %q", string(recoveredBody), string(reqPlain))
	}

	// Server-side encode of response payload:
	serverSeed, _ := generateM115Key()
	respPlain := []byte(`{"fid_synthetic_001":{"file_name":"Synthetic.mkv","file_size":"1048576","pick_code":"synthetic_pick_code_001","url":{"url":"https://cdn.example.invalid/Synthetic.mkv"}}}`)
	respWork := append([]byte(nil), respPlain...)
	m115XORTransform(respWork, m115XORDeriveKey(recoveredKey, 4))
	m115ReverseBytes(respWork)
	m115XORTransform(respWork, m115XORDeriveKey(serverSeed[:], 12))
	serverBlock := make([]byte, m115KeySize+len(respWork))
	copy(serverBlock[:m115KeySize], serverSeed[:])
	copy(serverBlock[m115KeySize:], respWork)
	cipherResp := base64.StdEncoding.EncodeToString(m115RSAEncrypt(serverBlock, privParams))

	// Client-side decode:
	gotResp, err := m115DecodeWithRSA(cipherResp, clientKey, pubParams)
	if err != nil {
		t.Fatalf("m115DecodeWithRSA: %v", err)
	}
	if string(gotResp) != string(respPlain) {
		t.Fatalf("client decoded %q, want %q", string(gotResp), string(respPlain))
	}
}

func TestOpenRangeSessionRedirectHeadersLimitReaderAndRedaction(t *testing.T) {
	const (
		cookie   = "UID=synthetic_uid_777; CID=synthetic_cid_secret_777; SEID=synthetic_seid_secret_777"
		customUA = "MediaHub-Synthetic-TestUA/1.0"
	)

	payloadData := make([]byte, 512*1024)
	for i := range payloadData {
		payloadData[i] = byte(i % 251)
	}

	var edgeRangeGot, edgeUAGot, edgeCookieGot atomic.Value
	var ignoreRangeMode atomic.Bool

	// Edge CDN server (target of 302 redirect from primary CDN gate).
	edgeCDN := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		edgeRangeGot.Store(r.Header.Get("Range"))
		edgeUAGot.Store(r.Header.Get("User-Agent"))
		edgeCookieGot.Store(r.Header.Get("Cookie"))

		if ignoreRangeMode.Load() {
			// Intentionally ignore Range and return 200 OK with full 512 KiB body.
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payloadData)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payloadData)
			return
		}

		rng := r.Header.Get("Range")
		var start, end int
		if _, err := fmt.Sscanf(rng, "bytes=%d-%d", &start, &end); err != nil || start < 0 || end < start {
			http.Error(w, "missing valid Range", http.StatusBadRequest)
			return
		}
		if start >= len(payloadData) {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if end >= len(payloadData) {
			end = len(payloadData) - 1
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payloadData)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payloadData[start : end+1])
	}))
	defer edgeCDN.Close()

	// Primary CDN gate that issues a 302 redirect to edgeCDN.
	gateCDN := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, edgeCDN.URL+"/edge/synthetic.mkv?sig=SYNTHETIC_EDGE_SIG_999", http.StatusFound)
	}))
	defer gateCDN.Close()

	// 115 API mock serving /files/get_info and /app/chrome/downurl.
	var downurlUAGot string
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files/get_info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": []map[string]any{
					{
						"fid":       "fid_synthetic_001",
						"pid":       "cid_synthetic_parent",
						"n":         "Synthetic.Video.mkv",
						"pc":        "synthetic_pick_code_001",
						"s":         len(payloadData),
						"play_long": 1200,
					},
				},
			})
		case "/app/chrome/downurl":
			downurlUAGot = r.Header.Get("User-Agent")
			http.SetCookie(w, &http.Cookie{Name: "cdn_auth", Value: "synthetic_cdn_cookie_111", Path: "/"})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"fid_synthetic_001": map[string]any{
						"file_name": "Synthetic.Video.mkv",
						"file_size": fmt.Sprintf("%d", len(payloadData)),
						"pick_code": "synthetic_pick_code_001",
						"url": map[string]any{
							"url": gateCDN.URL + "/gate/synthetic.mkv?k=SYNTHETIC_GATE_SECRET_888",
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiSrv.Close()

	client, err := NewClientWithOptions(Options{
		Cookie:    cookie,
		BaseURL:   apiSrv.URL,
		UserAgent: customUA,
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	ctx := context.Background()
	fEntry, err := client.GetFileInfo(ctx, "fid_synthetic_001")
	if err != nil || fEntry == nil || fEntry.PickCode != "synthetic_pick_code_001" || fEntry.ParentCID != "cid_synthetic_parent" {
		t.Fatalf("GetFileInfo unexpected: entry=%+v err=%v", fEntry, err)
	}

	sess, err := client.OpenRangeSession(ctx, fEntry.PickCode)
	if err != nil {
		t.Fatalf("OpenRangeSession: %v", err)
	}
	if downurlUAGot != customUA {
		t.Fatalf("downurl UA = %q, want %q", downurlUAGot, customUA)
	}

	// 1. Bounded Range read across 302 redirect preserves User-Agent, Range, and merged CDN cookie.
	chunk, err := sess.ReadRange(ctx, 1024, 4096)
	if err != nil {
		t.Fatalf("ReadRange(1024, 4096): %v", err)
	}
	if len(chunk) != 4096 || string(chunk) != string(payloadData[1024:1024+4096]) {
		t.Fatalf("ReadRange data mismatch (len=%d)", len(chunk))
	}
	if gotUA, _ := edgeUAGot.Load().(string); gotUA != customUA {
		t.Fatalf("302 redirected User-Agent = %q, want %q", gotUA, customUA)
	}
	if gotRng, _ := edgeRangeGot.Load().(string); gotRng != "bytes=1024-5119" {
		t.Fatalf("302 redirected Range = %q, want bytes=1024-5119", gotRng)
	}
	if gotCk, _ := edgeCookieGot.Load().(string); !strings.Contains(gotCk, "cdn_auth=synthetic_cdn_cookie_111") {
		t.Fatalf("expected merged Set-Cookie on CDN request, got %q", gotCk)
	}

	// 2. When upstream ignores Range and returns 200 OK:
	// - offset == 0 truncates strictly to requested length via io.LimitReader.
	// - offset > 0 aborts immediately with ErrRangeNotSupported without pulling full stream.
	ignoreRangeMode.Store(true)
	headChunk, err := sess.ReadRange(ctx, 0, 2048)
	if err != nil {
		t.Fatalf("ReadRange(0, 2048) on 200 OK: %v", err)
	}
	if len(headChunk) != 2048 || string(headChunk) != string(payloadData[:2048]) {
		t.Fatalf("expected strict 2048-byte LimitReader truncation on 200 OK, got len=%d", len(headChunk))
	}
	if _, err := sess.ReadRange(ctx, 8192, 2048); !errors.Is(err, ErrRangeNotSupported) {
		t.Fatalf("expected ErrRangeNotSupported on non-zero offset 200 OK, got %v", err)
	}

	// 3. Network error (*url.Error) on closed CDN listener must completely redact signed CDN URL, query token, and cookies!
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	closedAddr := ln.Addr().String()
	_ = ln.Close()

	deadSession := &RangeSession{
		pickCode:     "synthetic_pick_code_dead",
		cdnURL:       "http://" + closedAddr + "/secret_path/movie.mkv?sign=SYNTHETIC_SECRET_TOKEN_XYZ&uid=synthetic_uid_777",
		userAgent:    customUA,
		cookie:       cookie,
		httpClient:   sess.httpClient,
		rangeTimeout: sess.rangeTimeout,
	}
	_, deadErr := deadSession.ReadRange(ctx, 0, 1024)
	if deadErr == nil {
		t.Fatal("expected network error on closed listener")
	}
	errMsg := deadErr.Error()
	for _, forbidden := range []string{
		"SYNTHETIC_SECRET_TOKEN_XYZ",
		"secret_path",
		"movie.mkv",
		"http://",
		"synthetic_cid_secret_777",
		"synthetic_seid_secret_777",
	} {
		if strings.Contains(errMsg, forbidden) {
			t.Fatalf("CDN error leaked sensitive token %q in error message: %s", forbidden, errMsg)
		}
	}

	// 4. Risk-control 429 from /app/chrome/downurl propagates ErrRiskControl and throttle.ErrRateLimited.
	rlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"state":false,"errno":911,"error":"操作太频繁 https://cdn.example.invalid/leak?k=SECRET"}`))
	}))
	defer rlSrv.Close()
	rlClient, err := NewClientWithOptions(Options{Cookie: cookie, BaseURL: rlSrv.URL})
	if err != nil {
		t.Fatalf("rlClient: %v", err)
	}
	_, rlErr := rlClient.OpenRangeSession(ctx, "synthetic_pick_code_rl")
	if !errors.Is(rlErr, ErrRiskControl) || !errors.Is(rlErr, throttle.ErrRateLimited) {
		t.Fatalf("expected ErrRiskControl & ErrRateLimited, got %v", rlErr)
	}
	if strings.Contains(rlErr.Error(), "cdn.example.invalid") || strings.Contains(rlErr.Error(), "SECRET") {
		t.Fatalf("rate-limit error leaked inline URL: %v", rlErr)
	}
}

func TestGetFileInfoReal115FileNameAndFileSizeFields(t *testing.T) {
	const cookie = "UID=synthetic_uid_info; CID=synthetic_cid_info; SEID=synthetic_seid_info"

	cases := []struct {
		name    string
		payload map[string]any
	}{
		{
			name: "array_data_with_file_name_and_file_size",
			payload: map[string]any{
				"state": true,
				"data": []map[string]any{
					{
						"file_id":       "fid_synthetic_real_1",
						"cid":           "cid_synthetic_folder_1",
						"file_name":     "RealShape.Episode.S01E02.mkv",
						"pick_code":     "synthetic_pick_code_real_1",
						"file_size":     "2147483648",
						"file_category": "1",
					},
				},
			},
		},
		{
			name: "single_object_data_with_file_name_and_size_byte",
			payload: map[string]any{
				"state": true,
				"data": map[string]any{
					"file_id":       "fid_synthetic_real_1",
					"parent_id":     "cid_synthetic_folder_1",
					"file_name":     "RealShape.Episode.S01E02.mkv",
					"pick_code":     "synthetic_pick_code_real_1",
					"size_byte":     2147483648,
					"file_category": "1",
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(tc.payload)
			}))
			defer srv.Close()

			client, err := NewClientWithOptions(Options{Cookie: cookie, BaseURL: srv.URL})
			if err != nil {
				t.Fatalf("NewClientWithOptions: %v", err)
			}
			got, err := client.GetFileInfo(context.Background(), "fid_synthetic_real_1")
			if err != nil || got == nil {
				t.Fatalf("GetFileInfo failed: got=%+v err=%v", got, err)
			}
			if got.FileID != "fid_synthetic_real_1" ||
				got.Name != "RealShape.Episode.S01E02.mkv" ||
				got.PickCode != "synthetic_pick_code_real_1" ||
				got.Size != 2147483648 ||
				got.IsDir {
				t.Fatalf("unexpected GetFileInfo entry: %+v", got)
			}
		})
	}
}
