package web

import (
	"context"
	"errors"
	"testing"

	"mediahub-go/internal/gateway/emby"
)

type fakeAdminEmby115Client struct {
	emby.Client
	configured      bool
	adminUsers      []emby.AdminUser
	adminUsersErr   error
	storageAccounts []emby.FBZStorageAccount
	storageErr      error
}

func (f *fakeAdminEmby115Client) Configured() bool {
	return f.configured
}

func (f *fakeAdminEmby115Client) GetAdminUsers(_ context.Context) ([]emby.AdminUser, error) {
	if f.adminUsersErr != nil {
		return nil, f.adminUsersErr
	}
	return f.adminUsers, nil
}

func (f *fakeAdminEmby115Client) GetAdminStorageAccounts(_ context.Context) ([]emby.FBZStorageAccount, error) {
	if f.storageErr != nil {
		return nil, f.storageErr
	}
	return f.storageAccounts, nil
}

type fakeWebFBZBridge struct {
	configured bool
	records    []emby.FBZUser115BindingRecord
	err        error
}

func (f *fakeWebFBZBridge) Configured() bool {
	return f != nil && f.configured
}

func (f *fakeWebFBZBridge) ListUser115Bindings(_ context.Context) ([]emby.FBZUser115BindingRecord, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.records, nil
}

func strPtr(s string) *string { return &s }
func boolPtr(b bool) *bool    { return &b }

func TestEmbyUsersAdapterListUser115BindingsDualTrack(t *testing.T) {
	client := &fakeAdminEmby115Client{
		configured: true,
		adminUsers: []emby.AdminUser{
			{
				ID:                      "11111111-1111-1111-1111-111111111111",
				Username:                "personal_only",
				DisplayName:             "PersonalOnly",
				RequirePersonalCloud115: true,
			},
			{
				ID:                           "22222222-2222-2222-2222-222222222222",
				Username:                     "assigned_only",
				DisplayName:                  "AssignedOnly",
				PreferredCloud115AccountID:   strPtr("acc-assigned-ready"),
				PreferredCloud115AccountName: strPtr("allen 115 小号"),
			},
			{
				ID:                           "33333333-3333-3333-3333-333333333333",
				Username:                     "mamba",
				DisplayName:                  "MaMba",
				PreferredCloud115AccountID:   strPtr("acc-mamba-assigned"),
				PreferredCloud115AccountName: strPtr("mamba小号"),
			},
			{
				ID:                      "44444444-4444-4444-4444-444444444444",
				Username:                "pending_user",
				DisplayName:             "PendingUser",
				RequirePersonalCloud115: true,
			},
			{
				ID:                           "55555555-5555-5555-5555-555555555555",
				Username:                     "assigned_expired",
				DisplayName:                  "AssignedExpired",
				PreferredCloud115AccountID:   strPtr("acc-assigned-expired"),
				PreferredCloud115AccountName: strPtr("失效共享号"),
			},
			{
				ID:          "66666666-6666-6666-6666-666666666666",
				Username:    "personal_expired",
				DisplayName: "PersonalExpired",
			},
			{
				// Compact 32-hex ID in adminUsers matched against dashed UUID in bridge
				ID:          "77777777777777777777777777777777",
				Username:    "compact_user",
				DisplayName: "CompactUser",
			},
		},
		storageAccounts: []emby.FBZStorageAccount{
			{ID: "acc-assigned-ready", Provider: "cloud115", Name: "allen 115 小号", Status: "ready", CloudUserID: "10001", AuthMode: "cookie"},
			{ID: "acc-mamba-assigned", Provider: "cloud115", Name: "mamba小号", Status: "ready", CloudUserID: "10002", AuthMode: "cookie"},
			{ID: "acc-assigned-expired", Provider: "cloud115", Name: "失效共享号", Status: "expired", CloudUserID: "10003", AuthMode: "cookie"},
		},
	}

	bridge := &fakeWebFBZBridge{
		configured: true,
		records: []emby.FBZUser115BindingRecord{
			{
				UserID:              "11111111-1111-1111-1111-111111111111",
				Username:            "personal_only",
				HasPersonal:         true,
				PersonalAccountName: "我的115",
				PersonalStatus:      "ready",
				PersonalCloudUserID: "900001",
				PersonalAuthMode:    "cookie",
			},
			{
				UserID:               "33333333-3333-3333-3333-333333333333",
				Username:             "mamba",
				HasPreferred:         true,
				PreferredAccountID:   "acc-mamba-assigned",
				PreferredAccountName: "mamba小号",
				PreferredStatus:      "ready",
				PreferredCloudUserID: "10002",
				HasPersonal:          true,
				PersonalAccountName:  "mamba个人115",
				PersonalStatus:       "ready",
				PersonalCloudUserID:  "900003",
				PersonalAuthMode:     "openapi",
			},
			{
				UserID:         "44444444-4444-4444-4444-444444444444",
				Username:       "pending_user",
				HasPersonal:    true,
				PersonalStatus: "pending",
			},
			{
				UserID:              "66666666-6666-6666-6666-666666666666",
				Username:            "personal_expired",
				HasPersonal:         true,
				PersonalAccountName: "过期个人115",
				PersonalStatus:      "expired",
				PersonalCloudUserID: "900006",
			},
			{
				UserID:              "77777777-7777-7777-7777-777777777777",
				Username:            "compact_user",
				HasPersonal:         true,
				PersonalStatus:      "ready",
				PersonalCloudUserID: "900007",
			},
		},
	}

	adapter := NewEmbyUsersAdapter(client).WithFBZBridge(bridge)
	got, err := adapter.ListUser115Bindings(context.Background())
	if err != nil {
		t.Fatalf("ListUser115Bindings: %v", err)
	}

	pOnly := got["11111111-1111-1111-1111-111111111111"]
	if !pOnly.Bound || pOnly.BindingMode != "personal" || pOnly.AccountStatus != "ready" || pOnly.UID115 != "900001" || pOnly.PersonalAccountName != "我的115" || pOnly.AuthMode != "cookie" || !pOnly.RequirePersonal115 {
		t.Fatalf("unexpected personal-only binding: %+v", pOnly)
	}

	aOnly := got["22222222-2222-2222-2222-222222222222"]
	if !aOnly.Bound || aOnly.BindingMode != "assigned" || aOnly.AccountStatus != "ready" || aOnly.UID115 != "10001" || aOnly.AssignedAccountName != "allen 115 小号" {
		t.Fatalf("unexpected assigned-only binding: %+v", aOnly)
	}

	both := got["33333333-3333-3333-3333-333333333333"]
	if !both.Bound || both.BindingMode != "both" || both.AccountStatus != "ready" || both.UID115 != "900003" || both.PersonalAccountName != "mamba个人115" || both.AssignedAccountName != "mamba小号" || both.AuthMode != "openapi" {
		t.Fatalf("unexpected both binding: %+v", both)
	}

	pend := got["44444444-4444-4444-4444-444444444444"]
	if pend.Bound || pend.BindingMode != "" || pend.AccountStatus != "pending" || !pend.RequirePersonal115 {
		t.Fatalf("unexpected pending binding: %+v", pend)
	}

	aExp := got["55555555-5555-5555-5555-555555555555"]
	if aExp.Bound || aExp.BindingMode != "" || aExp.AccountStatus != "expired" || aExp.AssignedAccountName != "失效共享号" {
		t.Fatalf("unexpected assigned-expired binding: %+v", aExp)
	}

	pExp := got["66666666-6666-6666-6666-666666666666"]
	if pExp.Bound || pExp.BindingMode != "" || pExp.AccountStatus != "expired" || pExp.PersonalAccountName != "过期个人115" {
		t.Fatalf("unexpected personal-expired binding: %+v", pExp)
	}

	compact := got["77777777777777777777777777777777"]
	if !compact.Bound || compact.BindingMode != "personal" || compact.UID115 != "900007" {
		t.Fatalf("expected compact UUID to match dashed bridge record, got %+v", compact)
	}
}

func TestEmbyUsersAdapterListUser115BindingsGracefulDegradationAndFallbacks(t *testing.T) {
	t.Run("bridge_error_degrades_to_admin_users_and_storage", func(t *testing.T) {
		client := &fakeAdminEmby115Client{
			configured: true,
			adminUsers: []emby.AdminUser{
				{
					ID:                           "u-assigned",
					Username:                     "tv",
					PreferredCloud115AccountID:   strPtr("acc-tv"),
					PreferredCloud115AccountName: strPtr("CMS 主号 115"),
				},
			},
			storageAccounts: []emby.FBZStorageAccount{
				{ID: "acc-tv", Provider: "cloud115", Name: "CMS 主号 115", Status: "ready", CloudUserID: "20001"},
			},
		}
		bridge := &fakeWebFBZBridge{configured: true, err: errors.New("bridge unreachable")}
		adapter := NewEmbyUsersAdapter(client).WithFBZBridge(bridge)

		got, err := adapter.ListUser115Bindings(context.Background())
		if err != nil {
			t.Fatalf("bridge failure must not fail ListUser115Bindings: %v", err)
		}
		row := got["u-assigned"]
		if !row.Bound || row.BindingMode != "assigned" || row.UID115 != "20001" {
			t.Fatalf("unexpected degraded row: %+v", row)
		}
	})

	t.Run("admin_users_failure_falls_back_to_bridge", func(t *testing.T) {
		client := &fakeAdminEmby115Client{
			configured:    true,
			adminUsersErr: errors.New("admin api 500"),
		}
		bridge := &fakeWebFBZBridge{
			configured: true,
			records: []emby.FBZUser115BindingRecord{
				{
					UserID:              "u-bridge-only",
					Username:            "alice",
					DisplayName:         "Alice",
					HasPersonal:         true,
					PersonalStatus:      "ready",
					PersonalCloudUserID: "777888",
					PersonalAccountName: "Alice 115",
				},
			},
		}
		adapter := NewEmbyUsersAdapter(client).WithFBZBridge(bridge)

		got, err := adapter.ListUser115Bindings(context.Background())
		if err != nil {
			t.Fatalf("expected bridge fallback on GetAdminUsers error, got %v", err)
		}
		row := got["u-bridge-only"]
		if !row.Bound || row.BindingMode != "personal" || row.UID115 != "777888" || row.Username != "Alice" {
			t.Fatalf("unexpected bridge fallback row: %+v", row)
		}
	})

	t.Run("future_native_admin_user_personal_fields_without_bridge", func(t *testing.T) {
		client := &fakeAdminEmby115Client{
			configured: true,
			adminUsers: []emby.AdminUser{
				{
					ID:                          "u-native-ready",
					Username:                    "native_ready",
					PersonalCloud115Bound:       boolPtr(true),
					PersonalCloud115Status:      strPtr("ready"),
					PersonalCloud115AccountName: strPtr("Native 115"),
					PersonalCloud115UserID:      strPtr("555666"),
				},
				{
					ID:                     "u-native-pending",
					Username:               "native_pending",
					HasPersonalCloud115:    boolPtr(true),
					PersonalCloud115Status: strPtr("pending"),
				},
			},
		}
		adapter := NewEmbyUsersAdapter(client)

		got, err := adapter.ListUser115Bindings(context.Background())
		if err != nil {
			t.Fatalf("ListUser115Bindings: %v", err)
		}
		ready := got["u-native-ready"]
		if !ready.Bound || ready.BindingMode != "personal" || ready.AccountStatus != "ready" || ready.UID115 != "555666" || ready.PersonalAccountName != "Native 115" {
			t.Fatalf("unexpected native ready row: %+v", ready)
		}
		pend := got["u-native-pending"]
		if pend.Bound || pend.AccountStatus != "pending" {
			t.Fatalf("unexpected native pending row: %+v", pend)
		}
	})
}
