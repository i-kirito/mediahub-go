package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/subscription"
)

func TestSubscriptionAssistantRoutesRequireAdmin(t *testing.T) {
	ctx := context.Background()
	mgr := openP2TestDB(t)

	localAuth := true
	authSvc, err := auth.NewService(ctx, auth.ServiceConfig{
		DB:                 mgr.MediaHub,
		JWTSecret:          "assistant-auth-test-secret-0123456789",
		LocalAuthEnabled:   &localAuth,
		LocalAdminUsername: "admin",
		LocalAdminPassword: "admin-test-password",
	})
	if err != nil {
		t.Fatalf("auth.NewService: %v", err)
	}
	subSvc := subscription.NewService(subscription.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := subSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("subscription schema: %v", err)
	}

	subHash, err := bcrypt.GenerateFromPassword([]byte("sub-pass-123"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("bcrypt: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO local_users (id, username, password_hash, role, is_enabled, permissions) VALUES (21, 'suball', ?, 'sub_admin', 1, '["all","subscriptions","plugins"]')`,
		string(subHash)); err != nil {
		t.Fatalf("seed sub_admin: %v", err)
	}

	handler := NewMainHandler(Dependencies{
		DB:           mgr,
		Auth:         authSvc,
		Subscription: subSvc,
	})
	adminCookie := loginTestCookie(t, handler, "admin", "admin-test-password")
	subCookie := loginTestCookie(t, handler, "suball", "sub-pass-123")

	// 1. Unauthenticated -> 401.
	reqUnauth := httptest.NewRequest(http.MethodGet, "http://mediahub.local/api/subscription-center/assistant/config", nil)
	recUnauth := httptest.NewRecorder()
	handler.ServeHTTP(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauth GET /assistant/config = %d want 401", recUnauth.Code)
	}

	// 2. Local sub_admin even with ["all","subscriptions","plugins"] -> 403.
	reqSub := httptest.NewRequest(http.MethodGet, "http://mediahub.local/api/subscription-center/assistant/summary", nil)
	reqSub.AddCookie(subCookie)
	recSub := httptest.NewRecorder()
	handler.ServeHTTP(recSub, reqSub)
	if recSub.Code != http.StatusForbidden {
		t.Fatalf("sub_admin GET /assistant/summary = %d want 403: %s", recSub.Code, recSub.Body.String())
	}

	reqSubMut := httptest.NewRequest(http.MethodPost, "http://mediahub.local/api/subscription-center/assistant/policies",
		strings.NewReader(`{"name":"deny","match_source_tag":"manual","exclude_all":true}`))
	reqSubMut.Header.Set("Content-Type", "application/json")
	reqSubMut.Header.Set("Origin", "http://mediahub.local")
	reqSubMut.AddCookie(subCookie)
	recSubMut := httptest.NewRecorder()
	handler.ServeHTTP(recSubMut, reqSubMut)
	if recSubMut.Code != http.StatusForbidden {
		t.Fatalf("sub_admin POST /assistant/policies = %d want 403: %s", recSubMut.Code, recSubMut.Body.String())
	}

	// 3. Superadmin -> 200.
	reqAdmin := httptest.NewRequest(http.MethodGet, "http://mediahub.local/api/subscription-center/assistant/config", nil)
	reqAdmin.AddCookie(adminCookie)
	recAdmin := httptest.NewRecorder()
	handler.ServeHTTP(recAdmin, reqAdmin)
	if recAdmin.Code != http.StatusOK {
		t.Fatalf("admin GET /assistant/config = %d want 200: %s", recAdmin.Code, recAdmin.Body.String())
	}
}
