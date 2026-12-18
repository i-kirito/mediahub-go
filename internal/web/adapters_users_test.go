package web

import (
	"context"
	"testing"

	"mediahub-go/internal/domain/analytics"
)

type stubUsersProvider struct {
	analytics.EmbyProvider
	users []analytics.EmbyUserBrief
}

func (s *stubUsersProvider) GetUsers(ctx context.Context) ([]analytics.EmbyUserBrief, error) {
	return s.users, nil
}

func TestMultiEmbyAnalyticsAdapterMergesUsers(t *testing.T) {
	primary := &stubUsersProvider{users: []analytics.EmbyUserBrief{
		{ID: "u1", Name: "ikirito"},
		{ID: "u2", Name: "MaMba"},
	}}
	extra := &stubUsersProvider{users: []analytics.EmbyUserBrief{
		{ID: "u2", Name: "MaMba"},
		{ID: "u3", Name: "pino"},
	}}
	adapter := NewMultiEmbyAnalyticsAdapter(primary, extra)

	users, err := adapter.GetUsers(context.Background())
	if err != nil {
		t.Fatalf("GetUsers: %v", err)
	}
	if len(users) != 3 {
		t.Fatalf("expected deduped users, got %+v", users)
	}
	if users[0].Name != "ikirito" || users[2].Name != "pino" {
		t.Fatalf("unexpected merged users: %+v", users)
	}
}
