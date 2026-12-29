package resourcehub

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestLANProxyValidatesDestinations(t *testing.T) {
	var calls atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Host != "192.0.2.1" {
			t.Errorf("unexpected target %q", r.URL.Host)
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://192.168.1.2/", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer proxy.Close()
	client, err := buildSafeHTTPClient(httpClientOptions{ProxyURL: proxy.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	res, err := client.Get("http://192.0.2.1/")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("unexpected status %d", res.StatusCode)
	}
	for _, target := range []string{"http://127.0.0.1", "http://192.168.1.2", "http://169.254.169.254", "http://192.0.2.1/redirect"} {
		if _, err := client.Get(target); !errors.Is(err, ErrSSRFBlocked) {
			t.Errorf("%s: expected SSRF rejection, got %v", target, err)
		}
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("proxy received %d requests, want 2", got)
	}
}

func TestValidateProxyURL(t *testing.T) {
	for _, proxy := range []string{"http://192.168.1.2:7890", "https://127.0.0.1", "socks5://[::1]:1080", "socks5h://localhost:1080"} {
		if _, err := ValidateProxyURL(proxy); err != nil {
			t.Errorf("%s: %v", proxy, err)
		}
	}
	for _, host := range []string{"169.254.169.254", "169.254.170.2", "metadata.google.internal.", "[fd00:ec2::254]", "[::ffff:169.254.169.254]"} {
		_, err := ValidateProxyURL("http://user:synthetic-password@" + host)
		if !errors.Is(err, ErrSSRFBlocked) || strings.Contains(err.Error(), "synthetic-password") {
			t.Errorf("%s: unexpected error %v", host, err)
		}
	}
	for _, port := range []string{"", "0", "65536", "invalid"} {
		_, err := ValidateProxyURL("http://user:synthetic-password@192.168.1.2:" + port)
		if !errors.Is(err, ErrInvalidArgument) || strings.Contains(err.Error(), "synthetic-password") {
			t.Errorf("%s: unexpected error %v", port, err)
		}
	}
}
