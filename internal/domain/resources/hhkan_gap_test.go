package resources

import (
	"strings"
	"testing"
)

func TestHHKanOfflineKey(t *testing.T) {
	hex := "magnet:?xt=urn:btih:" + strings.Repeat("F", 40)
	base32 := "magnet:?xt=urn:btih:" + strings.Repeat("7", 32)
	want := "hhkan:" + strings.Repeat("f", 40)
	for _, link := range []string{hex, base32 + "&tr=https%3A%2F%2Fexample.test"} {
		if got := HHKanOfflineKey(link); got != want {
			t.Errorf("%s => %s, want %s", link, got, want)
		}
	}
	ed2k := "ed2k://|file|示例.S01E02.mkv|500|" + strings.Repeat("F", 32) + "|/"
	if got := HHKanOfflineKey(ed2k); got != "hhkan:ed2k:"+strings.Repeat("f", 32) {
		t.Fatal(got)
	}
	for _, bad := range []string{"https://example.test", "fake " + hex, hex + "z", hex + "&tr=%XX", hex + " #x",
		hex + "&xt=urn:btih:" + strings.Repeat("a", 40), hex + "&dn=a;b", ed2k + "extra",
		strings.Replace(ed2k, "|500|", "|0|", 1), "magnet:?xt=urn:btih:" + strings.Repeat("0", 32)} {
		if got := HHKanOfflineKey(bad); got != "" {
			t.Errorf("accepted %q => %s", bad, got)
		}
	}
}
