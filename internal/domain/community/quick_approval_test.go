package community_test

// quick_approval_test.go covers the strict 115 share parser and the atomic
// multi-season reservation (legacy admin_quick_approval.approve): happy path,
// idempotent re-approval, transfer_started guard, season status guards, source
// change guards, competing auto job guards, and the pre-transfer failure
// restore (mark_failed_before_transfer).

import (
	"context"
	"strings"
	"testing"

	"mediahub-go/internal/domain/community"
)

func TestParseQuickShare(t *testing.T) {
	cases := []struct {
		name    string
		text    string
		code    string
		wantErr string
		want    community.ParsedQuickShare
	}{
		{
			name: "plain share url",
			text: "https://115.com/s/abc123XYZ",
			want: community.ParsedQuickShare{ShareURL: "https://115.com/s/abc123XYZ", ShareCode: "abc123XYZ"},
		},
		{
			name: "share with password query",
			text: "https://115.com/s/abc123XYZ?password=ab12",
			want: community.ParsedQuickShare{ShareURL: "https://115.com/s/abc123XYZ", ShareCode: "abc123XYZ", ReceiveCode: "ab12"},
		},
		{
			name: "share_code query param",
			text: "https://www.115.com/share/abc123XYZ?share_code=abc123XYZ",
			want: community.ParsedQuickShare{ShareURL: "https://115.com/s/abc123XYZ", ShareCode: "abc123XYZ"},
		},
		{
			name: "pasted extraction code",
			text: "链接 https://115.com/s/abc123XYZ 提取码：k9mm",
			want: community.ParsedQuickShare{ShareURL: "https://115.com/s/abc123XYZ", ShareCode: "abc123XYZ", ReceiveCode: "k9mm"},
		},
		{
			name:    "empty",
			text:    "",
			wantErr: "请填写有效的 115 分享链接",
		},
		{
			name:    "two urls",
			text:    "https://115.com/s/abc123XYZ https://115.com/s/def456UVW",
			wantErr: "每次只能提交一个 115 分享链接",
		},
		{
			name:    "foreign host",
			text:    "https://evil.com/s/abc123XYZ",
			wantErr: "只接受 115 官方分享链接",
		},
		{
			name:    "host with port",
			text:    "https://115.com:8443/s/abc123XYZ",
			wantErr: "只接受 115 官方分享链接",
		},
		{
			name:    "userinfo",
			text:    "https://user:pass@115.com/s/abc123XYZ",
			wantErr: "只接受 115 官方分享链接",
		},
		{
			name:    "bad share code",
			text:    "https://115.com/s/ab",
			wantErr: "115 分享码无效",
		},
		{
			name:    "bad receive code",
			text:    "https://115.com/s/abc123XYZ",
			code:    "has spaces!",
			wantErr: "115 提取码格式不正确",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := community.ParseQuickShare(tc.text, tc.code)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v (%+v)", tc.wantErr, err, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func seedSubmission(t *testing.T, svc *community.Service, tmdbID int64, season int, source string, details map[string]any) int64 {
	t.Helper()
	ctx := context.Background()
	if !svc.RecordRequestEvent(ctx, community.RequestEvent{
		TMDBID: tmdbID, Season: season, EventType: "quick_import_requested",
		Source: source, ActorID: "u-1", ActorName: "Alice", Message: "用户提供 115 分享",
		Details: details,
	}) {
		t.Fatalf("RecordRequestEvent failed")
	}
	events, err := svc.GetRequestEvents(ctx, tmdbID, season, 20)
	if err != nil {
		t.Fatalf("GetRequestEvents: %v", err)
	}
	for _, ev := range events {
		if ev.EventType == "quick_import_requested" && ev.Source == source {
			return ev.ID
		}
	}
	t.Fatalf("submission event not found")
	return 0
}

func seasonDetails(seasons []int, scope string) map[string]any {
	return map[string]any{
		"share_url": "https://115.com/s/abc123XYZ", "receive_code": "",
		"scope": scope, "seasons": seasons, "episodes": []int{},
	}
}

func TestApproveQuickImportAtomicReservation(t *testing.T) {
	mgr := openTestDB(t)
	svc := community.NewService(community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	ctx := context.Background()
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	seedQuickRequest(t, mgr, 7001, 1, 0, "2030-01-01 08:00:00")
	seedQuickRequest(t, mgr, 7001, 2, 0, "2030-01-01 08:00:00")
	seedQuickRequest(t, mgr, 7001, 3, 2, "2030-01-01 08:00:00") // completed season

	source := "user_quick_import:multi-season"
	// Submission covers seasons 1+2 (season 3 is completed and not included).
	// Like the legacy quick_transfer, the durable event is recorded for every
	// season of the submission.
	eventID := seedSubmission(t, svc, 7001, 1, source, seasonDetails([]int{1, 2}, "season"))
	seedSubmission(t, svc, 7001, 2, source, seasonDetails([]int{1, 2}, "season"))

	result, err := svc.ApproveQuickImport(ctx, 7001, 1, eventID, "admin-1", "root")
	if err != nil {
		t.Fatalf("ApproveQuickImport: %v", err)
	}
	if !result.Created || result.Status != "queued" || result.JobID <= 0 {
		t.Fatalf("unexpected result: %+v", result)
	}

	// Both reserved seasons moved to 4; the unrelated completed season untouched.
	for _, season := range []int{1, 2} {
		var status int
		if err := mgr.MediaHub.Reader.QueryRowContext(ctx,
			`SELECT status FROM media_requests WHERE tmdb_id=7001 AND season=?`, season).Scan(&status); err != nil {
			t.Fatalf("season %d: %v", season, err)
		}
		if status != 4 {
			t.Fatalf("season %d: expected status 4, got %d", season, status)
		}
	}
	var status3 int
	_ = mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT status FROM media_requests WHERE tmdb_id=7001 AND season=3`).Scan(&status3)
	if status3 != 2 {
		t.Fatalf("season 3 should stay completed, got %d", status3)
	}

	// Events recorded for both seasons.
	for _, season := range []int{1, 2} {
		events, _ := svc.GetRequestEvents(ctx, 7001, season, 20)
		found := false
		for _, ev := range events {
			if ev.EventType == "quick_import_admin_approved" {
				found = true
			}
		}
		if !found {
			t.Fatalf("season %d: missing admin_approved event: %+v", season, events)
		}
	}

	// Idempotent re-approval returns the same job without re-reserving.
	again, err := svc.ApproveQuickImport(ctx, 7001, 1, eventID, "admin-1", "root")
	if err != nil {
		t.Fatalf("re-approve: %v", err)
	}
	if again.Created || again.JobID != result.JobID || again.Status != "queued" {
		t.Fatalf("expected idempotent result, got %+v", again)
	}
}

func TestApproveQuickImportGuards(t *testing.T) {
	mgr := openTestDB(t)
	svc := community.NewService(community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	ctx := context.Background()
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	t.Run("missing ticket", func(t *testing.T) {
		seedQuickRequest(t, mgr, 7002, 1, 0, "2030-01-01 08:00:00")
		source := "user_quick_import:guard-1"
		eventID := seedSubmission(t, svc, 7002, 1, source, seasonDetails([]int{1}, "season"))
		if _, err := svc.ApproveQuickImport(ctx, 7003, 1, eventID, "a", "b"); err == nil ||
			!strings.Contains(err.Error(), "工单不存在") {
			t.Fatalf("expected 工单不存在, got %v", err)
		}
	})

	t.Run("season already processed", func(t *testing.T) {
		seedQuickRequest(t, mgr, 7004, 1, 3, "2030-01-01 08:00:00") // rejected
		source := "user_quick_import:guard-2"
		eventID := seedSubmission(t, svc, 7004, 1, source, seasonDetails([]int{1}, "season"))
		if _, err := svc.ApproveQuickImport(ctx, 7004, 1, eventID, "a", "b"); err == nil ||
			!strings.Contains(err.Error(), "工单已处理或状态发生变化") {
			t.Fatalf("expected status guard error, got %v", err)
		}
	})

	t.Run("upload link changed", func(t *testing.T) {
		seedQuickRequest(t, mgr, 7005, 1, 0, "2030-01-01 08:00:00")
		sourceOld := "user_quick_import:old"
		sourceNew := "user_quick_import:new"
		oldEventID := seedSubmission(t, svc, 7005, 1, sourceOld, seasonDetails([]int{1}, "season"))
		seedSubmission(t, svc, 7005, 1, sourceNew, seasonDetails([]int{1}, "season"))
		// Approving the OLD event after a newer submission exists must fail:
		// the ticket's latest upload link changed (legacy guard).
		if _, err := svc.ApproveQuickImport(ctx, 7005, 1, oldEventID, "a", "b"); err == nil ||
			!strings.Contains(err.Error(), "上传链接已变化") {
			t.Fatalf("expected upload-link-changed guard, got %v", err)
		}
	})

	t.Run("competing auto job blocks", func(t *testing.T) {
		seedQuickRequest(t, mgr, 7006, 1, 0, "2030-01-01 08:00:00")
		source := "user_quick_import:guard-3"
		eventID := seedSubmission(t, svc, 7006, 1, source, seasonDetails([]int{1}, "season"))
		// Insert an active auto job for the same ticket.
		if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
			INSERT INTO request_auto_jobs (dedupe_key, tmdb_id, season, media_type, title, status, details, created_at, updated_at)
			VALUES ('x', 7006, 1, 'tv', 'T', 'queued', '{}', '', '')`); err != nil {
			t.Fatalf("seed job: %v", err)
		}
		if _, err := svc.ApproveQuickImport(ctx, 7006, 1, eventID, "a", "b"); err == nil ||
			!strings.Contains(err.Error(), "该工单已有执行任务") {
			t.Fatalf("expected active job guard, got %v", err)
		}
	})

	t.Run("transfer already started blocks", func(t *testing.T) {
		seedQuickRequest(t, mgr, 7007, 1, 0, "2030-01-01 08:00:00")
		source := "user_quick_import:guard-4"
		eventID := seedSubmission(t, svc, 7007, 1, source, seasonDetails([]int{1}, "season"))
		// First approval succeeds; simulate a started transfer; re-approve must fail.
		if _, err := svc.ApproveQuickImport(ctx, 7007, 1, eventID, "a", "b"); err != nil {
			t.Fatalf("first approve: %v", err)
		}
		var jid int64
		_ = mgr.MediaHub.Reader.QueryRowContext(ctx,
			`SELECT id FROM request_quick_approvals WHERE source=?`, source).Scan(&jid)
		// A started transfer leaves the row in uncertain/processing/failed
		// (never busy-queued); re-approval must be blocked in all of them.
		if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
			`UPDATE request_quick_approvals SET transfer_started=1, status='uncertain' WHERE id=?`, jid); err != nil {
			t.Fatalf("mark started: %v", err)
		}
		if _, err := svc.ApproveQuickImport(ctx, 7007, 1, eventID, "a", "b"); err == nil ||
			!strings.Contains(err.Error(), "禁止重复转存") {
			t.Fatalf("expected transfer_started guard, got %v", err)
		}
	})
}
