package telegram

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseChannelPreviewExtractsMessagesAndLinks(t *testing.T) {
	page := `
<div class="tgme_widget_message_wrap js-widget_message_wrap">
  <div class="tgme_widget_message text_not_supported_wrap js-widget_message" data-post="lsp115/1201">
    <div class="tgme_widget_message_text js-message_text" dir="auto">
      黑袍纠察队 S05E07 4K<br/>
      <a href="https://115.com/s/swabc123?password=abcd">115 网盘</a>
      备用 https://pan.quark.cn/s/8f0c9c1d2e3f
    </div>
    <a class="tgme_widget_message_date" href="https://t.me/lsp115/1201"><time datetime="2026-12-17T10:00:00+00:00"></time></a>
  </div>
</div>
<div class="tgme_widget_message_wrap js-widget_message_wrap">
  <div class="tgme_widget_message text_not_supported_wrap js-widget_message" data-post="lsp115/1200">
    <div class="tgme_widget_message_text js-message_text" dir="auto">
      大主宰 s01e36 &amp; 天蚕土豆<br/>
      <a href="https://115.com/s/swdef456?password=efgh">115 网盘</a>
    </div>
    <a class="tgme_widget_message_date" href="https://t.me/lsp115/1200"><time datetime="2026-12-16T09:00:00+00:00"></time></a>
  </div>
</div>`
	msgs := ParseChannelPreview(page, "lsp115")
	if len(msgs) != 2 {
		t.Fatalf("expected 2 messages, got %d: %+v", len(msgs), msgs)
	}
	if msgs[0].MessageID != 1200 || msgs[1].MessageID != 1201 {
		t.Fatalf("messages must be oldest-first: %+v", msgs)
	}
	if msgs[1].Channel != "lsp115" || msgs[1].PostedAt == "" {
		t.Fatalf("unexpected metadata: %+v", msgs[1])
	}
	if want := "黑袍纠察队 S05E07 4K"; msgs[1].Text == "" || msgs[1].Text[:len(want)] != want {
		t.Fatalf("unexpected text: %q", msgs[1].Text)
	}
	urls := msgs[1].URLs
	if len(urls) != 2 || urls[0] != "https://115.com/s/swabc123?password=abcd" || urls[1] != "https://pan.quark.cn/s/8f0c9c1d2e3f" {
		t.Fatalf("unexpected share urls: %+v", urls)
	}
	if msgs[0].Text == "" {
		t.Fatalf("entity text should be unescaped, got empty")
	}
}

func TestParseChannelPreviewEmptyPage(t *testing.T) {
	if got := ParseChannelPreview("<html><body>no widget</body></html>", "x"); len(got) != 0 {
		t.Fatalf("expected no messages, got %+v", got)
	}
}

func TestNormalizeChannelName(t *testing.T) {
	cases := map[string]string{
		"https://t.me/lsp115":       "lsp115",
		"https://t.me/s/QuKanMovie": "qukanmovie",
		"@QuKanMovie":               "qukanmovie",
		"https://telegram.me/abc?x": "abc",
		"  ":                        "",
	}
	for in, want := range cases {
		if got := NormalizeChannelName(in); got != want {
			t.Fatalf("NormalizeChannelName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestChannelFetcherRejectsUnsafeChannelsAndRedirects(t *testing.T) {
	for _, raw := range []string{"https://evil.test/s/valid", "https://evil.test@t.me/s/valid", "https://t.me:444/valid",
		"https://t.me/%2fvalid", "https://t.me/s/valid/123", "../valid", "https://127.0.0.1/s/valid"} {
		if name := NormalizeChannelName(raw); name != "" {
			t.Errorf("accepted unsafe channel %q as %q", raw, name)
		}
	}
	for _, raw := range []string{"https://telegra.ph.evil.test/title", "https://evil.test@telegra.ph/title", "https://telegra.ph:444/title",
		"https://127.0.0.1/title", "file:///tmp/test"} {
		if IsArticleURL(raw) {
			t.Errorf("accepted unsafe article %q", raw)
		}
	}
	fetcher, err := NewChannelFetcher("")
	if err != nil {
		t.Fatal(err)
	}
	redirected := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("preview followed redirect")
		w.WriteHeader(http.StatusOK)
	}))
	defer redirected.Close()
	preview := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/s/valid" {
			t.Errorf("wrong preview path %q", r.URL.Path)
		}
		http.Redirect(w, r, redirected.URL, http.StatusFound)
	}))
	defer preview.Close()
	fetcher.baseURL = preview.URL
	if _, err := fetcher.Fetch(context.Background(), "@valid", 0, 20); err == nil {
		t.Fatal("expected redirect to fail")
	}
}

func TestChannelFetcherWorksWithoutMTProto(t *testing.T) {
	preview := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/s/valid" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected public preview request: %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`<div data-post="valid/12"><div class="tgme_widget_message_text">剧名 S02E03<br><a href="https://115.com/s/share?password=fixture">115</a></div></div>
<div data-post="other/13"><div class="tgme_widget_message_text">另一部剧名 S02E03</div></div>`))
	}))
	defer preview.Close()
	fetcher, err := NewChannelFetcher("")
	if err != nil {
		t.Fatal(err)
	}
	fetcher.baseURL = preview.URL
	messages, err := fetcher.Fetch(context.Background(), "https://t.me/s/Valid", 11, 20)
	if err != nil || len(messages) != 1 || messages[0].MessageID != 12 ||
		!strings.Contains(messages[0].Text, "剧名 S02E03\n") || len(messages[0].URLs) != 1 {
		t.Fatalf("public fetch result: %+v err=%v", messages, err)
	}
}

func TestTelegramPreviewKeepsCleanHrefAndNormalizesPlainText(t *testing.T) {
	html := `<div data-post="valid/12"><div class="tgme_widget_message_text">
<a href="https://115.com/s/one?pwd=abcd">https://115.com/s/one?password=wrong汉字，</a>
https://115.com/s/two?receive_code=valid_12（复制）
</div></div>`
	messages := ParseChannelPreview(html, "valid")
	if len(messages) != 1 || strings.Join(messages[0].URLs, " ") !=
		"https://115.com/s/one?password=abcd https://115.com/s/two?password=valid_12" {
		t.Fatalf("share candidates: %+v", messages)
	}
}
