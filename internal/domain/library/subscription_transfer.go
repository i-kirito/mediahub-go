package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"mediahub-go/internal/domain/resources"
)

var ErrSubscriptionTransferReserved = errors.New("该资源或目标集数已提交 115，等待入库核对")

// WithSubscriptionTransfer serializes subscription writes with the gap worker
// and journals the canonical resource identity before an unlock or transfer.
func (s *Service) WithSubscriptionTransfer(ctx context.Context, mark GapTransferMark, tmdbID int64, aliases []string,
	send func(context.Context, func(string, []string) error) (submitted, definitelyUnsent bool, err error)) error {
	if !s.ownsGapRunSlot(ctx) {
		root, release, err := s.beginGapAutoFillRun()
		if err != nil {
			return fmt.Errorf("%w: 缺集补齐正在使用 115 转存通道", resources.ErrTransferNotStarted)
		}
		defer release()
		runCtx, cancel := context.WithCancel(context.WithValue(ctx, gapRunSlotKey{}, root.Value(gapRunSlotKey{})))
		defer cancel()
		stop := context.AfterFunc(root, cancel)
		defer stop()
		ctx = runCtx
	}

	previous, extraHeld, err := s.reserveSubscriptionTransfer(ctx, mark, tmdbID, aliases)
	if err != nil {
		return err
	}
	held := map[string]*GapTransferMark{mark.ResourceKey: previous}
	for _, aliasKey := range extraHeld {
		if _, exists := held[aliasKey]; !exists {
			held[aliasKey] = nil
		}
	}
	reserveResolved := func(key string, aliases []string) error {
		if _, exists := held[key]; exists {
			return nil
		}
		resolved := mark
		resolved.ResourceKey = key
		prev, extra, err := s.reserveSubscriptionTransfer(ctx, resolved, tmdbID, aliases)
		if err == nil {
			held[key] = prev
			for _, aliasKey := range extra {
				if _, exists := held[aliasKey]; !exists {
					held[aliasKey] = nil
				}
			}
		}
		return err
	}
	submitted, definitelyUnsent, sendErr := send(ctx, reserveResolved)
	writeCtx, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelWrite()
	for key, previous := range held {
		var finalizeErr error
		if definitelyUnsent {
			if previous == nil {
				_, finalizeErr = s.dbWriter.ExecContext(writeCtx, "DELETE FROM gap_transfer_marks WHERE resource_key = ? AND status = 'subscription_pending'", key)
			} else {
				finalizeErr = writeGapTransferMark(writeCtx, s.dbWriter, *previous)
			}
			if strings.HasPrefix(key, "hhkan:") {
				_, delErr := s.dbWriter.ExecContext(writeCtx, "DELETE FROM gap_hhkan_submissions WHERE resource_key = ?", key)
				finalizeErr = errors.Join(finalizeErr, delErr)
			}
		} else if submitted {
			_, finalizeErr = s.dbWriter.ExecContext(writeCtx, "UPDATE gap_transfer_marks SET status = 'subscription_waiting', updated_at = ? WHERE resource_key = ?",
				s.nowFn().UTC().Format(time.RFC3339Nano), key)
		}
		err = errors.Join(err, finalizeErr)
	}
	return errors.Join(sendErr, err)
}

func (s *Service) reserveSubscriptionTransfer(ctx context.Context, mark GapTransferMark, tmdbID int64, aliases []string) (*GapTransferMark, []string, error) {
	if mark.ResourceKey == "" {
		return nil, nil, resources.ErrTransferNotStarted
	}
	tx, err := s.dbWriter.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	if mark.SeriesID == "" && tmdbID > 0 && mark.SeasonNumber > 0 {
		id := strconv.FormatInt(tmdbID, 10)
		mark.SeriesID = "tmdb:" + id
		if err := tx.QueryRowContext(ctx, `SELECT series_id FROM gap_records WHERE tmdb_id = ? AND season_number = ? LIMIT 1`,
			id, mark.SeasonNumber).Scan(&mark.SeriesID); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, nil, err
		}
	}
	keys := append([]string{mark.ResourceKey}, aliases...)
	var prev *GapTransferMark
	for _, key := range keys {
		if key == "" {
			continue
		}
		var existing GapTransferMark
		var episodes string
		err := tx.QueryRowContext(ctx, `SELECT resource_key, resource_title, series_id, series_name, season_number, episode_numbers_json,
			status, response_json, created_at, updated_at FROM gap_transfer_marks WHERE resource_key = ? AND status != 'failed'`, key).
			Scan(&existing.ResourceKey, &existing.ResourceTitle, &existing.SeriesID, &existing.SeriesName, &existing.SeasonNumber,
				&episodes, &existing.Status, &existing.ResponseJSON, &existing.CreatedAt, &existing.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal([]byte(episodes), &existing.EpisodeNumbers); err != nil {
			return nil, nil, err
		}
		mutable := !strings.HasPrefix(key, "hhkan:") && !strings.HasPrefix(key, "unlock:") && existing.Status != "subscription_pending"
		if !mutable || len(existing.EpisodeNumbers) == 0 || len(mark.EpisodeNumbers) == 0 ||
			slices.ContainsFunc(mark.EpisodeNumbers, func(ep int) bool { return slices.Contains(existing.EpisodeNumbers, ep) }) {
			return nil, nil, ErrSubscriptionTransferReserved
		}
		if key == mark.ResourceKey {
			prev = &existing
			mark.EpisodeNumbers = mergeGapEpisodeNumbers(existing.EpisodeNumbers, mark.EpisodeNumbers)
		}
	}
	var hhkanReserved int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM gap_hhkan_submissions WHERE resource_key = ?", mark.ResourceKey).Scan(&hhkanReserved); err != nil {
		return nil, nil, err
	}
	if hhkanReserved > 0 {
		return nil, nil, ErrSubscriptionTransferReserved
	}
	if strings.HasPrefix(mark.ResourceKey, "hhkan:") && len(mark.EpisodeNumbers) > 1 && mark.SeriesID != "" && mark.SeasonNumber > 0 {
		res, err := tx.ExecContext(ctx, `INSERT INTO gap_hhkan_submissions (resource_key, series_id, season_number, is_pack)
			VALUES (?, ?, ?, 1) ON CONFLICT DO NOTHING`, mark.ResourceKey, mark.SeriesID, mark.SeasonNumber)
		if err != nil {
			return nil, nil, err
		}
		if rowsAffected, rErr := res.RowsAffected(); rErr != nil || rowsAffected == 0 {
			return nil, nil, ErrSubscriptionTransferReserved
		}
	}
	now := s.nowFn().UTC().Format(time.RFC3339Nano)
	mark.CreatedAt, mark.UpdatedAt, mark.Status, mark.ResponseJSON = now, now, "subscription_pending", "{}"
	if err := writeGapTransferMark(ctx, tx, mark); err != nil {
		return nil, nil, err
	}
	var persistedAliases []string
	if strings.HasPrefix(mark.ResourceKey, "hhkan:") {
		seenAlias := map[string]bool{mark.ResourceKey: true}
		for _, alias := range aliases {
			alias = strings.TrimSpace(alias)
			if !strings.HasPrefix(alias, "hhkan:mid:") || seenAlias[alias] {
				continue
			}
			seenAlias[alias] = true
			aliasMark := mark
			aliasMark.ResourceKey = alias
			if err := writeGapTransferMark(ctx, tx, aliasMark); err != nil {
				return nil, nil, err
			}
			persistedAliases = append(persistedAliases, alias)
		}
	}
	return prev, persistedAliases, tx.Commit()
}
