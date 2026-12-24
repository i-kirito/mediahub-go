package emby

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFBZUserCloud115CallUsesDedicatedDeviceAndCleansUpOnlyEphemeralDevice(t *testing.T) {
	const (
		compactUserID   = "e1fb3f0adc6b486a9eead6e0cc47d8c4"
		dashedUserUUID  = "e1fb3f0a-dc6b-486a-9eea-d6e0cc47d8c4"
		ephemDeviceUUID = "dev-ephem-115-uuid"
		realDeviceUUID  = "dev-real-infuse-uuid"
		tempToken       = "ephemeral-secret-token-xyz"
		adminKey        = "admin-secret-key-abc"
		secretCookie    = "UID=12345; CID=secretcid; SEID=secretseid"
	)

	var (
		mu             sync.Mutex
		calls          []string
		authDeviceID   string
		logoutToken    string
		deletedDevices []string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()

		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/emby/Users/AuthenticateByName":
			if r.Header.Get("X-Emby-Token") != "" {
				http.Error(w, "must not send admin token on user login", http.StatusBadRequest)
				return
			}
			authHdr := r.Header.Get("X-Emby-Authorization")
			mu.Lock()
			authDeviceID = authHdr
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"User":        map[string]any{"Id": compactUserID, "Name": "alice"},
				"AccessToken": tempToken,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/users/me/cloud115-account/import-cookie":
			if r.Header.Get("X-Emby-Token") != tempToken {
				http.Error(w, "missing temporary user token", http.StatusUnauthorized)
				return
			}
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["cookie"] != secretCookie || body["cookieApp"] != "alipaymini" {
				http.Error(w, "unexpected payload", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"bound":true,"connected":true,"cloudUserId":"12345"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/emby/Sessions/Logout":
			mu.Lock()
			logoutToken = r.Header.Get("X-Emby-Token")
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/api/admin/hosting/users/"+dashedUserUUID+"/devices":
			if r.Header.Get("X-Emby-Token") != adminKey {
				http.Error(w, "admin key required", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"devices": []map[string]any{
					{"id": realDeviceUUID, "deviceId": "infuse-apple-tv-real"},
					{"id": ephemDeviceUUID, "deviceId": MiniProgramCloud115DeviceID},
				},
			})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/admin/hosting/users/"+dashedUserUUID+"/devices/"):
			if r.Header.Get("X-Emby-Token") != adminKey {
				http.Error(w, "admin key required", http.StatusUnauthorized)
				return
			}
			devID := strings.TrimPrefix(r.URL.Path, "/api/admin/hosting/users/"+dashedUserUUID+"/devices/")
			mu.Lock()
			deletedDevices = append(deletedDevices, devID)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected path: "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := NewClientWithOptions(Options{
		BaseURL: srv.URL + "/emby",
		APIKey:  adminKey,
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	status, raw, err := client.FBZUserCloud115Call(
		context.Background(),
		"alice",
		"secret-pw-123",
		http.MethodPost,
		"/import-cookie",
		map[string]string{"cookie": secretCookie, "cookieApp": "alipaymini"},
	)
	if err != nil {
		t.Fatalf("FBZUserCloud115Call failed: %v", err)
	}
	if status != http.StatusOK {
		t.Fatalf("expected status 200, got %d (%s)", status, string(raw))
	}
	if !strings.Contains(authDeviceID, `DeviceId="xazz-miniprogram-cloud115"`) {
		t.Fatalf("expected dedicated DeviceId in X-Emby-Authorization, got %q", authDeviceID)
	}
	if logoutToken != tempToken {
		t.Fatalf("expected POST /Sessions/Logout with temporary token, got %q", logoutToken)
	}
	if len(deletedDevices) != 1 || deletedDevices[0] != ephemDeviceUUID {
		t.Fatalf("expected ONLY ephemeral device %q to be deleted, got %v", ephemDeviceUUID, deletedDevices)
	}

	wantOrder := []string{
		"POST /emby/Users/AuthenticateByName",
		"POST /api/users/me/cloud115-account/import-cookie",
		"POST /emby/Sessions/Logout",
		"GET /api/admin/hosting/users/" + dashedUserUUID + "/devices",
		"DELETE /api/admin/hosting/users/" + dashedUserUUID + "/devices/" + ephemDeviceUUID,
	}
	if len(calls) != len(wantOrder) {
		t.Fatalf("calls mismatch: got %v, want %v", calls, wantOrder)
	}
	for i := range wantOrder {
		if calls[i] != wantOrder[i] {
			t.Fatalf("call[%d] = %q, want %q (all=%v)", i, calls[i], wantOrder[i], calls)
		}
	}
}

func TestFBZUserCloud115CallCleansUpEvenWhenUpstreamReturnsError(t *testing.T) {
	const (
		dashedUserUUID  = "9c652654-1190-4c2e-8382-d062fed258c0"
		ephemDeviceUUID = "dev-ephem-err-uuid"
	)
	var loggedOut, deleted bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/Users/AuthenticateByName":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"User":        map[string]any{"Id": dashedUserUUID, "Name": "bob"},
				"AccessToken": "tok-err-case",
			})
		case r.URL.Path == "/api/users/me/cloud115-account/login":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"message":"115 upstream busy"}`))
		case r.URL.Path == "/Sessions/Logout":
			loggedOut = true
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/api/admin/hosting/users/"+dashedUserUUID+"/devices":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"devices": []map[string]any{
					{"id": ephemDeviceUUID, "deviceId": MiniProgramCloud115DeviceID},
				},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/admin/hosting/users/"+dashedUserUUID+"/devices/"+ephemDeviceUUID:
			deleted = true
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "adm-key", 5*time.Second)
	status, raw, err := client.FBZUserCloud115Call(context.Background(), "bob", "pw", http.MethodPost, "/login", map[string]string{"cookieApp": "alipaymini"})
	if err != nil {
		t.Fatalf("unexpected transport error: %v", err)
	}
	if status != http.StatusBadGateway || !strings.Contains(string(raw), "115 upstream busy") {
		t.Fatalf("unexpected status/body: %d %s", status, string(raw))
	}
	if !loggedOut || !deleted {
		t.Fatalf("expected cleanup on error response: loggedOut=%v deleted=%v", loggedOut, deleted)
	}
}

func TestFBZUserRequestCallEnforcesAllowlistAndZeroFootprintCleanup(t *testing.T) {
	const (
		dashedUserUUID  = "9c652654-1190-4c2e-8382-d062fed258c0"
		ephemDeviceUUID = "dev-ephem-req-uuid"
	)
	var (
		authDeviceID string
		loggedOut    bool
		deletedIDs   []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/Users/AuthenticateByName":
			authDeviceID = r.Header.Get("X-Emby-Authorization")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"User":        map[string]any{"Id": dashedUserUUID, "Name": "alice"},
				"AccessToken": "tok-req-1",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/requests/req_42/vote":
			if r.Header.Get("X-Emby-Token") != "tok-req-1" {
				http.Error(w, "missing token", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"voteCount":3}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/requests/req_42":
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/Sessions/Logout":
			loggedOut = true
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/api/admin/hosting/users/"+dashedUserUUID+"/devices":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"devices": []map[string]any{
					{"id": "real-dev-1", "deviceId": "vidhub-ios"},
					{"id": ephemDeviceUUID, "deviceId": MiniProgramCloud115DeviceID},
				},
			})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/admin/hosting/users/"+dashedUserUUID+"/devices/"):
			deletedIDs = append(deletedIDs, strings.TrimPrefix(r.URL.Path, "/api/admin/hosting/users/"+dashedUserUUID+"/devices/"))
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "adm-key", 5*time.Second)

	// Disallowed path must fail before any auth call
	if _, _, err := client.FBZUserRequestCall(context.Background(), "alice", "pw", http.MethodGet, "/api/admin/users", nil); err == nil {
		t.Fatalf("expected error for disallowed path")
	}
	if _, _, err := client.FBZUserRequestCall(context.Background(), "alice", "pw", http.MethodDelete, "/api/requests/../admin", nil); err == nil {
		t.Fatalf("expected error for traversal path")
	}

	status, raw, err := client.FBZUserRequestCall(context.Background(), "alice", "pw", http.MethodPost, "/api/requests/req_42/vote", map[string]any{})
	if err != nil || status != http.StatusOK || !strings.Contains(string(raw), `"voteCount":3`) {
		t.Fatalf("vote call failed: status=%d err=%v raw=%s", status, err, string(raw))
	}
	if !strings.Contains(authDeviceID, `DeviceId="xazz-miniprogram-cloud115"`) {
		t.Fatalf("expected dedicated DeviceId, got %q", authDeviceID)
	}
	if !loggedOut || len(deletedIDs) != 1 || deletedIDs[0] != ephemDeviceUUID {
		t.Fatalf("cleanup mismatch: loggedOut=%v deletedIDs=%v", loggedOut, deletedIDs)
	}

	loggedOut = false
	deletedIDs = nil
	status, _, err = client.FBZUserRequestCall(context.Background(), "alice", "pw", http.MethodDelete, "/api/requests/req_42", nil)
	if err != nil || status != http.StatusOK || !loggedOut || len(deletedIDs) != 1 || deletedIDs[0] != ephemDeviceUUID {
		t.Fatalf("delete call or cleanup failed: status=%d err=%v loggedOut=%v deletedIDs=%v", status, err, loggedOut, deletedIDs)
	}
}
