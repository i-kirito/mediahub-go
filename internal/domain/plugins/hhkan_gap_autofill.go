package plugins

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
)

const hhkanGapProbeLimit = 8

// HHKanGapSource uses only stable vod and magnet IDs, since the interactive plugin
// shares its index-based result cache with other callers.
func (s *Service) HHKanGapSource(ctx context.Context) (resources.HHKanGapSearch, error) {
	enabled, err := s.HHKanEnabled(ctx)
	if errors.Is(err, ErrPluginDisabled) {
		return nil, nil
	}
	if err != nil || !enabled {
		return nil, err
	}
	if s.IsCloud115DryRun(ctx) || s.configBool(ctx, "hhkan", "offline_dry_run", false) {
		return nil, nil
	}
	return s.searchHHKanGap, nil
}

func (s *Service) searchHHKanGap(ctx context.Context, title string, year int) (resources.HHKanGapCatalog, error) {
	probeMax := min(s.hhkanProbeMax(ctx), hhkanGapProbeLimit)
	catalog := resources.HHKanGapCatalog{ProbeMax: probeMax, AllowPack: s.configBool(ctx, "hhkan", "allow_whole_season", false)}
	res, err := s.HHKanSearch(ctx, title, min(s.hhkanDefaultLimit(ctx), 50))
	if err != nil {
		return catalog, err
	}
	items, _ := res["items"].([]HHKanSearchItem)
	seenVod := map[string]bool{}
	var probeErr error
	for _, item := range items {
		if item.VodID == "" || seenVod[item.VodID] || !resources.HHKanCardMatches(title, item.Title, item.Type, item.Year, year) {
			continue
		}
		if len(seenVod) >= probeMax {
			break
		}
		seenVod[item.VodID] = true
		if err := ctx.Err(); err != nil {
			return catalog, err
		}
		bt, err := s.HHKanBTByVod(ctx, item.VodID)
		if err != nil {
			probeErr = err
			continue
		}
		if !bt.HasBT {
			continue
		}
		for _, entry := range bt.Items {
			if entry.MagnetID == "" {
				continue
			}
			release, ok := resources.ParseHHKanGapRelease(title, item.Title, item.Year, entry.Name, year)
			if !ok {
				continue
			}
			release.MagnetID = entry.MagnetID
			release.Resolve = func(ctx context.Context) (string, string, error) {
				detail, err := s.HHKanMagnetByID(ctx, entry.MagnetID)
				name, _ := detail["name"].(string)
				link, _ := detail["magnet"].(string)
				return name, link, err
			}
			catalog.Releases = append(catalog.Releases, release)
		}
	}
	return catalog, probeErr
}

func (s *Service) TransferHHKanGap(ctx context.Context, link string) (map[string]any, error) {
	if resources.HHKanOfflineKey(link) == "" {
		return nil, resources.ErrTransferNotStarted
	}
	row, err := s.store.getRawConfig(ctx, "hhkan")
	if err != nil {
		return nil, resources.ErrTransferNotStarted
	}
	dry, _ := row.Config["offline_dry_run"].(bool)
	if s.IsCloud115DryRun(ctx) || dry {
		return map[string]any{"dry_run": true}, nil
	}
	if enabled, err := s.HHKanEnabled(ctx); err != nil || !enabled {
		return nil, resources.ErrTransferNotStarted
	}
	cloud, err := s.GetPlugin(ctx, "cloud115")
	if err != nil || !cloud.Enabled {
		return nil, resources.ErrTransferNotStarted
	}
	cid, _ := row.Config["offline_target_cid"].(string)
	cid = strings.TrimSpace(cid)
	if cid == "" || cid == "0" {
		cid, _, err = s.cloud115Target(ctx, false)
		if err != nil || cid == "" || cid == "0" {
			return nil, resources.ErrTransferNotStarted
		}
		cid, _ = s.ResolveCloud115CategoryCID(ctx, cid, "tv")
	}
	// An explicit HHKan CID is already the final intake directory, as on the plugin panel.
	res, err := s.TransferCloud115Offline(ctx, Cloud115OfflineRequest{URL: link, TargetCID: cid})
	if err == nil {
		return res, nil
	}
	reason := resources.Reason(err)
	if errors.Is(err, cloud115.ErrOfflineQuotaExhausted) {
		reason = resources.QuotaExhausted
	} else if errors.Is(err, cloud115.ErrRiskControl) || isRateLimitErr(err) {
		reason = resources.RateLimited
	}
	if errors.Is(err, resources.ErrTransferNotStarted) || errors.Is(err, cloud115.ErrOfflineNotSubmitted) ||
		errors.Is(err, ErrPluginDisabled) || errors.Is(err, ErrDependencyNotConfigured) ||
		errors.Is(err, ErrInvalidArgument) || errors.Is(err, cloud115.ErrNotConfigured) || errors.Is(err, cloud115.ErrInvalidArgument) {
		return nil, fmt.Errorf("%w: %w", resources.ErrTransferNotStarted, reason)
	}
	return nil, reason
}
