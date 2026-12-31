package emby

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestFBZOrganizerEndpoints(t *testing.T) {
	const token = "fixture-emby-token"
	var scans atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != token || r.URL.RawQuery != "" {
			t.Error("expected header-only Emby authentication")
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == fbzOrganizerMappingsPath:
			_, _ = io.WriteString(w, `{"items":[{"id":"intake-1","name":"`+token+`","sourceMode":"cloud115","sourcePath":"/share","targetPath":"/library","enabled":true,"dedupeIdenticalSha1":true}]}`)
		case r.Method == http.MethodPost && r.URL.Path == fbzOrganizerMappingsPath+"/intake-1/scan":
			scans.Add(1)
			body, err := io.ReadAll(r.Body)
			if err != nil || string(body) != "{}" || r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("unexpected scan request body: %q, %v", body, err)
			}
			_, _ = io.WriteString(w, `{"job":{"id":123,"status":"queued"}}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c, err := NewClientWithOptions(Options{BaseURL: server.URL + "/emby", APIKey: token})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	mappings, err := c.ListFBZOrganizerMappings(ctx)
	if err != nil || len(mappings) != 1 || mappings[0].ID != "intake-1" ||
		!mappings[0].Enabled || !mappings[0].DedupeIdenticalSha1 || mappings[0].SourceMode != "cloud115" ||
		mappings[0].SourcePath != "/share" || mappings[0].TargetPath != "/library" || strings.Contains(mappings[0].Name, token) {
		t.Fatalf("unexpected mapping response: %+v, %v", mappings, err)
	}
	for _, id := range []string{"", "../intake-1", "intake%2Fabc", strings.Repeat("a", 65)} {
		if _, err := c.TriggerFBZOrganizerScan(ctx, id); err == nil {
			t.Fatalf("accepted invalid mapping ID %q", id)
		}
	}
	result, err := c.TriggerFBZOrganizerScan(ctx, "intake-1")
	if err != nil || result.JobID != "123" || result.Status != "queued" || scans.Load() != 1 {
		t.Fatalf("unexpected scan result: %+v, %v, count %d", result, err, scans.Load())
	}
}

func TestFBZOrganizerRejectsUnsafeResponses(t *testing.T) {
	const token = "fixture-emby-token"
	for _, scenario := range []string{"redirect", "echo", "oversized", "duplicate", "invalid-job"} {
		t.Run(scenario, func(t *testing.T) {
			var redirected atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/redirected" {
					redirected.Add(1)
					return
				}
				switch scenario {
				case "redirect":
					http.Redirect(w, r, "/redirected", http.StatusTemporaryRedirect)
				case "echo":
					http.Error(w, token, http.StatusForbidden)
				case "oversized":
					_, _ = io.WriteString(w, `{"items":[]}`+strings.Repeat(" ", 4<<20))
				case "duplicate":
					_, _ = io.WriteString(w, `{"items":[{"id":"same"},{"id":"same"}]}`)
				case "invalid-job":
					_, _ = io.WriteString(w, `{"job":{"status":"queued"}}`)
				}
			}))
			defer server.Close()
			c, err := NewClientWithOptions(Options{BaseURL: server.URL, APIKey: token})
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "invalid-job" || scenario == "redirect" {
				_, err = c.TriggerFBZOrganizerScan(context.Background(), "intake")
			} else {
				_, err = c.ListFBZOrganizerMappings(context.Background())
			}
			if err == nil || strings.Contains(err.Error(), token) || redirected.Load() != 0 {
				t.Fatalf("expected a redacted error without following redirects, got %v and %d redirects", err, redirected.Load())
			}
		})
	}
}
