package upload115

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

func openTestDB(t *testing.T) *db.Manager {
	t.Helper()
	mgr, err := db.Open(context.Background(), db.Options{
		DataDir:             t.TempDir(),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr
}

// deterministicTestCipher returns an ECDHCipher with fixed key/iv/pubkey so httptest
// servers can decrypt client initupload requests and encrypt LZ4 responses cleanly.
func deterministicTestCipher(t *testing.T) *ECDHCipher {
	t.Helper()
	secret := make([]byte, 28)
	for i := range secret {
		secret[i] = byte(0x21 + i)
	}
	pub := make([]byte, 30)
	pub[0] = 29
	pub[1] = 0x02
	for i := 2; i < 30; i++ {
		pub[i] = byte(0x40 + i)
	}
	c, err := NewECDHCipherFromShared(secret, pub)
	if err != nil {
		t.Fatalf("NewECDHCipherFromShared: %v", err)
	}
	return c
}

type fakeQB struct {
	mu           sync.Mutex
	torrents     []QBTorrent
	listErr      error
	deletedCalls []string
	deleteErr    error
}

func (f *fakeQB) ListTorrents(ctx context.Context) ([]QBTorrent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	return append([]QBTorrent(nil), f.torrents...), nil
}

func (f *fakeQB) DeleteTorrent(ctx context.Context, clientID *int64, hash string, deleteFiles bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deletedCalls = append(f.deletedCalls, fmt.Sprintf("%s:%v", hash, deleteFiles))
	return nil
}

func (f *fakeQB) DeletedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.deletedCalls)
}

func TestECDHCipherAndLZ4(t *testing.T) {
	c, err := NewECDHCipher()
	if err != nil {
		t.Fatalf("NewECDHCipher: %v", err)
	}

	ts := int64(1735560000)
	tok, err := c.EncodeToken(ts)
	if err != nil {
		t.Fatalf("EncodeToken: %v", err)
	}
	gotTS, gotPub, err := DecodeToken(tok)
	if err != nil {
		t.Fatalf("DecodeToken: %v", err)
	}
	if gotTS != ts {
		t.Fatalf("timestamp mismatch: got %d want %d", gotTS, ts)
	}
	if !bytes.Equal(gotPub, c.pubKey) {
		t.Fatalf("pubkey mismatch")
	}

	// Tampered token must fail CRC check.
	rawTok, _ := base64.StdEncoding.DecodeString(tok)
	rawTok[0] ^= 0xFF
	if _, _, err := DecodeToken(base64.StdEncoding.EncodeToString(rawTok)); err == nil {
		t.Fatal("expected CRC mismatch for tampered k_ec token")
	}

	// Round-trip Encrypt / DecryptRaw
	plain := []byte("appid=0&filename=test.mkv&filesize=12345")
	enc, err := c.Encrypt(plain)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	decRaw, err := c.DecryptRaw(enc)
	if err != nil {
		t.Fatalf("DecryptRaw: %v", err)
	}
	if !bytes.Equal(decRaw, plain) {
		t.Fatalf("DecryptRaw mismatch: got %q want %q", decRaw, plain)
	}

	// Round-trip 115 response (LZ4 + length prefix + AES-CBC)
	jsonResp := []byte(`{"status":2,"pickcode":"abc123","fileid":"999","target":"U_1_100"}`)
	encResp, err := c.EncryptResponseForTest(jsonResp)
	if err != nil {
		t.Fatalf("EncryptResponseForTest: %v", err)
	}
	decResp, err := c.Decrypt(encResp)
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if !bytes.Equal(decResp, jsonResp) {
		t.Fatalf("Decrypt mismatch: got %q want %q", decResp, jsonResp)
	}

	// LZ4 back-reference & overlapping match (RLE): "ABCD" + match(offset=4, len=8) -> "ABCDABCDABCD"
	// token = (4<<4) | (8-4) = 0x44, literals="ABCD", offset=4 (0x04, 0x00)
	lz4WithMatch := []byte{0x44, 'A', 'B', 'C', 'D', 0x04, 0x00}
	out, err := lz4DecompressBlock(lz4WithMatch, 1024)
	if err != nil {
		t.Fatalf("lz4DecompressBlock with match: %v", err)
	}
	if string(out) != "ABCDABCDABCD" {
		t.Fatalf("unexpected lz4 match output: %q", string(out))
	}

	// Non-ECDH short body must error cleanly without panic.
	if _, err := c.Decrypt([]byte("<html>403</html>")); err == nil {
		t.Fatal("expected error decrypting non-ECDH HTML")
	}
}

func TestStreamingDigestAndRangeSHA1(t *testing.T) {
	dir := t.TempDir()
	// File > 128 KiB to test preid != fileid
	data := bytes.Repeat([]byte("MEDIAHUB-115-STREAMING-HASH-BLOCK-"), 6000) // ~204 KB
	fp := filepath.Join(dir, "video.mkv")
	if err := os.WriteFile(fp, data, 0o644); err != nil {
		t.Fatal(err)
	}

	digest, err := ComputeFileDigest(context.Background(), fp)
	if err != nil {
		t.Fatalf("ComputeFileDigest: %v", err)
	}
	wantPre := sha1.Sum(data[:128*1024])
	wantFull := sha1.Sum(data)
	if digest.Size != int64(len(data)) {
		t.Fatalf("size mismatch: got %d want %d", digest.Size, len(data))
	}
	if digest.PreID != strings.ToUpper(hex.EncodeToString(wantPre[:])) {
		t.Fatalf("PreID mismatch: got %s", digest.PreID)
	}
	if digest.FileID != strings.ToUpper(hex.EncodeToString(wantFull[:])) {
		t.Fatalf("FileID mismatch: got %s", digest.FileID)
	}

	// Small file < 128 KiB: preid == fileid
	smallPath := filepath.Join(dir, "small.srt")
	if err := os.WriteFile(smallPath, []byte("1\n00:00:01,000 --> 00:00:02,000\nHello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	smallDigest, err := ComputeFileDigest(context.Background(), smallPath)
	if err != nil {
		t.Fatalf("small ComputeFileDigest: %v", err)
	}
	if smallDigest.PreID != smallDigest.FileID {
		t.Fatalf("expected preid == fileid for small file, got %s vs %s", smallDigest.PreID, smallDigest.FileID)
	}

	// Inclusive range [100, 511]
	gotRange, err := ComputeRangeSHA1(context.Background(), fp, "100-511")
	if err != nil {
		t.Fatalf("ComputeRangeSHA1: %v", err)
	}
	wantRange := sha1.Sum(data[100:512])
	if gotRange != strings.ToUpper(hex.EncodeToString(wantRange[:])) {
		t.Fatalf("range sha1 mismatch: got %s want %s", gotRange, strings.ToUpper(hex.EncodeToString(wantRange[:])))
	}
}

func TestProtocolRapidHitAndSignCheck(t *testing.T) {
	ctx := context.Background()
	testCipher := deterministicTestCipher(t)
	watchDir := t.TempDir()
	movieDir := filepath.Join(watchDir, "Inception.2010.2160p")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fileData := bytes.Repeat([]byte("INCEPTION-DATA-0123456789"), 6000) // ~150 KB
	movieFile := filepath.Join(movieDir, "Inception.2010.mkv")
	if err := os.WriteFile(movieFile, fileData, 0o644); err != nil {
		t.Fatal(err)
	}

	expectedRangeSHA1 := sha1.Sum(fileData[1024:2048]) // inclusive 1024-2047
	expectedRangeHex := strings.ToUpper(hex.EncodeToString(expectedRangeSHA1[:]))

	var initCalls atomic.Int32
	var ossCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/app/uploadinfo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"user_id":        987654,
				"userkey":        "TESTUSERKEY123456",
				"size_limit":     107374182400,
				"upload_allowed": true,
			})
		case r.URL.Path == "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case r.URL.Path == "/files/add":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": "555000111"})
		case r.URL.Path == "/4.0/initupload.php":
			callNum := initCalls.Add(1)
			kEC := r.URL.Query().Get("k_ec")
			tokTS, _, err := DecodeToken(kEC)
			if err != nil {
				t.Errorf("invalid k_ec: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			body, _ := io.ReadAll(r.Body)
			plain, err := testCipher.DecryptRaw(body)
			if err != nil {
				t.Errorf("decrypt initupload body: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			form, err := url.ParseQuery(string(plain))
			if err != nil {
				t.Errorf("parse form: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			// Verify 13-digit millisecond timestamp t and low 32-bit consistency with DecodeToken(k_ec).
			tStr := form.Get("t")
			if len(tStr) != 13 {
				t.Errorf("expected 13-digit millisecond timestamp t, got %q", tStr)
			}
			tVal, parseErr := strconv.ParseInt(tStr, 10, 64)
			if parseErr != nil || uint32(tokTS) != uint32(tVal) {
				t.Errorf("k_ec timestamp mismatch: got %d (low32=%d) want low32(%s)=%d", tokTS, uint32(tokTS), tStr, uint32(tVal))
			}
			// Verify sig & token
			wantSig := GenerateUploadSignature(987654, "TESTUSERKEY123456", form.Get("fileid"), form.Get("target"))
			if form.Get("sig") != wantSig {
				t.Errorf("sig mismatch: got %s want %s", form.Get("sig"), wantSig)
			}
			wantTok := GenerateUploadToken(987654, form.Get("fileid"), form.Get("filesize"), form.Get("sign_key"), form.Get("sign_val"), form.Get("t"), uploadAppVersion)
			if form.Get("token") != wantTok {
				t.Errorf("token mismatch: got %s want %s", form.Get("token"), wantTok)
			}

			var respPayload map[string]any
			if callNum == 1 {
				// First call triggers status=7 sign_check challenge!
				respPayload = map[string]any{
					"status":     7,
					"statuscode": 701,
					"sign_key":   "signkey-round1",
					"sign_check": "1024-2047",
				}
			} else {
				if form.Get("sign_key") != "signkey-round1" || form.Get("sign_val") != expectedRangeHex {
					t.Errorf("sign_check mismatch: key=%q val=%q want=%q", form.Get("sign_key"), form.Get("sign_val"), expectedRangeHex)
				}
				respPayload = map[string]any{
					"status":   2,
					"pickcode": "pk-rapid-hit-001",
					"fileid":   "fid-rapid-001",
					"target":   form.Get("target"),
				}
			}
			rawJSON, _ := json.Marshal(respPayload)
			encResp, _ := testCipher.EncryptResponseForTest(rawJSON)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(encResp)
		default:
			ossCalls.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	mgr := openTestDB(t)
	qb := &fakeQB{
		torrents: []QBTorrent{{
			Hash:        "aabbccddeeff00112233445566778899aabbccdd",
			Name:        "Inception.2010.2160p",
			State:       "uploading",
			Progress:    1.0,
			SavePath:    watchDir,
			ContentPath: movieDir,
			ClientID:    1,
		}},
	}
	client := NewNativeClient(NativeClientOptions{
		CookieProvider: func(context.Context) string { return "UID=12345_A;CID=secretcid999;SEID=secretseid999" },
		ProBaseURL:     srv.URL,
		UplbBaseURL:    srv.URL,
		WebBaseURL:     srv.URL,
		OSSEndpoint:    srv.URL,
		OSSPathStyle:   true,
		ECDHFactory:    func() (*ECDHCipher, error) { return testCipher, nil },
	})
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithProtocolClient(client),
		WithQBClient(qb),
	)
	enabled := true
	delay := 0
	if _, err := svc.UpdateConfig(ctx, ConfigUpdateRequest{
		Enabled:            &enabled,
		WatchDir:           &watchDir,
		UploadDelaySeconds: &delay,
	}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}

	scanRes, err := svc.ScanOnce(ctx)
	if err != nil {
		t.Fatalf("ScanOnce: %v", err)
	}
	if scanRes.EnqueuedQB != 1 {
		t.Fatalf("expected 1 enqueued qb job, got %+v", scanRes)
	}

	processed, err := svc.ProcessNextQueuedJob(ctx)
	if err != nil || !processed {
		t.Fatalf("ProcessNextQueuedJob: processed=%v err=%v", processed, err)
	}

	if initCalls.Load() != 2 {
		t.Fatalf("expected 2 initupload calls (status=7 then status=2), got %d", initCalls.Load())
	}
	if ossCalls.Load() != 0 {
		t.Fatalf("expected 0 OSS calls on rapid hit, got %d", ossCalls.Load())
	}
	if qb.DeletedCount() != 1 {
		t.Fatalf("expected torrent deleted once after confirmed rapid upload, got %d", qb.DeletedCount())
	}
	if _, err := os.Stat(movieDir); !os.IsNotExist(err) {
		t.Fatalf("expected local release dir cleaned after confirmed upload, stat err=%v", err)
	}
	// Verify watchDir root still exists!
	if fi, err := os.Stat(watchDir); err != nil || !fi.IsDir() {
		t.Fatalf("watchDir root must remain intact: err=%v", err)
	}

	hist, err := svc.ListHistory(ctx, HistoryFilter{Limit: 10})
	if err != nil || len(hist.Items) != 1 {
		t.Fatalf("ListHistory: len=%d err=%v", len(hist.Items), err)
	}
	job := hist.Items[0]
	if job.Status != StatusCompleted || job.UploadMode != ModeRapid || !job.TorrentDeleted || !job.LocalDeleted {
		t.Fatalf("unexpected completed rapid job: %+v", job)
	}
}

func TestOSSMultipartResumeSTSRefreshAndCallback(t *testing.T) {
	ctx := context.Background()
	testCipher := deterministicTestCipher(t)
	watchDir := t.TempDir()
	releaseDir := filepath.Join(watchDir, "Dune.Part.Two.2024")
	if err := os.MkdirAll(releaseDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// 320 KiB file -> with partSize=128 KiB => 3 parts (128 KiB, 128 KiB, 64 KiB)
	fileData := make([]byte, 320*1024)
	for i := range fileData {
		fileData[i] = byte(i % 251)
	}
	videoPath := filepath.Join(releaseDir, "Dune.Part.Two.2024.mkv")
	if err := os.WriteFile(videoPath, fileData, 0o644); err != nil {
		t.Fatal(err)
	}

	var (
		clockMu         sync.Mutex
		now             = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		mu              sync.Mutex
		initUploadCalls int
		initiateCalls   int
		tokenCalls      int
		partUploads     = make(map[int]int)
		receivedParts   = make(map[int][]byte)
		failPart2Once   = true
		callbackOK      bool
		seenTokens      []string
	)
	nowFunc := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Always read request body BEFORE taking any test lock so client progress callbacks never block.
		reqBody, _ := io.ReadAll(r.Body)

		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/app/uploadinfo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"user_id":        112233,
				"userkey":        "MULTIPARTKEY999",
				"size_limit":     107374182400,
				"upload_allowed": true,
			})
		case r.URL.Path == "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case r.URL.Path == "/files/add":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": "7770001"})
		case r.URL.Path == "/4.0/initupload.php":
			initUploadCalls++
			respPayload := map[string]any{
				"status": 1,
				"bucket": "fhnfile",
				"object": "obj/dune-2024.mkv",
				"callback": map[string]any{
					"callback":     `{"callbackUrl":"https://uplb.115.com/cb","callbackBody":"uid=112233"}`,
					"callback_var": `{"x:uid":"112233"}`,
				},
			}
			rawJSON, _ := json.Marshal(respPayload)
			encResp, _ := testCipher.EncryptResponseForTest(rawJSON)
			_, _ = w.Write(encResp)
		case r.URL.Path == "/3.0/gettoken.php":
			tokenCalls++
			curNow := nowFunc()
			// Token #1 expires in 3 minutes (within 5m refresh margin on next part after clock advances!)
			exp := curNow.Add(3 * time.Minute)
			if tokenCalls >= 2 {
				exp = curNow.Add(1 * time.Hour)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"StatusCode":      "200",
				"AccessKeyID":     fmt.Sprintf("STS.AK%d", tokenCalls),
				"AccessKeySecret": fmt.Sprintf("SKSECRET%d", tokenCalls),
				"SecurityToken":   fmt.Sprintf("SECTOK%d", tokenCalls),
				"Expiration":      exp.Format(time.RFC3339),
			})
		case r.URL.Path == "/fhnfile/obj/dune-2024.mkv":
			// Verify OSS V1 Authorization & SecurityToken headers are present.
			if !strings.HasPrefix(r.Header.Get("Authorization"), "OSS STS.AK") {
				t.Errorf("missing OSS Authorization header: %q", r.Header.Get("Authorization"))
				w.WriteHeader(http.StatusForbidden)
				return
			}
			secTok := r.Header.Get("x-oss-security-token")
			seenTokens = append(seenTokens, secTok)

			q := r.URL.Query()
			switch {
			case r.Method == http.MethodPost && q.Has("uploads"):
				if !q.Has("uploads") || !q.Has("sequential") || !q.Has("x-oss-enable-sha1") {
					t.Errorf("InitiateMultipartUpload missing required subresources, got raw query %q", r.URL.RawQuery)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				// Verify exact OSS V1 HMAC-SHA1 signature includes ?sequential&uploads&x-oss-enable-sha1.
				authHdr := r.Header.Get("Authorization")
				wantSub := map[string]string{
					"uploads":           "",
					"sequential":        "",
					"x-oss-enable-sha1": "",
				}
				stringToSign := r.Method + "\n" +
					r.Header.Get("Content-MD5") + "\n" +
					r.Header.Get("Content-Type") + "\n" +
					r.Header.Get("Date") + "\n" +
					canonicalizeOSSHeaders(r.Header) +
					canonicalizeOSSResource("fhnfile", "obj/dune-2024.mkv", wantSub)
				mac := hmac.New(sha1.New, []byte(fmt.Sprintf("SKSECRET%d", tokenCalls)))
				_, _ = mac.Write([]byte(stringToSign))
				wantAuth := fmt.Sprintf("OSS STS.AK%d:%s", tokenCalls, base64.StdEncoding.EncodeToString(mac.Sum(nil)))
				if authHdr == "" || authHdr != wantAuth {
					t.Errorf("InitiateMultipartUpload Authorization mismatch: got %q want %q", authHdr, wantAuth)
					w.WriteHeader(http.StatusForbidden)
					return
				}
				initiateCalls++
				w.Header().Set("Content-Type", "application/xml")
				_, _ = w.Write([]byte(`<InitiateMultipartUploadResult><Bucket>fhnfile</Bucket><Key>obj/dune-2024.mkv</Key><UploadId>UPID-RESUME-42</UploadId></InitiateMultipartUploadResult>`))
			case r.Method == http.MethodPut && q.Get("partNumber") != "":
				pn, _ := strconv.Atoi(q.Get("partNumber"))
				if q.Get("uploadId") != "UPID-RESUME-42" {
					t.Errorf("unexpected uploadId: %s", q.Get("uploadId"))
					w.WriteHeader(http.StatusNotFound)
					return
				}
				partUploads[pn]++
				if pn == 2 && failPart2Once {
					failPart2Once = false
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte("transient network error on part 2"))
					return
				}
				receivedParts[pn] = reqBody
				// Advance clock by 2 minutes after part 2 so STS #1 is within refresh margin before part 3!
				if pn == 2 {
					advanceClock(2 * time.Minute)
				}
				w.Header().Set("ETag", fmt.Sprintf(`"etag-part-%d"`, pn))
				w.WriteHeader(http.StatusOK)
			case r.Method == http.MethodPost && q.Get("uploadId") == "UPID-RESUME-42":
				cb := r.Header.Get("x-oss-callback")
				cbVar := r.Header.Get("x-oss-callback-var")
				if cb == "" || cbVar == "" {
					t.Errorf("missing X-Oss-Callback or X-Oss-Callback-Var headers")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				var complete struct {
					Parts []struct {
						PartNumber int    `xml:"PartNumber"`
						ETag       string `xml:"ETag"`
					} `xml:"Part"`
				}
				if err := xml.Unmarshal(reqBody, &complete); err != nil || len(complete.Parts) != 3 {
					t.Errorf("unexpected CompleteMultipartUpload XML: err=%v parts=%d body=%s", err, len(complete.Parts), string(reqBody))
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				callbackOK = true
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true,
					"data": map[string]any{
						"file_id":   "fid-oss-9988",
						"pick_code": "pk-oss-9988",
						"sha1":      "ok",
					},
				})
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	mgr := openTestDB(t)
	qb := &fakeQB{
		torrents: []QBTorrent{{
			Hash:        "1122334455667788990011223344556677889900",
			Name:        "Dune.Part.Two.2024",
			State:       "stalledUP",
			Progress:    1.0,
			SavePath:    watchDir,
			ContentPath: releaseDir,
			ClientID:    1,
		}},
	}
	client := NewNativeClient(NativeClientOptions{
		CookieProvider:     func(context.Context) string { return "UID=112233;CID=cidsecret;SEID=seidsecret" },
		ProBaseURL:         srv.URL,
		UplbBaseURL:        srv.URL,
		WebBaseURL:         srv.URL,
		OSSEndpoint:        srv.URL,
		OSSPathStyle:       true,
		MultipartThreshold: 64 * 1024,  // 64 KiB
		MinPartSize:        64 * 1024,  // 64 KiB
		DefaultPartSize:    128 * 1024, // 128 KiB -> 3 parts
		STSRefreshMargin:   5 * time.Minute,
		ECDHFactory:        func() (*ECDHCipher, error) { return testCipher, nil },
		NowFunc:            nowFunc,
	})
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithProtocolClient(client),
		WithQBClient(qb),
		WithNowFunc(nowFunc),
		WithRetryBackoffBase(time.Second),
	)
	enabled := true
	delay := 0
	if _, err := svc.UpdateConfig(ctx, ConfigUpdateRequest{
		Enabled:            &enabled,
		WatchDir:           &watchDir,
		UploadDelaySeconds: &delay,
	}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}

	if _, err := svc.ScanOnce(ctx); err != nil {
		t.Fatalf("ScanOnce: %v", err)
	}

	// Attempt 1: part 1 succeeds & checkpoints in SQLite; part 2 fails transiently!
	processed, err := svc.ProcessNextQueuedJob(ctx)
	if !processed || err == nil {
		t.Fatalf("expected attempt 1 to fail on part 2: processed=%v err=%v", processed, err)
	}
	// MUST NOT delete torrent or local file on failure!
	if qb.DeletedCount() != 0 {
		t.Fatalf("torrent must NOT be deleted on failure, got %d", qb.DeletedCount())
	}
	if _, statErr := os.Stat(videoPath); statErr != nil {
		t.Fatalf("local file must NOT be deleted on failure: %v", statErr)
	}

	// Advance clock past retry backoff and run Attempt 2 (breakpoint resume!).
	advanceClock(2 * time.Minute)

	processed, err = svc.ProcessNextQueuedJob(ctx)
	if !processed || err != nil {
		t.Fatalf("expected resumed attempt 2 to succeed: processed=%v err=%v", processed, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if initUploadCalls != 1 {
		t.Fatalf("expected initupload called once (resumed from SQLite), got %d", initUploadCalls)
	}
	if initiateCalls != 1 {
		t.Fatalf("expected InitiateMultipartUpload called once (resumed uploadId), got %d", initiateCalls)
	}
	if partUploads[1] != 1 {
		t.Fatalf("expected part 1 uploaded ONLY ONCE (skipped on resume), got %d", partUploads[1])
	}
	if partUploads[2] != 2 || partUploads[3] != 1 {
		t.Fatalf("unexpected part upload counts: %+v", partUploads)
	}
	if tokenCalls < 2 {
		t.Fatalf("expected STS token refreshed at least once (got %d calls)", tokenCalls)
	}
	if !callbackOK {
		t.Fatal("expected CompleteMultipartUpload callback verification to succeed")
	}
	// Reassemble uploaded bytes and verify byte-exact integrity!
	var reassembled []byte
	reassembled = append(reassembled, receivedParts[1]...)
	reassembled = append(reassembled, receivedParts[2]...)
	reassembled = append(reassembled, receivedParts[3]...)
	if !bytes.Equal(reassembled, fileData) {
		t.Fatalf("reassembled multipart bytes do not match original file (got %d want %d)", len(reassembled), len(fileData))
	}
	if qb.DeletedCount() != 1 {
		t.Fatalf("expected torrent deleted once after full confirmation, got %d", qb.DeletedCount())
	}
	if _, statErr := os.Stat(releaseDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected local dir cleaned after completion, stat err=%v", statErr)
	}
}

func TestTokenBucketRateLimiter(t *testing.T) {
	// Unlimited (0) should return immediately.
	unlimited := NewTokenBucket(0)
	if err := unlimited.Wait(context.Background(), 1024*1024); err != nil {
		t.Fatalf("unlimited Wait: %v", err)
	}

	// Limited to 100 KiB/s -> burst = 100 KiB, sending 130 KiB should wait ~300ms.
	tb := NewTokenBucket(100)
	payload := make([]byte, 130*1024)
	start := time.Now()
	pr := NewProgressReader(context.Background(), bytes.NewReader(payload), tb, nil)
	n, err := io.Copy(io.Discard, pr)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("rate limited read: %v", err)
	}
	if n != int64(len(payload)) {
		t.Fatalf("short read: got %d want %d", n, len(payload))
	}
	if elapsed < 150*time.Millisecond {
		t.Fatalf("expected throttling delay >= 150ms for 30KiB over burst at 100KiB/s, got %v", elapsed)
	}

	// Cancellation must abort Wait promptly.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	tbSlow := NewTokenBucket(1) // 1 KiB/s
	_ = tbSlow.Wait(context.Background(), 32*1024) // drain initial burst
	if err := tbSlow.Wait(cancelCtx, 10*1024); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestClassifierDBPriorityRegexFallbackAndBDMV(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)

	// 1. Seed content_subscriptions + pt_dispatch_history (tv) whose filename looks like a movie!
	res, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO content_subscriptions (title, media_type, status, enabled, created_at, updated_at)
		VALUES ('Arcane', 'tv', 'active', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')
	`)
	if err != nil {
		t.Fatalf("insert subscription: %v", err)
	}
	subID, _ := res.LastInsertId()
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO pt_dispatch_history (subscription_id, torrent_title, info_hash, status, dry_run, created_at)
		VALUES (?, 'Arcane.2024.2160p.WEB-DL', 'ABCDEF1234567890ABCDEF1234567890ABCDEF12', 'pushed', 0, '2026-01-01T00:00:00Z')
	`, subID); err != nil {
		t.Fatalf("insert pt_dispatch_history: %v", err)
	}

	// DB lookup by case-insensitive info_hash wins over filename heuristic!
	got := ClassifyMediaType(ctx, mgr.MediaHub.Reader, "abcdef1234567890abcdef1234567890abcdef12", "Arcane.2024.2160p.WEB-DL", nil, false)
	if got != "tv" {
		t.Fatalf("expected DB lookup to classify as tv, got %q", got)
	}

	// 2. Seed pt_custom_rss_history (movie) matched by normalized title!
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO pt_custom_rss_tasks (name, mode, enabled, created_at, updated_at)
		VALUES ('TestRSS', 'custom_subscribe', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')
	`); err != nil {
		t.Fatalf("insert custom rss task: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO pt_custom_rss_history (task_id, item_key, title, torrent_title, media_type, season, created_at)
		VALUES (1, 'k1', 'Oppenheimer', 'Oppenheimer.2023.S01.Special.Remux', 'movie', 0, '2026-01-01T00:00:00Z')
	`); err != nil {
		t.Fatalf("insert custom rss history: %v", err)
	}
	got = ClassifyMediaType(ctx, mgr.MediaHub.Reader, "", "Oppenheimer 2023 S01 Special Remux", nil, false)
	if got != "movie" {
		t.Fatalf("expected custom_rss_history DB lookup to return movie, got %q", got)
	}

	// 3. Seed download_task_links with season > 0 -> tv
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO download_task_links (client_id, task_id, season, title, created_at, updated_at)
		VALUES (1, 'deadbeef00000000000000000000000000000001', 2, 'Severance', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')
	`); err != nil {
		t.Fatalf("insert download_task_links: %v", err)
	}
	got = ClassifyMediaType(ctx, mgr.MediaHub.Reader, "DEADBEEF00000000000000000000000000000001", "Severance.2160p", nil, false)
	if got != "tv" {
		t.Fatalf("expected download_task_links season>0 to return tv, got %q", got)
	}

	// 4. Regex fallbacks
	for _, tc := range []struct {
		name  string
		files []ScannedFile
		bdmv  bool
		want  string
	}{
		{"Breaking.Bad.S01E01.1080p.mkv", nil, false, "tv"},
		{"Game.of.Thrones.Season 4.Complete", nil, false, "tv"},
		{"三体.第1季.2160p", nil, false, "tv"},
		{"MultiEpisodePack", []ScannedFile{{FileName: "01.mkv", IsVideo: true}, {FileName: "02.mkv", IsVideo: true}}, false, "tv"},
		{"Interstellar.2014.UHD.BluRay.2160p", []ScannedFile{{FileName: "Interstellar.mkv", IsVideo: true}, {FileName: "Interstellar.ass", IsVideo: false}}, false, "movie"},
		{"Avatar.2009.BDMV", []ScannedFile{{FileName: "00001.m2ts", IsVideo: true}, {FileName: "00002.m2ts", IsVideo: true}}, true, "movie"},
	} {
		if res := ClassifyMediaType(ctx, mgr.MediaHub.Reader, "", tc.name, tc.files, tc.bdmv); res != tc.want {
			t.Errorf("ClassifyMediaType(%q) = %q, want %q", tc.name, res, tc.want)
		}
	}

	// 5. File filter & BDMV directory preservation + sample/incomplete filtering
	watchDir := t.TempDir()
	bdmvRoot := filepath.Join(watchDir, "Blade.Runner.2049.BDMV")
	streamDir := filepath.Join(bdmvRoot, "BDMV", "STREAM")
	if err := os.MkdirAll(streamDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(bdmvRoot, "BDMV", "index.bdmv"), []byte("INDX"), 0o644)
	_ = os.WriteFile(filepath.Join(streamDir, "00001.m2ts"), []byte("M2TSDATA"), 0o644)
	_ = os.WriteFile(filepath.Join(bdmvRoot, "readme.nfo"), []byte("ignore me"), 0o644)

	files, _, incomplete, isBDMV, err := ScanLocalCandidate(watchDir, bdmvRoot)
	if err != nil || incomplete || !isBDMV {
		t.Fatalf("ScanLocalCandidate BDMV failed: err=%v incomplete=%v isBDMV=%v", err, incomplete, isBDMV)
	}
	if len(files) != 2 {
		t.Fatalf("expected 2 BDMV files (index.bdmv + 00001.m2ts), got %+v", files)
	}

	// Incomplete .!qB inside directory must mark incomplete=true
	incompDir := filepath.Join(watchDir, "Downloading.Show.S01")
	_ = os.MkdirAll(incompDir, 0o755)
	_ = os.WriteFile(filepath.Join(incompDir, "ep01.mkv.!qB"), []byte("partial"), 0o644)
	_, _, incomplete, _, err = ScanLocalCandidate(watchDir, incompDir)
	if err != nil || !incomplete {
		t.Fatalf("expected incomplete=true for .!qB file, got err=%v incomplete=%v", err, incomplete)
	}
}

func TestPathGuardPreventsTraversalSymlinkAndRootDeletion(t *testing.T) {
	base := t.TempDir()
	watchDir := filepath.Join(base, "watch")
	outsideDir := filepath.Join(base, "outside")
	if err := os.MkdirAll(watchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outsideDir, "precious.mkv")
	if err := os.WriteFile(outsideFile, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Refuse deleting watchDir root itself
	if err := SafeDeleteInsideWatchDir(watchDir, watchDir); !errors.Is(err, ErrWatchDirRoot) {
		t.Fatalf("expected ErrWatchDirRoot for watchDir root, got %v", err)
	}

	// 2. Refuse path traversal escaping watchDir
	traversal := filepath.Join(watchDir, "..", "outside", "precious.mkv")
	if err := SafeDeleteInsideWatchDir(watchDir, traversal); !errors.Is(err, ErrPathOutsideRoot) {
		t.Fatalf("expected ErrPathOutsideRoot for traversal, got %v", err)
	}
	if _, err := os.Stat(outsideFile); err != nil {
		t.Fatalf("outside file must still exist: %v", err)
	}

	// 3. Refuse symlink inside watchDir pointing outside watchDir
	symlinkPath := filepath.Join(watchDir, "escape-link")
	if err := os.Symlink(outsideDir, symlinkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if err := SafeDeleteInsideWatchDir(watchDir, filepath.Join(symlinkPath, "precious.mkv")); !errors.Is(err, ErrPathOutsideRoot) {
		t.Fatalf("expected ErrPathOutsideRoot for symlink escape, got %v", err)
	}
	if _, err := os.Stat(outsideFile); err != nil {
		t.Fatalf("outside file via symlink must still exist: %v", err)
	}

	// 4. Valid nested file deletion + empty parent pruning while keeping watchDir intact
	nestedDir := filepath.Join(watchDir, "nested", "movie")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	nestedFile := filepath.Join(nestedDir, "film.mkv")
	if err := os.WriteFile(nestedFile, []byte("delete me"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SafeDeleteInsideWatchDir(watchDir, nestedFile); err != nil {
		t.Fatalf("SafeDeleteInsideWatchDir valid file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(watchDir, "nested")); !os.IsNotExist(err) {
		t.Fatalf("expected empty parent subdir pruned, got err=%v", err)
	}
	if fi, err := os.Stat(watchDir); err != nil || !fi.IsDir() {
		t.Fatalf("watchDir root must remain intact: err=%v", err)
	}
}

func TestSingleFileFailureNeverDeletesTorrentOrLocalAndEnforcesRetryLimit(t *testing.T) {
	ctx := context.Background()
	testCipher := deterministicTestCipher(t)
	watchDir := t.TempDir()
	showDir := filepath.Join(watchDir, "TestShow.S01")
	if err := os.MkdirAll(showDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ep1 := filepath.Join(showDir, "TestShow.S01E01.mkv")
	ep2 := filepath.Join(showDir, "TestShow.S01E02.mkv")
	_ = os.WriteFile(ep1, []byte("episode-1-content"), 0o644)
	_ = os.WriteFile(ep2, []byte("episode-2-content"), 0o644)

	var failEp2 atomic.Bool
	failEp2.Store(true)

	secretCookie := "UID=999888_A;CID=supersecretcid;SEID=supersecretseid"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/uploadinfo":
			_ = json.NewEncoder(w).Encode(map[string]any{"user_id": 999888, "userkey": "SECRETUSERKEY888", "upload_allowed": true})
		case "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case "/files/add":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": "333444"})
		case "/4.0/initupload.php":
			body, _ := io.ReadAll(r.Body)
			plain, _ := testCipher.DecryptRaw(body)
			form, _ := url.ParseQuery(string(plain))
			if form.Get("filename") == "TestShow.S01E02.mkv" && failEp2.Load() {
				// Return error containing cookie to also verify error redaction!
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("upstream failed with cookie " + secretCookie + " and userkey SECRETUSERKEY888"))
				return
			}
			rawJSON, _ := json.Marshal(map[string]any{
				"status":   2,
				"pickcode": "pk-" + form.Get("filename"),
				"fileid":   "fid-" + form.Get("filename"),
			})
			enc, _ := testCipher.EncryptResponseForTest(rawJSON)
			_, _ = w.Write(enc)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	mgr := openTestDB(t)
	qb := &fakeQB{
		torrents: []QBTorrent{{
			Hash:        "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Name:        "TestShow.S01",
			State:       "uploading",
			Progress:    1.0,
			SavePath:    watchDir,
			ContentPath: showDir,
			ClientID:    1,
		}},
	}
	client := NewNativeClient(NativeClientOptions{
		CookieProvider: func(context.Context) string { return secretCookie },
		ProBaseURL:     srv.URL,
		UplbBaseURL:    srv.URL,
		WebBaseURL:     srv.URL,
		OSSEndpoint:    srv.URL,
		OSSPathStyle:   true,
		ECDHFactory:    func() (*ECDHCipher, error) { return testCipher, nil },
		NowFunc:        nowFn,
	})
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithProtocolClient(client),
		WithQBClient(qb),
		WithNowFunc(nowFn),
		WithRetryBackoffBase(time.Second),
	)
	enabled := true
	delay := 0
	maxRetries := 3
	if _, err := svc.UpdateConfig(ctx, ConfigUpdateRequest{
		Enabled:            &enabled,
		WatchDir:           &watchDir,
		UploadDelaySeconds: &delay,
		MaxRetries:         &maxRetries,
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.ScanOnce(ctx); err != nil {
		t.Fatal(err)
	}

	// Run 3 failing attempts -> reaches max_retries=3 and becomes failed.
	for attempt := 1; attempt <= 3; attempt++ {
		processed, err := svc.ProcessNextQueuedJob(ctx)
		if !processed || err == nil {
			t.Fatalf("attempt %d: expected failure, got processed=%v err=%v", attempt, processed, err)
		}
		if strings.Contains(err.Error(), "supersecretcid") || strings.Contains(err.Error(), "SECRETUSERKEY888") {
			t.Fatalf("error leaked secret material: %s", err.Error())
		}
		if qb.DeletedCount() != 0 {
			t.Fatalf("attempt %d: torrent must NEVER be deleted on partial failure", attempt)
		}
		if _, sErr := os.Stat(ep1); sErr != nil {
			t.Fatalf("attempt %d: ep1 must remain on disk on partial failure", attempt)
		}
		if _, sErr := os.Stat(ep2); sErr != nil {
			t.Fatalf("attempt %d: ep2 must remain on disk on partial failure", attempt)
		}
		clockMu.Lock()
		now = now.Add(10 * time.Minute)
		clockMu.Unlock()
	}

	hist, _ := svc.ListHistory(ctx, HistoryFilter{Limit: 10})
	if len(hist.Items) != 1 || hist.Items[0].Status != StatusFailed || hist.Items[0].RetryCount != 3 {
		t.Fatalf("expected failed job with retry_count=3, got %+v", hist.Items)
	}
	if strings.Contains(hist.Items[0].ErrorMessage, "supersecretcid") || strings.Contains(hist.Items[0].ErrorMessage, "SECRETUSERKEY888") {
		t.Fatalf("persisted error_message leaked secrets: %s", hist.Items[0].ErrorMessage)
	}

	// Manual retry after fixing ep2 -> succeeds and cleans up!
	failEp2.Store(false)
	if _, err := svc.RetryJob(ctx, hist.Items[0].ID); err != nil {
		t.Fatalf("RetryJob: %v", err)
	}
	processed, err := svc.ProcessNextQueuedJob(ctx)
	if !processed || err != nil {
		t.Fatalf("expected manual retry to succeed: processed=%v err=%v", processed, err)
	}
	if qb.DeletedCount() != 1 {
		t.Fatalf("expected torrent deleted once after all files confirmed, got %d", qb.DeletedCount())
	}
	if _, sErr := os.Stat(showDir); !os.IsNotExist(sErr) {
		t.Fatalf("expected local showDir cleaned after full confirmation, stat err=%v", sErr)
	}
}

func TestHistoryFilteringPaginationActiveSummaryAndConcurrency(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}

	// Seed jobs across multiple statuses (including active uploading + queued + completed + failed).
	_, _ = svc.store.CreateJob(ctx, Job{SourceType: SourceQB, InfoHash: "h1", Title: "Movie 1", MediaType: "movie", Status: StatusCompleted, UploadMode: ModeRapid, FileCount: 1, CompletedFiles: 1, TotalBytes: 1000, UploadedBytes: 1000, TargetPath: "/115转存/电影/Movie 1"})
	_, _ = svc.store.CreateJob(ctx, Job{SourceType: SourceStandalone, Title: "Show 2", MediaType: "tv", Status: StatusFailed, FileCount: 2, CompletedFiles: 1, TotalBytes: 2000, UploadedBytes: 1000, ErrorMessage: "network error", TargetPath: "/115转存/剧集/Show 2"})
	_, _ = svc.store.CreateJob(ctx, Job{SourceType: SourceQB, InfoHash: "h3", Title: "Movie 3", MediaType: "movie", Status: StatusQueued, FileCount: 1, TotalBytes: 3000, TargetPath: "/115转存/电影/Movie 3"})
	activeJob, _ := svc.store.CreateJob(ctx, Job{SourceType: SourceQB, InfoHash: "h4", Title: "Movie 4", MediaType: "movie", Status: StatusUploading, UploadMode: ModeMultipart, FileCount: 2, CompletedFiles: 1, TotalBytes: 4000, UploadedBytes: 2000, SpeedBPS: 500, CurrentFile: "part2.mkv", TargetPath: "/115转存/电影/Movie 4"})

	r := chi.NewRouter()
	svc.MountRoutes(r)

	// 1. Query with status=completed & limit/offset
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/upload115/history?status=completed&limit=10&offset=0", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("history status=completed HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Items         []Job         `json:"items"`
		Total         int           `json:"total"`
		Limit         int           `json:"limit"`
		Offset        int           `json:"offset"`
		ActiveSummary ActiveSummary `json:"active_summary"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode history: %v", err)
	}
	if payload.Total != 1 || len(payload.Items) != 1 || payload.Items[0].Title != "Movie 1" {
		t.Fatalf("unexpected filtered history: total=%d items=%+v", payload.Total, payload.Items)
	}
	if payload.ActiveSummary.ActiveCount != 1 || payload.ActiveSummary.QueuedCount != 1 ||
		payload.ActiveSummary.SpeedBPS != 500 || payload.ActiveSummary.ProgressPercent != 50 ||
		len(payload.ActiveSummary.ActiveJobs) != 1 || payload.ActiveSummary.ActiveJobs[0].ID != activeJob.ID {
		t.Fatalf("unexpected active_summary: %+v", payload.ActiveSummary)
	}

	// 2. Limit upper bound protection & pagination offset
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/upload115/history?limit=9999&offset=1", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("history pagination HTTP %d", rec2.Code)
	}
	var payload2 struct {
		Items  []Job `json:"items"`
		Total  int   `json:"total"`
		Limit  int   `json:"limit"`
		Offset int   `json:"offset"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &payload2)
	if payload2.Limit != 200 || payload2.Offset != 1 || payload2.Total != 4 || len(payload2.Items) != 3 {
		t.Fatalf("unexpected pagination response: total=%d limit=%d offset=%d len=%d", payload2.Total, payload2.Limit, payload2.Offset, len(payload2.Items))
	}

	// 3. Invalid status filter returns 400
	recBad := httptest.NewRecorder()
	r.ServeHTTP(recBad, httptest.NewRequest(http.MethodGet, "/api/upload115/history?status=bogus", nil))
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid status filter, got %d", recBad.Code)
	}

	// 4. Concurrency race check across status, history, config, and live progress updates
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				if idx%2 == 0 {
					svc.setLiveProgress(activeJob)
					svc.recordLiveBytes(activeJob.ID, int64(2000+j*100))
				} else {
					rr := httptest.NewRecorder()
					r.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/upload115/status", nil))
					if rr.Code != http.StatusOK {
						t.Errorf("concurrent /status HTTP %d", rr.Code)
					}
					rr2 := httptest.NewRecorder()
					r.ServeHTTP(rr2, httptest.NewRequest(http.MethodGet, "/api/upload115/history?limit=5", nil))
					if rr2.Code != http.StatusOK {
						t.Errorf("concurrent /history HTTP %d", rr2.Code)
					}
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestStandaloneMonitorSettleGuardAndCancelJob(t *testing.T) {
	ctx := context.Background()
	watchDir := t.TempDir()
	mgr := openTestDB(t)

	now := time.Now().UTC()
	// 1. Freshly modified file (unsettled: mtime = now, settle_seconds = 60) -> must skip
	freshFile := filepath.Join(watchDir, "Fresh.Movie.2026.mkv")
	_ = os.WriteFile(freshFile, []byte("fresh-movie-data"), 0o644)

	// 2. Old file WITH .!qB companion -> must skip
	partialFile := filepath.Join(watchDir, "Partial.Movie.2026.mkv")
	_ = os.WriteFile(partialFile, []byte("partial-data"), 0o644)
	_ = os.WriteFile(partialFile+".!qB", []byte("partial-marker"), 0o644)
	oldTime := now.Add(-10 * time.Minute)
	_ = os.Chtimes(partialFile, oldTime, oldTime)

	// 3. Old file covered by an active/downloading qB task -> must skip
	activeQBFile := filepath.Join(watchDir, "ActiveQB.Show.S01E01.mkv")
	_ = os.WriteFile(activeQBFile, []byte("qb-active"), 0o644)
	_ = os.Chtimes(activeQBFile, oldTime, oldTime)

	// 4. Settled standalone file (mtime 10m ago, no .!qB, not in qB) -> must enqueue!
	settledFile := filepath.Join(watchDir, "Settled.Movie.2025.mkv")
	_ = os.WriteFile(settledFile, []byte("settled-movie-content"), 0o644)
	_ = os.Chtimes(settledFile, oldTime, oldTime)

	qb := &fakeQB{
		torrents: []QBTorrent{{
			Hash:        "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			Name:        "ActiveQB.Show.S01E01.mkv",
			State:       "downloading",
			Progress:    0.5,
			SavePath:    watchDir,
			ContentPath: activeQBFile,
			ClientID:    1,
		}},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithQBClient(qb),
		WithNowFunc(func() time.Time { return now }),
	)
	scanStandalone := true
	settle := 60
	if _, err := svc.UpdateConfig(ctx, ConfigUpdateRequest{
		WatchDir:            &watchDir,
		ScanStandaloneFiles: &scanStandalone,
		SettleSeconds:       &settle,
	}); err != nil {
		t.Fatal(err)
	}

	res, err := svc.ScanOnce(ctx)
	if err != nil {
		t.Fatalf("ScanOnce: %v", err)
	}
	if res.EnqueuedStandalone != 1 || res.EnqueuedQB != 0 {
		t.Fatalf("expected exactly 1 settled standalone job enqueued, got %+v", res)
	}

	hist, err := svc.ListHistory(ctx, HistoryFilter{Limit: 10})
	if err != nil || len(hist.Items) != 1 || hist.Items[0].Title != "Settled.Movie.2025.mkv" {
		t.Fatalf("unexpected standalone job: %+v (err=%v)", hist.Items, err)
	}

	// Cancel the queued job via CancelJob -> transitions to skipped.
	cancelled, err := svc.CancelJob(ctx, hist.Items[0].ID)
	if err != nil {
		t.Fatalf("CancelJob: %v", err)
	}
	if cancelled.Status != StatusSkipped {
		t.Fatalf("expected skipped after cancel, got %s", cancelled.Status)
	}
}

func TestScanOnceFailClosedWhenQBListFails(t *testing.T) {
	ctx := context.Background()
	watchDir := t.TempDir()
	mgr := openTestDB(t)

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	settledFile := filepath.Join(watchDir, "Settled.ShouldNotEnqueue.2025.mkv")
	if err := os.WriteFile(settledFile, []byte("standalone-video-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := now.Add(-10 * time.Minute)
	if err := os.Chtimes(settledFile, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	qb := &fakeQB{listErr: errors.New("qbittorrent unreachable")}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithQBClient(qb),
		WithNowFunc(func() time.Time { return now }),
	)
	scanStandalone := true
	settle := 60
	if _, err := svc.UpdateConfig(ctx, ConfigUpdateRequest{
		WatchDir:            &watchDir,
		ScanStandaloneFiles: &scanStandalone,
		SettleSeconds:       &settle,
	}); err != nil {
		t.Fatal(err)
	}

	res, err := svc.ScanOnce(ctx)
	if err != nil {
		t.Fatalf("ScanOnce: %v", err)
	}
	if res.EnqueuedStandalone != 0 || res.EnqueuedQB != 0 {
		t.Fatalf("expected fail-closed (0 enqueued) when qB ListTorrents fails, got %+v", res)
	}
	if !strings.Contains(res.Message, "qbittorrent unreachable") {
		t.Fatalf("expected error message to mention qb error, got %q", res.Message)
	}
	hist, err := svc.ListHistory(ctx, HistoryFilter{Limit: 10})
	if err != nil || len(hist.Items) != 0 {
		t.Fatalf("expected 0 jobs in DB on fail-closed scan, got len=%d err=%v", len(hist.Items), err)
	}
}

func TestHTTPQBClientLoginCompatAndCheckingUP(t *testing.T) {
	// P1-1: checkingUP must NOT be treated as completed even with progress == 1.0.
	if IsQBTorrentCompleted(QBTorrent{State: "checkingUP", Progress: 1.0}) {
		t.Fatal("checkingUP with progress=1.0 must return false")
	}
	for _, st := range []string{"uploading", "stalledUP", "pausedUP", "stoppedUP", "queuedUP", "forcedUP"} {
		if !IsQBTorrentCompleted(QBTorrent{State: st, Progress: 1.0}) {
			t.Fatalf("expected state %q with progress=1.0 to be completed", st)
		}
		if IsQBTorrentCompleted(QBTorrent{State: st, Progress: 0.99}) {
			t.Fatalf("expected state %q with progress=0.99 to be incomplete", st)
		}
	}

	// P0-4: HTTPQBClient login compatibility with HTTP 200 "Ok.", HTTP 204 "", and rejection of HTML pages.
	ctx := context.Background()
	for _, tc := range []struct {
		name        string
		status      int
		contentType string
		body        string
		wantOK      bool
	}{
		{"ok_200", http.StatusOK, "text/plain", "Ok.", true},
		{"no_content_204", http.StatusNoContent, "", "", true},
		{"html_content_type", http.StatusOK, "text/html; charset=utf-8", "<html><body>Login</body></html>", false},
		{"html_body_prefix", http.StatusOK, "text/plain", "<!DOCTYPE html><html></html>", false},
		{"fails_200", http.StatusOK, "text/plain", "Fails.", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/auth/login":
					if tc.contentType != "" {
						w.Header().Set("Content-Type", tc.contentType)
					}
					w.WriteHeader(tc.status)
					if tc.body != "" {
						_, _ = w.Write([]byte(tc.body))
					}
				case "/api/v2/torrents/info":
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`[]`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			qbClient := NewHTTPQBClient(func(context.Context) ([]QBClientConfig, error) {
				return []QBClientConfig{{
					ID:         1,
					ClientType: "qbittorrent",
					BaseURL:    srv.URL,
					Username:   "admin",
					Password:   "secret-pass",
					Enabled:    true,
					IsDefault:  true,
				}}, nil
			}, srv.Client())

			_, err := qbClient.ListTorrents(ctx)
			if tc.wantOK && err != nil {
				t.Fatalf("expected login success, got error: %v", err)
			}
			if !tc.wantOK && err == nil {
				t.Fatal("expected login rejection, got nil error")
			}
		})
	}

	// P0-4: DeleteTorrent must reject empty base_url cleanly.
	emptyURLClient := NewHTTPQBClient(func(context.Context) ([]QBClientConfig, error) {
		return []QBClientConfig{{
			ID:         1,
			ClientType: "qbittorrent",
			BaseURL:    "   ",
			Enabled:    true,
			IsDefault:  true,
		}}, nil
	}, nil)
	if err := emptyURLClient.DeleteTorrent(ctx, nil, "deadbeef", false); err == nil || !strings.Contains(err.Error(), "base_url is empty") {
		t.Fatalf("expected empty base_url error, got %v", err)
	}
}

func TestCancelRunningJobRacePreservesSkippedAndNeverDeletes(t *testing.T) {
	ctx := context.Background()
	testCipher := deterministicTestCipher(t)
	watchDir := t.TempDir()
	movieDir := filepath.Join(watchDir, "CancelRace.2026")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	movieFile := filepath.Join(movieDir, "CancelRace.2026.mkv")
	if err := os.WriteFile(movieFile, []byte("cancel-race-movie-content"), 0o644); err != nil {
		t.Fatal(err)
	}

	enteredInit := make(chan struct{})
	releaseInit := make(chan struct{})
	var enterOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/uploadinfo":
			_ = json.NewEncoder(w).Encode(map[string]any{"user_id": 12345, "userkey": "KEY123", "upload_allowed": true})
		case "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "count": 0, "data": []any{}})
		case "/files/add":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "cid": "990011"})
		case "/4.0/initupload.php":
			enterOnce.Do(func() { close(enteredInit) })
			<-releaseInit
			rawJSON, _ := json.Marshal(map[string]any{
				"status":   2,
				"pickcode": "pk-cancel-race",
				"fileid":   "fid-cancel-race",
			})
			enc, _ := testCipher.EncryptResponseForTest(rawJSON)
			_, _ = w.Write(enc)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	mgr := openTestDB(t)
	qb := &fakeQB{
		torrents: []QBTorrent{{
			Hash:        "cccccccccccccccccccccccccccccccccccccccc",
			Name:        "CancelRace.2026",
			State:       "uploading",
			Progress:    1.0,
			SavePath:    watchDir,
			ContentPath: movieDir,
			ClientID:    1,
		}},
	}
	client := NewNativeClient(NativeClientOptions{
		CookieProvider: func(context.Context) string { return "UID=123;CID=cid;SEID=seid" },
		ProBaseURL:     srv.URL,
		UplbBaseURL:    srv.URL,
		WebBaseURL:     srv.URL,
		OSSEndpoint:    srv.URL,
		OSSPathStyle:   true,
		ECDHFactory:    func() (*ECDHCipher, error) { return testCipher, nil },
	})
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithProtocolClient(client),
		WithQBClient(qb),
	)
	enabled := true
	delay := 0
	if _, err := svc.UpdateConfig(ctx, ConfigUpdateRequest{
		Enabled:            &enabled,
		WatchDir:           &watchDir,
		UploadDelaySeconds: &delay,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ScanOnce(ctx); err != nil {
		t.Fatal(err)
	}
	hist, _ := svc.ListHistory(ctx, HistoryFilter{Limit: 10})
	if len(hist.Items) != 1 {
		t.Fatalf("expected 1 queued job, got %d", len(hist.Items))
	}
	jobID := hist.Items[0].ID

	doneCh := make(chan error, 1)
	go func() {
		_, err := svc.ProcessNextQueuedJob(ctx)
		doneCh <- err
	}()

	<-enteredInit
	cancelled, err := svc.CancelJob(ctx, jobID)
	if err != nil {
		t.Fatalf("CancelJob: %v", err)
	}
	if cancelled.Status != StatusSkipped {
		t.Fatalf("expected skipped immediately from CancelJob, got %s", cancelled.Status)
	}
	close(releaseInit)
	<-doneCh

	gotJob, err := svc.store.GetJob(ctx, jobID)
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	if gotJob.Status != StatusSkipped {
		t.Fatalf("expected final DB status to remain skipped after cancel race, got %s", gotJob.Status)
	}
	if qb.DeletedCount() != 0 {
		t.Fatalf("cancelled job must NEVER delete torrent, got %d", qb.DeletedCount())
	}
	if _, statErr := os.Stat(movieFile); statErr != nil {
		t.Fatalf("cancelled job must NEVER delete local file: %v", statErr)
	}
}

func TestConcurrentScanOnceCreatesSingleJob(t *testing.T) {
	ctx := context.Background()
	watchDir := t.TempDir()
	mgr := openTestDB(t)

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	movieFile := filepath.Join(watchDir, "Concurrent.Movie.2025.mkv")
	if err := os.WriteFile(movieFile, []byte("concurrent-scan-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := now.Add(-5 * time.Minute)
	_ = os.Chtimes(movieFile, oldTime, oldTime)

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithNowFunc(func() time.Time { return now }),
	)
	scanStandalone := true
	settle := 60
	if _, err := svc.UpdateConfig(ctx, ConfigUpdateRequest{
		WatchDir:            &watchDir,
		ScanStandaloneFiles: &scanStandalone,
		SettleSeconds:       &settle,
	}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	var totalEnqueued atomic.Int32
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := svc.ScanOnce(ctx)
			if err != nil {
				t.Errorf("concurrent ScanOnce error: %v", err)
				return
			}
			totalEnqueued.Add(int32(res.EnqueuedStandalone))
		}()
	}
	wg.Wait()

	if totalEnqueued.Load() != 1 {
		t.Fatalf("expected exactly 1 enqueued job across concurrent ScanOnce calls, got %d", totalEnqueued.Load())
	}
	hist, err := svc.ListHistory(ctx, HistoryFilter{Limit: 10})
	if err != nil || len(hist.Items) != 1 {
		t.Fatalf("expected 1 job in DB, got len=%d err=%v", len(hist.Items), err)
	}
}

func TestStandaloneSettleChangedAtWithPreservedOldMtime(t *testing.T) {
	ctx := context.Background()
	watchDir := t.TempDir()
	mgr := openTestDB(t)

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	fp := filepath.Join(watchDir, "RsyncCopy.2025.mkv")
	if err := os.WriteFile(fp, []byte("chunk-1"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Initial mtime is only 30s old (< 60s settle), so scan 1 records initial observation without enqueuing.
	_ = os.Chtimes(fp, now.Add(-30*time.Second), now.Add(-30*time.Second))

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithNowFunc(nowFn),
	)
	scanStandalone := true
	settle := 60
	if _, err := svc.UpdateConfig(ctx, ConfigUpdateRequest{
		WatchDir:            &watchDir,
		ScanStandaloneFiles: &scanStandalone,
		SettleSeconds:       &settle,
	}); err != nil {
		t.Fatal(err)
	}

	// Scan 1: unsettled (age=30s < 60s).
	res1, err := svc.ScanOnce(ctx)
	if err != nil || res1.EnqueuedStandalone != 0 {
		t.Fatalf("scan 1 expected 0 enqueued, got %+v err=%v", res1, err)
	}

	// Grow file size while restoring an old mtime (e.g. rsync -a / cp -p preserving old mtime).
	advance(10 * time.Second)
	if err := os.WriteFile(fp, []byte("chunk-1-and-chunk-2-grown"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldMtime := nowFn().Add(-10 * time.Minute)
	_ = os.Chtimes(fp, oldMtime, oldMtime)

	// Scan 2: detects size growth -> sets changedAt=now, MUST NOT enqueue.
	res2, err := svc.ScanOnce(ctx)
	if err != nil || res2.EnqueuedStandalone != 0 {
		t.Fatalf("scan 2 after size growth expected 0 enqueued, got %+v err=%v", res2, err)
	}

	// Scan 3: 30s after size growth (< 60s settle), MUST STILL NOT enqueue even though mtime is 10m old.
	advance(30 * time.Second)
	res3, err := svc.ScanOnce(ctx)
	if err != nil || res3.EnqueuedStandalone != 0 {
		t.Fatalf("scan 3 (30s after growth < 60s) expected 0 enqueued, got %+v err=%v", res3, err)
	}

	// Scan 4: 60s after size growth (>= 60s settle), MUST enqueue now!
	advance(30 * time.Second)
	res4, err := svc.ScanOnce(ctx)
	if err != nil || res4.EnqueuedStandalone != 1 {
		t.Fatalf("scan 4 (60s after growth) expected 1 enqueued, got %+v err=%v", res4, err)
	}

	// Remove file and rescan -> obsSeen entry must be pruned.
	_ = os.Remove(fp)
	_, _ = svc.ScanOnce(ctx)
	svc.obsMu.Lock()
	obsLen := len(svc.obsSeen)
	svc.obsMu.Unlock()
	if obsLen != 0 {
		t.Fatalf("expected obsSeen pruned to 0 after file removal, got %d", obsLen)
	}
}

func TestStandaloneReenqueueAfterCompletedLocalDeleted(t *testing.T) {
	ctx := context.Background()
	watchDir := t.TempDir()
	mgr := openTestDB(t)

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	fp := filepath.Join(watchDir, "Reusable.Movie.2025.mkv")
	if err := os.WriteFile(fp, []byte("first-copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := now.Add(-10 * time.Minute)
	_ = os.Chtimes(fp, oldTime, oldTime)

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithNowFunc(func() time.Time { return now }),
	)
	scanStandalone := true
	settle := 60
	if _, err := svc.UpdateConfig(ctx, ConfigUpdateRequest{
		WatchDir:            &watchDir,
		ScanStandaloneFiles: &scanStandalone,
		SettleSeconds:       &settle,
	}); err != nil {
		t.Fatal(err)
	}

	// First scan enqueues job #1.
	res1, err := svc.ScanOnce(ctx)
	if err != nil || res1.EnqueuedStandalone != 1 {
		t.Fatalf("expected first enqueue, got %+v err=%v", res1, err)
	}
	hist, _ := svc.ListHistory(ctx, HistoryFilter{Limit: 10})
	j1 := hist.Items[0]

	// Mark job #1 completed WITHOUT local_deleted -> must still deduplicate!
	j1.Status = StatusCompleted
	j1.LocalDeleted = false
	if err := svc.store.UpdateJob(ctx, &j1); err != nil {
		t.Fatal(err)
	}
	res2, err := svc.ScanOnce(ctx)
	if err != nil || res2.EnqueuedStandalone != 0 {
		t.Fatalf("expected dedup when completed && !local_deleted, got %+v err=%v", res2, err)
	}

	// Mark job #1 completed WITH local_deleted=true -> new file at same path MUST enqueue job #2!
	j1.LocalDeleted = true
	if err := svc.store.UpdateJob(ctx, &j1); err != nil {
		t.Fatal(err)
	}
	res3, err := svc.ScanOnce(ctx)
	if err != nil || res3.EnqueuedStandalone != 1 {
		t.Fatalf("expected re-enqueue when standalone completed && local_deleted, got %+v err=%v", res3, err)
	}
	hist2, _ := svc.ListHistory(ctx, HistoryFilter{Limit: 10})
	if len(hist2.Items) != 2 {
		t.Fatalf("expected 2 jobs in history after re-enqueue, got %d", len(hist2.Items))
	}
}

func TestConfigValidationOptionOrderAndUploadGuards(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)

	// P2-4: WithCookieProvider passed before WithNowFunc must still inherit final nowFn.
	fixedNow := time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithCookieProvider(func(context.Context) string { return "UID=1;CID=2;SEID=3" }),
		WithNowFunc(func() time.Time { return fixedNow }),
	)
	if nc, ok := svc.proto.(*NativeClient); !ok || !nc.nowFn().Equal(fixedNow) {
		t.Fatalf("expected NativeClient to inherit final WithNowFunc, got proto=%T", svc.proto)
	}

	// P2-3: UpdateConfig rejects root variants, relative paths, and non-numeric CIDs.
	for _, badDir := range []string{"", "/", "///", "/.", "relative/dir"} {
		d := badDir
		if _, err := svc.UpdateConfig(ctx, ConfigUpdateRequest{WatchDir: &d}); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("expected ErrInvalidArgument for watch_dir %q, got %v", badDir, err)
		}
	}
	for _, badCID := range []string{"", "abc123", "123 456", "-100"} {
		c := badCID
		if _, err := svc.UpdateConfig(ctx, ConfigUpdateRequest{MovieTargetCID: &c}); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("expected ErrInvalidArgument for movie_target_cid %q, got %v", badCID, err)
		}
		if _, err := svc.UpdateConfig(ctx, ConfigUpdateRequest{TVTargetCID: &c}); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("expected ErrInvalidArgument for tv_target_cid %q, got %v", badCID, err)
		}
	}

	// P2-2: normalize115FileID treats "0" as empty string; parse115CallbackResponse rejects "0" without pick_code.
	if _, err := parse115CallbackResponse([]byte(`{"state":true,"data":{"file_id":"0","pick_code":""}}`), &OSSToken{}); err == nil {
		t.Fatal("expected parse115CallbackResponse to reject file_id='0' with empty pick_code")
	}
	if res, err := parse115CallbackResponse([]byte(`{"state":true,"data":{"file_id":0,"pick_code":"pk-valid"}}`), &OSSToken{}); err != nil || res.FileID != "" || res.PickCode != "pk-valid" {
		t.Fatalf("expected file_id=0 normalized to empty string with valid pick_code, got res=%+v err=%v", res, err)
	}
}

func TestTokenBucketSetLimitIdempotentAndDynamic(t *testing.T) {
	ctx := context.Background()

	// 1. Deterministic clock: same rate call must not reset tokens or last timestamp.
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	tb := NewTokenBucketWithClock(100, nowFn)
	if err := tb.Wait(ctx, 80*1024); err != nil {
		t.Fatalf("initial Wait: %v", err)
	}
	tb.mu.Lock()
	tokensBefore := tb.tokens
	lastBefore := tb.last
	tb.mu.Unlock()
	if tokensBefore != 20*1024 {
		t.Fatalf("expected 20 KiB remaining tokens, got %v", tokensBefore)
	}

	advance(250 * time.Millisecond)
	for i := 0; i < 5; i++ {
		tb.SetLimitKBPS(100)
	}
	tb.mu.Lock()
	rateAfter := tb.rateBPS
	tokensAfter := tb.tokens
	lastAfter := tb.last
	tb.mu.Unlock()
	if rateAfter != 100*1024 {
		t.Fatalf("expected rateBPS=%v, got %v", float64(100*1024), rateAfter)
	}
	if tokensAfter != tokensBefore || !lastAfter.Equal(lastBefore) {
		t.Fatalf("idempotent SetLimitKBPS(100) mutated bucket: tokens %v->%v, last %v->%v",
			tokensBefore, tokensAfter, lastBefore, lastAfter)
	}

	// 2. Real-clock verification: draining burst then repeating SetLimitKBPS(same) must still throttle Wait.
	tbReal := NewTokenBucket(100)
	if err := tbReal.Wait(ctx, 100*1024); err != nil {
		t.Fatalf("drain burst: %v", err)
	}
	for i := 0; i < 3; i++ {
		tbReal.SetLimitKBPS(100)
	}
	start := time.Now()
	if err := tbReal.Wait(ctx, 30*1024); err != nil {
		t.Fatalf("throttled Wait after idempotent SetLimitKBPS: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 150*time.Millisecond {
		t.Fatalf("expected >=150ms throttling after idempotent SetLimitKBPS(100), got %v", elapsed)
	}

	// 3. Dynamic transitions: high->low, low->high, limited->unlimited, unlimited->limited.
	tbDyn := NewTokenBucketWithClock(1000, nowFn)
	assertRate := func(wantKBPS int64) {
		t.Helper()
		tbDyn.mu.Lock()
		got := tbDyn.rateBPS
		tbDyn.mu.Unlock()
		want := float64(wantKBPS) * 1024.0
		if got != want {
			t.Fatalf("rateBPS mismatch: got %v want %v", got, want)
		}
	}
	assertRate(1000)
	tbDyn.SetLimitKBPS(200) // high -> low
	assertRate(200)
	tbDyn.SetLimitKBPS(2048) // low -> high
	assertRate(2048)
	tbDyn.SetLimitKBPS(0) // limited -> unlimited
	assertRate(0)
	tbDyn.SetLimitKBPS(-50) // negative also treated as 0 (idempotent)
	assertRate(0)
	if err := tbDyn.Wait(ctx, 1024*1024); err != nil {
		t.Fatalf("unlimited Wait after SetLimitKBPS(0): %v", err)
	}
	tbDyn.SetLimitKBPS(512) // unlimited -> limited
	assertRate(512)
}

func TestWorkerLoopHotSyncsSpeedLimitFromSQLite(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)

	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		svc.Stop()
	}()
	svc.Start(runCtx)

	waitForRate := func(wantKBPS int64) {
		t.Helper()
		wantBPS := float64(wantKBPS) * 1024.0
		deadline := time.Now().Add(3 * time.Second)
		for {
			svc.limiter.mu.Lock()
			got := svc.limiter.rateBPS
			svc.limiter.mu.Unlock()
			if got == wantBPS {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("limiter did not sync to %d KB/s (%v B/s) within 3s; last rateBPS=%v", wantKBPS, wantBPS, got)
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	updateSQLiteLimit := func(kbps int64) {
		t.Helper()
		if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
			`UPDATE upload115_config SET speed_limit_kbps = ? WHERE id = 1`, kbps,
		); err != nil {
			t.Fatalf("update upload115_config speed_limit_kbps=%d: %v", kbps, err)
		}
	}

	// External writer sets a speed limit directly in SQLite (simulating yield daemon).
	updateSQLiteLimit(512)
	waitForRate(512)

	// External writer lowers the limit (high -> low).
	updateSQLiteLimit(128)
	waitForRate(128)

	// External writer removes the limit (back to unlimited).
	updateSQLiteLimit(0)
	waitForRate(0)
}

func TestUnifiedRoutingInheritanceAndCustomOverride(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)

	var mu sync.Mutex
	uMovieCID, uMovieName := "1001001001", "/115转存/电影"
	uTVCID, uTVName := "2002002002", "/115转存/剧集"

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithUnifiedRoutingProvider(func(_ context.Context) (string, string, string, string, bool) {
			mu.Lock()
			defer mu.Unlock()
			return uMovieCID, uMovieName, uTVCID, uTVName, true
		}),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	// 1. Initial SyncInheritedTargetCIDs updates default config CIDs.
	if err := svc.SyncInheritedTargetCIDs(ctx, "1001001001", "2002002002"); err != nil {
		t.Fatalf("SyncInheritedTargetCIDs: %v", err)
	}
	view, err := svc.GetConfig(ctx)
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	if view.MovieTargetCID != "1001001001" || view.TVTargetCID != "2002002002" {
		t.Fatalf("expected synced CIDs 1001001001/2002002002, got %s/%s", view.MovieTargetCID, view.TVTargetCID)
	}
	if !view.InheritsUnifiedDirs || view.UnifiedMovieDirName != "/115转存/电影" || view.UnifiedTVDirName != "/115转存/剧集" {
		t.Fatalf("expected inherits_unified_dirs=true with dir names, got %+v", view)
	}

	// 2. Subsequent unified routing update automatically propagates when inheriting.
	mu.Lock()
	uMovieCID, uTVCID = "3003003003", "4004004004"
	mu.Unlock()
	if err := svc.SyncInheritedTargetCIDs(ctx, "3003003003", "4004004004"); err != nil {
		t.Fatalf("second SyncInheritedTargetCIDs: %v", err)
	}
	view, err = svc.GetConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if view.MovieTargetCID != "3003003003" || view.TVTargetCID != "4004004004" || !view.InheritsUnifiedDirs {
		t.Fatalf("expected propagated CIDs 3003003003/4004004004, got %+v", view)
	}

	// 3. Explicit custom override is preserved and NOT overwritten by subsequent unified routing sync.
	useUnifiedFalse := false
	customMovie := "999000111"
	customTV := "999000222"
	view, err = svc.UpdateConfig(ctx, ConfigUpdateRequest{
		UseUnifiedDirs: &useUnifiedFalse,
		MovieTargetCID: &customMovie,
		TVTargetCID:    &customTV,
	})
	if err != nil {
		t.Fatalf("UpdateConfig custom override: %v", err)
	}
	if view.MovieTargetCID != customMovie || view.TVTargetCID != customTV || view.InheritsUnifiedDirs {
		t.Fatalf("expected custom CIDs with inherits_unified_dirs=false, got %+v", view)
	}

	mu.Lock()
	uMovieCID, uTVCID = "5005005005", "6006006006"
	mu.Unlock()
	if err := svc.SyncInheritedTargetCIDs(ctx, "5005005005", "6006006006"); err != nil {
		t.Fatalf("SyncInheritedTargetCIDs with custom override: %v", err)
	}
	view, err = svc.GetConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if view.MovieTargetCID != customMovie || view.TVTargetCID != customTV {
		t.Fatalf("SyncInheritedTargetCIDs must NOT overwrite custom CIDs; got %s/%s", view.MovieTargetCID, view.TVTargetCID)
	}

	// 4. Passing use_unified_dirs=true via HTTP PUT /api/upload115/config auto-fills unified CIDs without manually typing CIDs.
	r := chi.NewRouter()
	svc.MountRoutes(r)
	req := httptest.NewRequest(http.MethodPut, "/api/upload115/config", strings.NewReader(`{"use_unified_dirs":true,"enabled":false}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/upload115/config use_unified_dirs=true: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Status string     `json:"status"`
		Data   ConfigView `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Data.MovieTargetCID != "5005005005" || resp.Data.TVTargetCID != "6006006006" || !resp.Data.InheritsUnifiedDirs {
		t.Fatalf("expected auto-filled unified CIDs 5005005005/6006006006, got %+v", resp.Data)
	}
}

