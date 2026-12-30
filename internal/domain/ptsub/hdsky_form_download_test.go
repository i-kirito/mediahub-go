package ptsub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestParseNexusPHPHDSkyFormDownload(t *testing.T) {
	site := PTSite{
		ID:          7,
		Name:        "HDSky",
		Domain:      "hdsky.me",
		SiteURL:     "https://hdsky.me",
		AdapterType: AdapterNexusPHP,
	}

	rawHTML := `<html><body>
<table class="torrents">
  <tr><th>Type</th><th>Name</th><th>Time</th><th>Size</th><th>Seeders</th><th>Leechers</th></tr>
  <tr>
    <td>Movie</td>
    <td>
      <table class="torrentname"><tr>
        <td class="embedded">
          <a title="Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.HEVC-HDSky" href="details.php?id=635588&amp;hit=1"><b>Dune.Part.Two...</b></a>
          <img class="pro_free2up" alt="2X Free" />
          <br/>沙丘2 蓝光原盘
        </td>
        <td class="embedded">
          <form action="bookmark.php?id=635588" method="POST"><button type="submit">Bookmark</button></form>
          <form action="https://hdsky.me/download.php?id=635588&amp;t=1798627956&amp;sign=HDSKY_SIGN_AAA111" method="POST"><input type="submit" value="Download" /></form>
        </td>
      </tr></table>
    </td>
    <td>1h</td>
    <td>64.20<br/>GB</td>
    <td>128</td>
    <td>9</td>
  </tr>
  <tr>
    <td>Movie</td>
    <td>
      <a href="details.php?id=635589">Interstellar.2014.2160p.BluRay.x265-HDSky</a>
      <img class="pro_free" alt="Free" />
      <br/>星际穿越
      <FORM METHOD='post' ACTION='download.php?id=635589&amp;t=1798627957&amp;sign=HDSKY_SIGN_BBB222'><button>DL</button></FORM>
    </td>
    <td>2h</td>
    <td>32.5 GB</td>
    <td>88</td>
    <td>4</td>
  </tr>
  <tr>
    <td>Movie</td>
    <td>
      <a href="details.php">Inception.2010.1080p.BluRay.x264-HDSky</a>
      <Form method='PoSt' action='/download.php?id=635590&amp;t=1798627958&amp;sign=HDSKY_SIGN_CCC333'><button>DL</button></Form>
    </td>
    <td>3h</td>
    <td>18.0 GB</td>
    <td>42</td>
    <td>2</td>
  </tr>
  <tr>
    <td>Movie</td>
    <td>
      <a href="details.php?id=635591">Priority.Anchor.Wins.2024.1080p</a>
      <a href="download.php?id=635591">DL</a>
      <form action="https://hdsky.me/download.php?id=635591&amp;sign=IGNORED_FORM" method="POST"></form>
    </td>
    <td>4h</td>
    <td>12.0 GB</td>
    <td>20</td>
    <td>1</td>
  </tr>
  <tr>
    <td>Movie</td>
    <td>
      <a href="details.php?id=635592">Priority.Magnet.Wins.2024.1080p</a>
      <a href="magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa">Magnet</a>
      <form action="https://hdsky.me/download.php?id=635592&amp;sign=IGNORED_FORM" method="POST"></form>
    </td>
    <td>5h</td>
    <td>10.0 GB</td>
    <td>15</td>
    <td>1</td>
  </tr>
  <tr>
    <td>Movie</td>
    <td>
      <a href="details.php?id=635593">Form.Default.GET.2024.1080p</a>
      <form action="download.php?id=635593&amp;t=1798627959"></form>
    </td>
    <td>6h</td>
    <td>9.5 GB</td>
    <td>10</td>
    <td>0</td>
  </tr>
</table>
</body></html>`

	cands, err := ParseNexusPHPTorrentsHTML([]byte(rawHTML), site)
	if err != nil {
		t.Fatalf("ParseNexusPHPTorrentsHTML: %v", err)
	}
	if len(cands) != 6 {
		t.Fatalf("expected 6 candidates, got %d", len(cands))
	}

	// Row 1: exact production HDSky POST form (absolute URL + &amp; unescaping + non-download form ignored).
	wantURL0 := "https://hdsky.me/download.php?id=635588&t=1798627956&sign=HDSKY_SIGN_AAA111"
	if cands[0].DownloadURL != wantURL0 {
		t.Fatalf("row[0] DownloadURL = %q, want %q", cands[0].DownloadURL, wantURL0)
	}
	if cands[0].DownloadMethod != http.MethodPost {
		t.Fatalf("row[0] DownloadMethod = %q, want POST", cands[0].DownloadMethod)
	}
	if cands[0].TorrentID != "635588" || cands[0].GUID != "nexusphp:hdsky.me:635588" {
		t.Fatalf("row[0] unexpected id/guid: id=%q guid=%q", cands[0].TorrentID, cands[0].GUID)
	}
	sanitized0 := cands[0].SanitizedForAPI()
	if strings.Contains(sanitized0.DownloadURL, "HDSKY_SIGN_AAA111") {
		t.Fatalf("SanitizedForAPI leaked sign in DownloadURL: %q", sanitized0.DownloadURL)
	}
	if sanitized0.DownloadMethod != http.MethodPost {
		t.Fatalf("SanitizedForAPI dropped DownloadMethod: %q", sanitized0.DownloadMethod)
	}

	// Row 2: reversed attribute order, uppercase tag/attrs, single quotes, relative URL.
	wantURL1 := "https://hdsky.me/download.php?id=635589&t=1798627957&sign=HDSKY_SIGN_BBB222"
	if cands[1].DownloadURL != wantURL1 || cands[1].DownloadMethod != http.MethodPost {
		t.Fatalf("row[1] got url=%q method=%q, want url=%q method=POST", cands[1].DownloadURL, cands[1].DownloadMethod, wantURL1)
	}

	// Row 3: leading-slash relative URL, mixed-case method, torrentID extracted from form action.
	wantURL2 := "https://hdsky.me/download.php?id=635590&t=1798627958&sign=HDSKY_SIGN_CCC333"
	if cands[2].DownloadURL != wantURL2 || cands[2].DownloadMethod != http.MethodPost {
		t.Fatalf("row[2] got url=%q method=%q, want url=%q method=POST", cands[2].DownloadURL, cands[2].DownloadMethod, wantURL2)
	}
	if cands[2].TorrentID != "635590" || cands[2].GUID != "nexusphp:hdsky.me:635590" {
		t.Fatalf("row[2] expected torrentID/GUID extracted from form action, got id=%q guid=%q", cands[2].TorrentID, cands[2].GUID)
	}

	// Row 4: <a href="download.php"> takes priority over <form> and keeps GET (empty DownloadMethod).
	wantURL3 := "https://hdsky.me/download.php?id=635591"
	if cands[3].DownloadURL != wantURL3 || cands[3].DownloadMethod != "" {
		t.Fatalf("row[3] anchor priority broken: url=%q method=%q", cands[3].DownloadURL, cands[3].DownloadMethod)
	}

	// Row 5: magnet: link takes priority over <form>.
	if cands[4].MagnetURL != "magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" || cands[4].DownloadURL != "" || cands[4].DownloadMethod != "" {
		t.Fatalf("row[4] magnet priority broken: magnet=%q url=%q method=%q", cands[4].MagnetURL, cands[4].DownloadURL, cands[4].DownloadMethod)
	}

	// Row 6: <form> without POST keeps empty DownloadMethod (standard GET).
	wantURL5 := "https://hdsky.me/download.php?id=635593&t=1798627959"
	if cands[5].DownloadURL != wantURL5 || cands[5].DownloadMethod != "" {
		t.Fatalf("row[5] form GET fallback broken: url=%q method=%q", cands[5].DownloadURL, cands[5].DownloadMethod)
	}
}

func TestHDSkyEndToEndPOSTDownloadAndValidation(t *testing.T) {
	ctx := context.Background()
	mgr, _ := openTestDB(t)

	const (
		secretSign   = "HDSKY_LIVE_SIGN_9f8e7d6c5b4a"
		secretCookie = "c_secure_uid=12345; c_secure_pass=HDSKY_COOKIE_SECRET_VALUE"
		customUA     = "MediaHub-HDSky-TestUA/1.0"
	)
	validTorrent := sampleBencodeTorrent("Dune.Part.Two.2024.2160p.HDSky.mkv")
	wantHash := ExtractTorrentInfoHash(validTorrent)

	var (
		dlMode          atomic.Value
		gotMethod       string
		gotContentLen   int64
		gotBodyLen      int
		gotCookie       string
		gotUA           string
		gotReferer      string
		gotQuerySign    string
		gotQueryID      string
		hdskyServerURL  string
	)
	dlMode.Store("torrent")

	hdskySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/torrents.php":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprintf(w, `<html><body>
<table class="torrents">
  <tr><th>Type</th><th>Name</th><th>Time</th><th>Size</th><th>Seeders</th><th>Leechers</th></tr>
  <tr>
    <td>Movie</td>
    <td>
      <table class="torrentname"><tr>
        <td><a title="Dune.Part.Two.2024.2160p.UHD.BluRay.HDSky" href="details.php?id=635588&amp;hit=1"><b>Dune</b></a></td>
        <td><form action="%s/download.php?id=635588&amp;t=1798627956&amp;sign=%s" method="POST"><input type="submit" /></form></td>
      </tr></table>
    </td>
    <td>1h</td>
    <td>64.20 GB</td>
    <td>120</td>
    <td>5</td>
  </tr>
</table></body></html>`, hdskyServerURL, secretSign)
		case "/download.php":
			bodyBytes, _ := io.ReadAll(r.Body)
			gotMethod = r.Method
			gotContentLen = r.ContentLength
			gotBodyLen = len(bodyBytes)
			gotCookie = r.Header.Get("Cookie")
			gotUA = r.Header.Get("User-Agent")
			gotReferer = r.Header.Get("Referer")
			gotQuerySign = r.URL.Query().Get("sign")
			gotQueryID = r.URL.Query().Get("id")

			switch dlMode.Load().(string) {
			case "html_login":
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write([]byte(`<!DOCTYPE html><html><body><form action="takelogin.php"><input name="password"/></form></body></html>`))
			case "html_error":
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write([]byte(`<html><body><h1>Invalid signature</h1></body></html>`))
			case "invalid_bencode":
				w.Header().Set("Content-Type", "application/octet-stream")
				_, _ = w.Write([]byte("denied: invalid signature"))
			default:
				if r.Method != http.MethodPost {
					w.Header().Set("Content-Type", "text/html; charset=utf-8")
					w.WriteHeader(http.StatusMethodNotAllowed)
					_, _ = w.Write([]byte(`<html><body>POST required</body></html>`))
					return
				}
				w.Header().Set("Content-Type", "application/x-bittorrent")
				_, _ = w.Write(validTorrent)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer hdskySrv.Close()
	hdskyServerURL = hdskySrv.URL

	var qbUploads atomic.Int32
	qbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/add":
			qbUploads.Add(1)
			_, _ = w.Write([]byte("Ok."))
		default:
			http.NotFound(w, r)
		}
	}))
	defer qbSrv.Close()

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-hdsky-0123456789abcdef")),
		WithHTTPClient(hdskySrv.Client()),
		WithQBHTTPClient(qbSrv.Client()),
		WithDownloadClientProvider(&staticClientsProvider{
			clients: []DownloadClientInfo{{ID: 1, Name: "qB", ClientType: "qbittorrent", BaseURL: qbSrv.URL, Username: "admin", Password: "pw", Enabled: true}},
		}),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	createdSite, err := svc.CreateSite(ctx, PTSiteUpsertRequest{
		Name:        "HDSky",
		Domain:      "hdsky.me",
		SiteURL:     hdskySrv.URL,
		AdapterType: AdapterNexusPHP,
		Cookie:      secretCookie,
		UserAgent:   customUA,
	})
	if err != nil {
		t.Fatalf("CreateSite: %v", err)
	}

	// 1. Search returns sanitized candidate with masked sign and DownloadMethod=POST.
	searchRes, err := svc.Search(ctx, SearchRequest{Keyword: "Dune", SiteIDs: []int64{createdSite.ID}})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(searchRes.Candidates) != 1 {
		t.Fatalf("expected 1 search candidate, got %d (statuses=%+v)", len(searchRes.Candidates), searchRes.SiteStatuses)
	}
	cand := searchRes.Candidates[0]
	if cand.DownloadMethod != http.MethodPost {
		t.Fatalf("expected search candidate DownloadMethod=POST, got %q", cand.DownloadMethod)
	}
	if strings.Contains(cand.DownloadURL, secretSign) {
		t.Fatalf("Search response leaked sign secret in download_url: %q", cand.DownloadURL)
	}

	// 2. Push using sanitized Search candidate WITHOUT passing DownloadMethod explicitly
	//    verifies server-side dlCache restores both raw signed URL and POST method.
	dryFalse := false
	pushRes, err := svc.PushCandidate(ctx, PushRequest{
		SiteID:      cand.SiteID,
		TorrentID:   cand.TorrentID,
		Title:       cand.Title,
		DownloadURL: cand.DownloadURL, // masked sign=****
		GUID:        cand.GUID,
		SizeBytes:   cand.SizeBytes,
		DryRun:      &dryFalse,
	})
	if err != nil {
		t.Fatalf("PushCandidate: %v", err)
	}
	if pushRes.Status != StatusPushed || pushRes.UploadMode != "torrent_file" || pushRes.InfoHash != wantHash {
		t.Fatalf("unexpected PushResult: %+v (want status=%s hash=%s)", pushRes, StatusPushed, wantHash)
	}
	if qbUploads.Load() != 1 {
		t.Fatalf("expected 1 qBittorrent upload, got %d", qbUploads.Load())
	}
	if gotMethod != http.MethodPost {
		t.Fatalf("expected HTTP POST to download.php, got %q", gotMethod)
	}
	if gotContentLen != 0 || gotBodyLen != 0 {
		t.Fatalf("expected empty POST body with Content-Length: 0, got contentLength=%d bodyLen=%d", gotContentLen, gotBodyLen)
	}
	if gotCookie != secretCookie {
		t.Fatalf("expected Cookie header %q, got %q", secretCookie, gotCookie)
	}
	if gotUA != customUA {
		t.Fatalf("expected User-Agent %q, got %q", customUA, gotUA)
	}
	if gotReferer != hdskySrv.URL+"/torrents.php" {
		t.Fatalf("expected Referer %q, got %q", hdskySrv.URL+"/torrents.php", gotReferer)
	}
	if gotQueryID != "635588" || gotQuerySign != secretSign {
		t.Fatalf("expected unmasked id/sign query params on POST download, got id=%q sign=%q", gotQueryID, gotQuerySign)
	}

	// 3. Reject HTML login page, HTML error page, and non-bencode payloads starting with 'd'.
	site := PTSite{
		ID:          createdSite.ID,
		Name:        "HDSky",
		Domain:      "hdsky.me",
		SiteURL:     hdskySrv.URL,
		AdapterType: AdapterNexusPHP,
		Cookie:      secretCookie,
		UserAgent:   customUA,
	}
	dlURL := fmt.Sprintf("%s/download.php?id=635588&t=1798627956&sign=%s", hdskySrv.URL, secretSign)

	dlMode.Store("html_login")
	if _, _, err := svc.FetchTorrentFileWithMethod(ctx, site, dlURL, http.MethodPost); !errors.Is(err, ErrSiteAuthRequired) {
		t.Fatalf("expected ErrSiteAuthRequired on HTML login response, got %v", err)
	}

	dlMode.Store("html_error")
	if _, _, err := svc.FetchTorrentFileWithMethod(ctx, site, dlURL, http.MethodPost); !errors.Is(err, ErrSiteAuthRequired) {
		t.Fatalf("expected ErrSiteAuthRequired on HTML error page, got %v", err)
	}

	dlMode.Store("invalid_bencode")
	if _, _, err := svc.FetchTorrentFileWithMethod(ctx, site, dlURL, http.MethodPost); err == nil {
		t.Fatal("expected error when response starts with 'd' ('denied: ...') but is not valid bencoded torrent")
	}

	// 4. Verify configured proxy is honored for POST download when site.ProxyEnabled is true.
	var proxyHit atomic.Bool
	var proxySawMethod string
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHit.Store(true)
		proxySawMethod = r.Method
		w.Header().Set("Content-Type", "application/x-bittorrent")
		_, _ = w.Write(validTorrent)
	}))
	defer proxySrv.Close()

	proxySvc := NewService(WithProxyURL(proxySrv.URL))
	proxySite := PTSite{
		ID:           99,
		Name:         "HDSkyProxy",
		Domain:       "hdsky.test",
		SiteURL:      "http://hdsky.test",
		AdapterType:  AdapterNexusPHP,
		Cookie:       secretCookie,
		UserAgent:    customUA,
		ProxyEnabled: true,
	}
	rawBytes, parsedHash, err := proxySvc.FetchTorrentFileWithMethod(ctx, proxySite, "http://hdsky.test/download.php?id=1&sign=PROXY_SIGN_123", http.MethodPost)
	if err != nil {
		t.Fatalf("proxied POST FetchTorrentFileWithMethod failed: %v", err)
	}
	if !proxyHit.Load() || proxySawMethod != http.MethodPost {
		t.Fatalf("expected proxied POST request, hit=%v method=%q", proxyHit.Load(), proxySawMethod)
	}
	if len(rawBytes) == 0 || parsedHash != wantHash {
		t.Fatalf("unexpected proxied torrent result: len=%d hash=%q", len(rawBytes), parsedHash)
	}
}

func TestNexusPHPStandardAnchorGETRegression(t *testing.T) {
	ctx := context.Background()
	mgr, _ := openTestDB(t)

	validTorrent := sampleBencodeTorrent("Standard.NexusPHP.GET.2024.1080p.mkv")
	wantHash := ExtractTorrentInfoHash(validTorrent)

	var gotMethod, gotReferer, gotCookie string
	nexusSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/torrents.php":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><body>
<table class="torrents">
  <tr><th>Type</th><th>Name</th><th>Time</th><th>Size</th><th>Seeders</th><th>Leechers</th></tr>
  <tr>
    <td>Movie</td>
    <td>
      <table class="torrentname"><tr>
        <td><a title="Standard.NexusPHP.GET.2024.1080p" href="details.php?id=45678&amp;hit=1"><b>Standard</b></a></td>
        <td><a href="download.php?id=45678">DL</a></td>
      </tr></table>
    </td>
    <td>1h</td>
    <td>12.5 GB</td>
    <td>60</td>
    <td>2</td>
  </tr>
</table></body></html>`))
		case "/download.php":
			gotMethod = r.Method
			gotReferer = r.Header.Get("Referer")
			gotCookie = r.Header.Get("Cookie")
			if r.Method != http.MethodGet {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "application/x-bittorrent")
			_, _ = w.Write(validTorrent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer nexusSrv.Close()

	qbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("Ok."))
	}))
	defer qbSrv.Close()

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-nexus-get-0123456789abcd")),
		WithHTTPClient(nexusSrv.Client()),
		WithQBHTTPClient(qbSrv.Client()),
		WithDownloadClientProvider(&staticClientsProvider{
			clients: []DownloadClientInfo{{ID: 1, Name: "qB", ClientType: "qbittorrent", BaseURL: qbSrv.URL, Username: "admin", Password: "pw", Enabled: true}},
		}),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	createdSite, err := svc.CreateSite(ctx, PTSiteUpsertRequest{
		Name:        "StandardNexus",
		Domain:      "standard.example",
		SiteURL:     nexusSrv.URL,
		AdapterType: AdapterNexusPHP,
		Cookie:      "uid=99; pass=standard_cookie_secret",
	})
	if err != nil {
		t.Fatalf("CreateSite: %v", err)
	}

	searchRes, err := svc.Search(ctx, SearchRequest{Keyword: "Standard", SiteIDs: []int64{createdSite.ID}})
	if err != nil || len(searchRes.Candidates) != 1 {
		t.Fatalf("Search failed: res=%+v err=%v", searchRes, err)
	}
	cand := searchRes.Candidates[0]
	if cand.DownloadMethod != "" {
		t.Fatalf("standard anchor candidate must keep empty DownloadMethod, got %q", cand.DownloadMethod)
	}
	rawJSON, err := json.Marshal(cand)
	if err != nil {
		t.Fatalf("json.Marshal candidate: %v", err)
	}
	if strings.Contains(string(rawJSON), `"download_method"`) {
		t.Fatalf("standard GET candidate JSON must omit download_method, got %s", string(rawJSON))
	}

	dryFalse := false
	pushRes, err := svc.PushCandidate(ctx, PushRequest{
		SiteID:      cand.SiteID,
		TorrentID:   cand.TorrentID,
		Title:       cand.Title,
		DownloadURL: cand.DownloadURL,
		GUID:        cand.GUID,
		SizeBytes:   cand.SizeBytes,
		DryRun:      &dryFalse,
	})
	if err != nil || pushRes.Status != StatusPushed || pushRes.InfoHash != wantHash {
		t.Fatalf("standard GET push failed: res=%+v err=%v", pushRes, err)
	}
	if gotMethod != http.MethodGet {
		t.Fatalf("expected standard site download method GET, got %q", gotMethod)
	}
	if gotReferer != "" {
		t.Fatalf("standard GET behavior must remain unchanged (no Referer added), got %q", gotReferer)
	}
	if gotCookie != "uid=99; pass=standard_cookie_secret" {
		t.Fatalf("expected Cookie forwarded on GET, got %q", gotCookie)
	}
}

func TestPTDownloadSecretRedactionInErrors(t *testing.T) {
	ctx := context.Background()

	const (
		signSecret    = "SIGN_SECRET_NEVER_LEAK_111"
		passkeySecret = "PASSKEY_SECRET_NEVER_LEAK_222"
		rsskeySecret  = "RSSKEY_SECRET_NEVER_LEAK_333"
		parSecret     = "PAR_SECRET_NEVER_LEAK_444"
		cookieSecret  = "COOKIE_SECRET_NEVER_LEAK_555"
		redirSign     = "REDIRECT_SIGN_NEVER_LEAK_666"
	)

	// 1. Network error on POST download (closed server) MUST NOT expose sign=, passkey=, rsskey=, par=, or cookie.
	deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := deadSrv.URL
	deadSrv.Close()

	svc := NewService()
	site := PTSite{
		ID:          11,
		Name:        "HDSky",
		Domain:      "hdsky.me",
		SiteURL:     deadURL,
		AdapterType: AdapterNexusPHP,
		Cookie:      "c_secure_uid=7; c_secure_pass=" + cookieSecret,
		RSSURL:      deadURL + "/torrentrss.php?rsskey=" + rsskeySecret + "&passkey=" + passkeySecret,
	}
	secretURL := fmt.Sprintf("%s/download.php?id=635588&t=1798627956&sign=%s&passkey=%s&rsskey=%s&par=%s",
		deadURL, signSecret, passkeySecret, rsskeySecret, parSecret)

	_, _, err := svc.FetchTorrentFileWithMethod(ctx, site, secretURL, http.MethodPost)
	if err == nil {
		t.Fatal("expected network error against closed server")
	}
	errMsg := err.Error()
	for _, secret := range []string{signSecret, passkeySecret, rsskeySecret, parSecret, cookieSecret} {
		if strings.Contains(errMsg, secret) {
			t.Fatalf("FetchTorrentFileWithMethod error leaked secret %q: %q", secret, errMsg)
		}
	}
	if strings.Contains(errMsg, "sign=") || strings.Contains(errMsg, "passkey=") || strings.Contains(errMsg, "rsskey=") || strings.Contains(errMsg, "par=") {
		t.Fatalf("FetchTorrentFileWithMethod error should omit URL query string, got %q", errMsg)
	}

	// 2. Redirect to a bad-scheme URL carrying brand-new sign/par/passkey/rsskey MUST NOT leak them either.
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "ftp://evil.example/dl?sign="+redirSign+"&passkey="+passkeySecret+"&par="+parSecret+"&rsskey="+rsskeySecret)
		w.WriteHeader(http.StatusFound)
	}))
	defer redirSrv.Close()

	siteRedir := site
	siteRedir.SiteURL = redirSrv.URL
	_, _, rErr := svc.FetchTorrentFileWithMethod(ctx, siteRedir, redirSrv.URL+"/download.php?id=1&sign="+signSecret, http.MethodPost)
	if rErr == nil {
		t.Fatal("expected redirect error")
	}
	for _, secret := range []string{signSecret, redirSign, passkeySecret, rsskeySecret, parSecret, cookieSecret} {
		if strings.Contains(rErr.Error(), secret) {
			t.Fatalf("redirect error leaked secret %q: %q", secret, rErr.Error())
		}
	}

	// 3. Direct redaction & URL masking checks for sign=, passkey=, rsskey=, par=, and cookie.
	masked := maskRSSURL(secretURL)
	for _, secret := range []string{signSecret, passkeySecret, rsskeySecret, parSecret} {
		if strings.Contains(masked, secret) {
			t.Fatalf("maskRSSURL leaked secret %q: %q", secret, masked)
		}
	}

	rawErr := fmt.Sprintf("POST failed url=https://hdsky.me/download.php?id=1&sign=%s&passkey=%s&rsskey=%s&par=%s cookie=c_secure_pass=%s",
		signSecret, passkeySecret, rsskeySecret, parSecret, cookieSecret)
	clean := redactSecretsText(rawErr, site.Cookie)
	for _, secret := range []string{signSecret, passkeySecret, rsskeySecret, parSecret, cookieSecret} {
		if strings.Contains(clean, secret) {
			t.Fatalf("redactSecretsText leaked secret %q: %q", secret, clean)
		}
	}
}
