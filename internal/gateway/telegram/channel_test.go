package telegram

import "testing"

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
