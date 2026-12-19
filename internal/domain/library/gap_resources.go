package library

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
)

type AiyingTransfers interface {
	AiyingReady(context.Context) bool
	AiyingCandidate(string) (resources.TransferCandidate, bool)
	TransferAiying(context.Context, resources.TransferCandidate) (map[string]any, error)
	IsCloud115DryRun(context.Context) bool
}

func (s *Service) AttachResourceRouter(router *resources.MultiSourceRouter, transfer AiyingTransfers) {
	s.resourceRouter, s.aiyingTransfers = router, transfer
}

func (s *Service) AttachRequestPendingMarker(fn func(context.Context, int64, int) error) {
	s.markRequestPending = fn
}

func (s *Service) ResourceSourceOrder(ctx context.Context) string {
	order := s.gapSetting(ctx, "resource_source_order", resources.DefaultOrder)
	if !resources.ValidOrder(order) {
		return resources.DefaultOrder
	}
	return order
}

func (s *Service) TransferAiyingResource(ctx context.Context, slug string, dryRun bool) (map[string]any, error) {
	return s.transferAiyingResource(ctx, slug, dryRun, false)
}

func (s *Service) transferAiyingResource(ctx context.Context, slug string, dryRun, worker bool) (map[string]any, error) {
	if s.aiyingTransfers == nil {
		return nil, errors.New("爱影转存未配置")
	}
	candidate, ok := s.aiyingTransfers.AiyingCandidate(slug)
	if !ok || !strings.HasPrefix(slug, "aiying:") {
		return nil, fmt.Errorf("%w：爱影候选已过期，请重新搜索", resources.ErrTransferNotStarted)
	}
	if dryRun || s.dryRun || s.aiyingTransfers.IsCloud115DryRun(ctx) {
		return map[string]any{"status": "success", "dry_run": true, "message": "模拟执行，未提交 115", "provider": "aiying"}, nil
	}
	s.aiyingTransferMu.Lock()
	defer s.aiyingTransferMu.Unlock()
	if ctx.Err() != nil {
		return nil, errors.New("爱影转存请求已取消")
	}
	if _, ok := s.aiyingTransfers.AiyingCandidate(slug); !ok {
		return nil, fmt.Errorf("%w：爱影候选已过期，请重新搜索", resources.ErrTransferNotStarted)
	}

	key := aiyingTransferKey(candidate)
	marks, err := s.ListTransferMarks(ctx)
	if err != nil {
		return nil, errors.New("无法检查转存标记")
	}
	for _, m := range marks {
		if m.ResourceKey != key {
			continue
		}
		if m.Status == "aiying_pending" {
			return nil, errors.New("上一次提交结果待核验，请先检查 115 与转存标记")
		}
		return map[string]any{"status": "success", "provider": "aiying", "already_transferred": true, "message": "资源已提交过 115"}, nil
	}
	mark := CreateTransferMarkRequest{
		ResourceKey: key, ResourceTitle: candidate.Title, SeriesID: candidate.Query.SeriesID,
		SeriesName: candidate.Query.Title, SeasonNumber: candidate.Season, EpisodeNumbers: candidate.Episodes,
		Status: "aiying_pending",
	}
	if _, err = s.CreateTransferMark(ctx, mark); err != nil {
		return nil, errors.New("无法保存转存标记，尚未提交 115")
	}
	response, err := s.aiyingTransfers.TransferAiying(ctx, candidate)
	// A disconnected HTTP caller cannot discard a durable successful receipt.
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if errors.Is(err, resources.ErrTransferNotStarted) {
		if deleteErr := s.DeleteTransferMark(writeCtx, key); deleteErr != nil {
			return nil, errors.New("请求尚未发送，但清理转存标记失败")
		}
		if !worker {
			return nil, errors.New("请求尚未发送，请检查 115 配置与目标目录")
		}
		return nil, resources.ErrTransferNotStarted
	}
	if err != nil {
		return nil, errors.New("115 提交结果待核验，请先检查 115 与转存标记")
	}
	if response["dry_run"] == true {
		if err = s.DeleteTransferMark(writeCtx, key); err != nil {
			return nil, errors.New("模拟执行已完成，清理临时转存标记失败")
		}
		return map[string]any{"status": "success", "dry_run": true, "message": "模拟执行，未提交 115", "provider": "aiying"}, nil
	}
	message := "已保存到 115，等待媒体入库"
	switch {
	case candidate.Kind == "ed2k" && response["submitted"] == true:
		mark.Status = "submitted"
		message = "已提交 115 离线任务，等待下载"
	case candidate.Kind == "115" && response["transferred"] == true:
		mark.Status = "transferred"
	default:
		return nil, errors.New("115 未返回明确回执，请先检查 115 与转存标记")
	}
	if worker {
		mark.Status = "autofill_" + mark.Status
	}
	if _, err = s.CreateTransferMark(writeCtx, mark); err != nil {
		return nil, errors.New("115 已确认提交，转存标记更新失败，请勿重复提交")
	}
	return map[string]any{"status": "success", "provider": "aiying", "data": map[string]any{"status": mark.Status},
		"resource_kind": candidate.Kind, "message": message, "transferred": true, "target_cid": response["target_cid"]}, nil
}

func aiyingTransferKey(candidate resources.TransferCandidate) string {
	identity := candidate.URL
	if candidate.Kind == "ed2k" {
		if fields := strings.Split(identity, "|"); len(fields) >= 6 {
			identity = strings.ToLower(fields[4])
		}
	} else if _, code, ok := strings.Cut(identity, "/s/"); ok {
		identity = code
	}
	digest := sha256.Sum256([]byte(candidate.Kind + "\x00" + identity))
	return "aiying:" + hex.EncodeToString(digest[:])
}

func (s *Service) handleAiyingGapDownload(w http.ResponseWriter, r *http.Request, slug string, dryRun bool, tmdbID int64, season int, markRequestPending bool) {
	data, err := s.TransferAiyingResource(cloud115.WithTransferSource(r.Context(), "gap_manual"), slug, dryRun)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"status": "error", "message": err.Error()})
		return
	}
	if markRequestPending && tmdbID > 0 && data["dry_run"] != true && s.markRequestPending != nil {
		if mErr := s.markRequestPending(r.Context(), tmdbID, season); mErr == nil {
			data["request_marked_waiting"] = true
		}
	}
	writeJSON(w, http.StatusOK, data)
}
