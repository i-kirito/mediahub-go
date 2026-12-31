package emby

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestFBZBridgeClientArrayAndEnvelopeDecode(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			name: "array",
			body: `[{"user_id":"u-1","username":"alice","has_personal":true,"personal_status":"ready","personal_cloud_user_id":"123456","personal_auth_mode":"cookie"}]`,
		},
		{
			name: "items_envelope",
			body: `{"items":[{"user_id":"u-1","username":"alice","has_personal":true,"personal_status":"ready","personal_cloud_user_id":"123456","personal_auth_mode":"cookie"}]}`,
		},
		{
			name: "data_envelope",
			body: `{"data":[{"user_id":"u-1","username":"alice","has_personal":true,"personal_status":"ready","personal_cloud_user_id":"123456","personal_auth_mode":"cookie"}]}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath, gotAuth, gotAccept string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				gotAuth = r.Header.Get("Authorization")
				gotAccept = r.Header.Get("Accept")
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			client := NewFBZBridgeClient(srv.URL+"/", "bridge-secret-token", nil)
			if !client.Configured() {
				t.Fatal("expected Configured()=true")
			}
			rows, err := client.ListUser115Bindings(context.Background())
			if err != nil {
				t.Fatalf("ListUser115Bindings: %v", err)
			}
			if gotPath != "/users/cloud115-bindings" {
				t.Fatalf("unexpected path %q", gotPath)
			}
			if gotAuth != "Bearer bridge-secret-token" {
				t.Fatalf("expected Bearer header, got %q", gotAuth)
			}
			if gotAccept != "application/json" {
				t.Fatalf("expected Accept application/json, got %q", gotAccept)
			}
			if len(rows) != 1 || rows[0].UserID != "u-1" || !rows[0].HasPersonal || rows[0].PersonalCloudUserID != "123456" {
				t.Fatalf("unexpected decoded rows: %+v", rows)
			}
		})
	}
}

func TestFBZBridgeClientOmitsBearerWhenTokenEmpty(t *testing.T) {
	var authHeaderPresent bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, authHeaderPresent = r.Header["Authorization"]
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()

	client := NewFBZBridgeClient(srv.URL, "   ", nil)
	rows, err := client.ListUser115Bindings(context.Background())
	if err != nil {
		t.Fatalf("ListUser115Bindings: %v", err)
	}
	if authHeaderPresent {
		t.Fatal("expected Authorization header to be omitted when token is empty")
	}
	if len(rows) != 0 {
		t.Fatalf("expected empty slice, got %+v", rows)
	}
}

func TestFBZBridgeClientRefusesRedirectAndDoesNotForwardToken(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[]`))
	}))
	defer target.Close()

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/steal", http.StatusFound)
	}))
	defer origin.Close()

	client := NewFBZBridgeClient(origin.URL, "super-secret-token", origin.Client())
	_, err := client.ListUser115Bindings(context.Background())
	if err == nil {
		t.Fatal("expected error on 302 redirect")
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target must never be contacted, hits=%d", targetHits.Load())
	}
	if strings.Contains(err.Error(), "super-secret-token") {
		t.Fatalf("error leaked bearer token: %v", err)
	}
}

func TestFBZBridgeClientSanitizesNon200Errors(t *testing.T) {
	secret := "ultra-secret-bridge-token-999"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid token ` + secret + `"}`))
	}))
	defer srv.Close()

	client := NewFBZBridgeClient(srv.URL, secret, nil)
	_, err := client.ListUser115Bindings(context.Background())
	if err == nil {
		t.Fatal("expected error on 401")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("non-200 error must not leak token: %v", err)
	}
	if !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected status code 401 in sanitized error, got %v", err)
	}
}

func TestFBZBridgeClientUnconfiguredNoOp(t *testing.T) {
	client := NewFBZBridgeClient("   ", "ignored-token", nil)
	if client.Configured() {
		t.Fatal("expected Configured()=false for empty baseURL")
	}
	rows, err := client.ListUser115Bindings(context.Background())
	if err != nil {
		t.Fatalf("expected nil error for unconfigured no-op, got %v", err)
	}
	if rows != nil {
		t.Fatalf("expected nil rows for unconfigured no-op, got %+v", rows)
	}
}

func TestGetAdminUsersFallsBackWithoutEmbySuffix(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path == "/emby/api/admin/users" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/api/admin/users" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"id":"u-1","username":"alice","displayName":"Alice"}]`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	client := NewClient(srv.URL+"/emby", "admin-key", 0)
	users, err := client.GetAdminUsers(context.Background())
	if err != nil {
		t.Fatalf("GetAdminUsers fallback failed: %v", err)
	}
	if len(users) != 1 || users[0].ID != "u-1" || users[0].Username != "alice" {
		t.Fatalf("unexpected users: %+v", users)
	}
	if len(paths) != 2 || paths[0] != "/emby/api/admin/users" || paths[1] != "/api/admin/users" {
		t.Fatalf("unexpected request sequence: %v", paths)
	}
}
