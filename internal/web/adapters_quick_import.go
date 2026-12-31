package web

// adapters_quick_import.go bridges the cloud115 gateway and TMDB gateway onto
// the community domain's quick-import worker interfaces (the domain defines
// narrow consumer-side interfaces; this file adapts the gateways).

import (
	"context"
	"fmt"
	"strings"
	"time"

	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/tmdb"
)

// ---------------- 115 drive adapter ----------------

// QuickImportDriveAdapter adapts cloud115.Client to community.QuickImportDrive.
type QuickImportDriveAdapter struct {
	client cloud115.Client
}

var _ community.QuickImportDrive = (*QuickImportDriveAdapter)(nil)

// NewQuickImportDriveAdapter constructs a QuickImportDriveAdapter.
func NewQuickImportDriveAdapter(client cloud115.Client) *QuickImportDriveAdapter {
	return &QuickImportDriveAdapter{client: client}
}

func (a *QuickImportDriveAdapter) Configured() bool {
	return a != nil && a.client != nil && a.client.Configured()
}

func (a *QuickImportDriveAdapter) SharePage(ctx context.Context, shareCode, receiveCode, cid string, offset, limit int) (community.QuickSharePage, error) {
	if a == nil || a.client == nil {
		return community.QuickSharePage{}, cloud115.ErrNotConfigured
	}
	result, err := a.client.GetShareSnap(ctx, cloud115.ShareSnapRequest{
		ShareCode:   shareCode,
		ReceiveCode: receiveCode,
		CID:         cid,
		Offset:      offset,
		Limit:       limit,
	})
	if err != nil {
		return community.QuickSharePage{}, err
	}
	page := community.QuickSharePage{
		Items:  make([]community.QuickShareItem, 0, len(result.Items)),
		Count:  result.Count,
		Offset: result.Offset,
	}
	for _, item := range result.Items {
		page.Items = append(page.Items, community.QuickShareItem{
			Name:   item.Name,
			FileID: item.FileID,
			CID:    item.CID,
			IsDir:  item.IsDir,
			Size:   item.Size,
		})
	}
	return page, nil
}

func (a *QuickImportDriveAdapter) ListSubfolders(ctx context.Context, cid string) ([]community.QuickFolderChild, error) {
	if a == nil || a.client == nil {
		return nil, cloud115.ErrNotConfigured
	}
	folders, err := a.client.ListFolders(ctx, cid)
	if err != nil {
		return nil, err
	}
	out := make([]community.QuickFolderChild, 0, len(folders))
	for _, f := range folders {
		out = append(out, community.QuickFolderChild{ID: f.CID, Name: f.Name, IsDir: true})
	}
	return out, nil
}

func (a *QuickImportDriveAdapter) ListFolderFiles(ctx context.Context, cid string) ([]community.QuickFolderChild, error) {
	if a == nil || a.client == nil {
		return nil, cloud115.ErrNotConfigured
	}
	entries, err := a.client.ListFiles(ctx, cid, 200)
	if err != nil {
		return nil, err
	}
	out := make([]community.QuickFolderChild, 0, len(entries))
	for _, e := range entries {
		id := e.FileID
		if e.IsDir {
			id = e.CID
		}
		out = append(out, community.QuickFolderChild{ID: id, Name: e.Name, IsDir: e.IsDir})
	}
	return out, nil
}

func (a *QuickImportDriveAdapter) CreateFolder(ctx context.Context, name, parentCID string) (string, error) {
	if a == nil || a.client == nil {
		return "", cloud115.ErrNotConfigured
	}
	return a.client.CreateFolder(ctx, name, parentCID)
}

func (a *QuickImportDriveAdapter) TransferShare(ctx context.Context, req community.QuickTransferRequest) (community.QuickTransferResult, error) {
	if a == nil || a.client == nil {
		return community.QuickTransferResult{}, cloud115.ErrNotConfigured
	}
	result, err := a.client.TransferShare(cloud115.WithTransferSource(ctx, "quick_import"), cloud115.TransferShareRequest{
		ShareCode:   req.ShareCode,
		ReceiveCode: req.ReceiveCode,
		TargetCID:   req.TargetCID,
	})
	if err != nil {
		return community.QuickTransferResult{}, err
	}
	return community.QuickTransferResult{OK: result.OK, Message: result.Message}, nil
}

// ---------------- TMDB season counter adapter ----------------

// TMDBSeasonCounterAdapter supplies per-season episode counts (legacy
// get_tv_details seasons[].episode_count) for quick-import completeness checks.
type TMDBSeasonCounterAdapter struct {
	client tmdb.Client
	nowFn  func() time.Time
	loc    *time.Location
}

var _ community.TMDBSeasonCounter = (*TMDBSeasonCounterAdapter)(nil)

// NewTMDBSeasonCounterAdapter constructs a TMDBSeasonCounterAdapter.
func NewTMDBSeasonCounterAdapter(client tmdb.Client) *TMDBSeasonCounterAdapter {
	return &TMDBSeasonCounterAdapter{
		client: client,
		nowFn:  time.Now,
		loc:    shanghaiLocation(),
	}
}

func shanghaiLocation() *time.Location {
	if loc, err := time.LoadLocation("Asia/Shanghai"); err == nil && loc != nil {
		return loc
	}
	return time.FixedZone("Asia/Shanghai", 8*3600)
}

func (a *TMDBSeasonCounterAdapter) SeasonEpisodeCounts(ctx context.Context, tmdbID int64) (map[int]int, error) {
	if a == nil || a.client == nil || !a.client.Configured() || tmdbID <= 0 {
		return nil, nil
	}
	detail, err := a.client.GetTV(ctx, int(tmdbID))
	if err != nil || detail == nil {
		return nil, err
	}
	counts := make(map[int]int, len(detail.Seasons))
	for _, season := range detail.Seasons {
		if season.SeasonNumber > 0 && season.EpisodeCount > 0 {
			counts[season.SeasonNumber] = season.EpisodeCount
		}
	}
	if len(counts) == 0 {
		return nil, nil
	}
	return counts, nil
}

// TVSeasonProgress fetches TMDB series status + season episode air-date metadata
// for ongoing-series follow tracking.
func (a *TMDBSeasonCounterAdapter) TVSeasonProgress(ctx context.Context, tmdbID int64, season int) (*community.TVSeasonProgress, error) {
	return a.tvSeasonProgress(ctx, tmdbID, season, false)
}

func (a *TMDBSeasonCounterAdapter) tvSeasonProgress(ctx context.Context, tmdbID int64, season int, strict bool) (*community.TVSeasonProgress, error) {
	if a == nil || a.client == nil || !a.client.Configured() || tmdbID <= 0 {
		return nil, nil
	}
	if season <= 0 {
		season = 1
	}
	detail, err := a.client.GetTV(ctx, int(tmdbID))
	if err != nil || detail == nil {
		return nil, err
	}
	status := strings.TrimSpace(detail.Status)
	isEnded := strings.EqualFold(status, "Ended") || strings.EqualFold(status, "Canceled") || strings.EqualFold(status, "Cancelled")
	planned := 0
	maxSeason := 0
	for _, s := range detail.Seasons {
		if s.SeasonNumber > maxSeason {
			maxSeason = s.SeasonNumber
		}
		if planned == 0 && s.SeasonNumber == season && s.EpisodeCount > 0 {
			planned = s.EpisodeCount
		}
	}
	out := &community.TVSeasonProgress{
		SeriesStatus:   status,
		SeasonNumber:   season,
		TotalEpisodes:  planned,
		IsEnded:        isEnded,
		IsLatestSeason: maxSeason == 0 || season >= maxSeason,
	}
	sd, sErr := a.client.GetTVSeason(ctx, int(tmdbID), season)
	if strict {
		if sErr != nil {
			return nil, fmt.Errorf("查询 TMDB 季集详情：%w", sErr)
		}
		if sd == nil || len(sd.Episodes) == 0 {
			return nil, fmt.Errorf("TMDB 未返回第 %d 季的集数详情", season)
		}
	}
	if sErr == nil && sd != nil && len(sd.Episodes) > 0 {
		if len(sd.Episodes) > out.TotalEpisodes {
			out.TotalEpisodes = len(sd.Episodes)
		}
		now := time.Now()
		if a.nowFn != nil {
			now = a.nowFn()
		}
		loc := a.loc
		if loc == nil {
			loc = shanghaiLocation()
		}
		aired := make([]int, 0, len(sd.Episodes))
		for _, ep := range sd.Episodes {
			if ep.EpisodeNumber <= 0 {
				continue
			}
			airDate := strings.TrimSpace(ep.AirDate)
			if airDate == "" && out.IsEnded {
				aired = append(aired, ep.EpisodeNumber)
				continue
			}
			if !community.EpisodeAirDateEligible(airDate, now, loc) {
				out.HasFutureEpisodes = true
				continue
			}
			aired = append(aired, ep.EpisodeNumber)
		}
		out.AiredEpisodes = aired
	}
	return out, nil
}
