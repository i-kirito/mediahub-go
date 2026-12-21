package hhkan

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"
)

func encryptAES256CBCForTest(t *testing.T, key, iv, plaintext []byte) []byte {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	pad := aes.BlockSize - (len(plaintext) % aes.BlockSize)
	padded := append(append([]byte(nil), plaintext...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)
	return append(append([]byte(nil), iv...), ct...)
}

func TestDecryptAES256CBCAndLeadingJSON(t *testing.T) {
	iv := []byte("0123456789abcdef")
	plain := []byte(`{"items":[{"id":123,"title":"<em>三傻</em>大闹宝莱坞"}]}trailing`)
	enc := encryptAES256CBCForTest(t, []byte(nativeAESKey), iv, plain)

	got, err := decryptAES256CBC([]byte(nativeAESKey), enc)
	if err != nil {
		t.Fatalf("decryptAES256CBC: %v", err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("decrypted mismatch: got=%q want=%q", got, plain)
	}
	obj, err := parseLeadingJSONObject(got)
	if err != nil {
		t.Fatalf("parseLeadingJSONObject: %v", err)
	}
	items, ok := obj["items"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("unexpected items: %#v", obj)
	}
}

func TestSignNativeRequestAndQuoteAll(t *testing.T) {
	if got := quoteAll("三傻 2009/a-b_c.d~"); got != "%E4%B8%89%E5%82%BB%202009%2Fa-b_c.d~" {
		t.Fatalf("quoteAll mismatch: %q", got)
	}
	sig := signNativeRequest("/vod/search/query", []queryPair{
		{k: "k", v: "三傻"},
		{k: "appId", v: "hkan"},
	}, "1700000000000")
	if len(sig) != 40 {
		t.Fatalf("expected 40-char sha1 hex, got %q", sig)
	}
}

func TestNativeClientEndToEndFlow(t *testing.T) {
	iv := []byte("fedcba9876543210")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("sign") == "" || r.Header.Get("x-token") == "" {
			http.Error(w, "missing signature headers", http.StatusBadRequest)
			return
		}
		var payload map[string]any
		switch r.URL.Path {
		case "/vod/search/query":
			payload = map[string]any{
				"items": []any{
					map[string]any{"id": 0, "title": "广告位"},
					map[string]any{
						"id":          "98765",
						"title":       "<font>三傻大闹宝莱坞</font>",
						"channelName": "电影",
						"year":        map[string]any{"name": "2009"},
						"area":        []any{map[string]any{"name": "印度"}},
						"labels":      []any{map[string]any{"name": "喜剧"}},
						"bottomLabel": "9.2分",
					},
				},
			}
		case "/v2/vod/detail.capi":
			payload = map[string]any{
				"id":        "98765",
				"title":     "三傻大闹宝莱坞",
				"magnetUrl": "vod/magnets?id=mkey-42",
				"summary":   "经典印度电影",
			}
		case "/vod/magnets.capi":
			payload = map[string]any{
				"magnets": []any{
					map[string]any{
						"items": []any{
							map[string]any{"id": "mid-1", "fileName": "3.Idiots.2009.1080p.BluRay", "fileSize": "12.5GB"},
						},
					},
				},
				"netdisk": []any{map[string]any{"title": "115网盘"}},
			}
		case "/vod/magnet/detail":
			payload = map[string]any{
				"fileName": "3.Idiots.2009.1080p.BluRay",
				"magnet":   "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
				"fileSize": "12.5GB",
			}
		default:
			http.NotFound(w, r)
			return
		}
		raw, _ := json.Marshal(payload)
		enc := encryptAES256CBCForTest(t, []byte(nativeAESKey), iv, raw)
		w.Header().Set("encrypted", "1")
		_, _ = w.Write(enc)
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatalf("split host port: %v", err)
	}
	port, _ := strconv.Atoi(portStr)

	nc := NewNative(5 * time.Second)
	nc.hosts = []string{host}
	nc.port = port

	client := NewWithNative("http://127.0.0.1:8899", "", 5*time.Second, nc)
	if client.Mode() != "builtin" || !client.Configured() {
		t.Fatalf("expected builtin configured client, got mode=%q configured=%v", client.Mode(), client.Configured())
	}

	ctx := context.Background()
	items, _, err := client.Search(ctx, "三傻", 10)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(items) != 1 || items[0].VodID != "98765" || items[0].Title != "三傻大闹宝莱坞" || items[0].Year != "2009" || items[0].Type != "电影" || items[0].Rating != "9.2" {
		t.Fatalf("unexpected search items: %+v", items)
	}

	bt, err := client.BTByVod(ctx, "98765")
	if err != nil {
		t.Fatalf("BTByVod: %v", err)
	}
	if !bt.HasBT || bt.Count != 1 || bt.Items[0].MagnetID != "mid-1" {
		t.Fatalf("unexpected BT result: %+v", bt)
	}

	mag, err := client.MagnetByID(ctx, "mid-1")
	if err != nil {
		t.Fatalf("MagnetByID: %v", err)
	}
	if mag.Magnet != "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567" || len(mag.PanList) != 1 {
		t.Fatalf("unexpected magnet result: %+v", mag)
	}

	// Stateful index fallback should also work via shared NativeClient.
	magIdx, err := client.Magnet(ctx, 0)
	if err != nil || magIdx.Magnet != mag.Magnet {
		t.Fatalf("stateful Magnet(0) failed: %+v err=%v", magIdx, err)
	}
}
