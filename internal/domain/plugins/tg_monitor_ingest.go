package plugins

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/quark"
)

var reTGPasscode = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)
var reTGPasscodeInText = regexp.MustCompile(`(?i)((?:提取码|访问码|密码|receive[_-]?code|pwd|password)\s*[:：=]?\s*)([A-Za-z0-9_-]{1,32})($|[^A-Za-z0-9_-])`)

func boundedTGExcerpt(raw string) string {
	text := []rune(strings.TrimSpace(raw))
	return string(text[:min(len(text), 240)])
}

func tgQuarkURL(raw string) *url.URL {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") ||
		!strings.EqualFold(u.Host, "pan.quark.cn") || !reTGQuarkPath.MatchString(u.EscapedPath()) {
		return nil
	}
	return u
}

// Keep credentials in the canonical share URL for replay. The diagnostics
// shown/logged by the monitor never need a separate copy of the passcode.
func tgShareLinks(msg TGChannelMessage) []string {
	pass := strings.TrimSpace(msg.Passcode)
	if !reTGPasscode.MatchString(pass) {
		pass = ""
		if m := reTGPasscodeInText.FindStringSubmatch(msg.Text); len(m) == 4 {
			pass = m[2]
		}
	}
	links := append([]string(nil), msg.ShareURLs...)
	links = append(links, strings.Fields(msg.Text)...)
	var out []string
	for _, raw := range links {
		if clean, code, current := cloud115.ParsePublicShareURL(raw); code != "" {
			if current == "" && pass != "" {
				clean += "?password=" + pass
			}
			out = append(out, clean)
		} else if u := tgQuarkURL(raw); u != nil {
			current := firstNonEmpty(u.Query().Get("password"), u.Query().Get("pwd"), u.Query().Get("receive_code"), pass)
			u.RawQuery = ""
			if reTGPasscode.MatchString(current) {
				u.RawQuery = "pwd=" + current
			}
			out = append(out, u.String())
		}
	}
	return out
}

func (s *Service) processTGIngestTarget(ctx context.Context, rec *TGMatchRecord, msg TGChannelMessage, release resources.TGRelease, strict bool) (resources.TGGapStatus, error) {
	if strict {
		msg.Title = release.Title
	}
	target, err := s.gapMatcher.FindMatchingTarget(ctx, msg)
	if err != nil {
		return "", err
	}
	if target == nil {
		target = &GapMatchTarget{Skip: true, MatchKind: "skip", ReasonCode: "no_match", Reason: "未命中求片/缺口/入库条件"}
	}
	rec.MatchKind = firstNonEmpty(target.MatchKind, rec.MatchKind)
	rec.Title, rec.TMDBID = firstNonEmpty(target.Title, rec.Title, msg.Title), firstNonEmpty(target.TMDBID, msg.TMDBID)
	if !strict {
		rec.Season, rec.Episode = target.Season, target.Episode
	}
	rec.Detail["media_type"], rec.Detail["year"] = target.MediaType, target.Year
	if target.Skip {
		rec.Status = "skip"
		rec.Detail["reason_code"], rec.Detail["reason"] = target.ReasonCode, target.Reason
		return "", nil
	}
	if target.MatchKind == "request" || target.MatchKind == "new" {
		if selected := s.tgIngestShareURL(ctx, rec.ShareURL, msg.ShareURLs); selected != "" {
			rec.ShareURL = selected
		} else {
			rec.Status = "skip"
			rec.Detail["reason_code"], rec.Detail["reason"] = "no_match", "未启用该分享来源"
			return "", nil
		}
	}
	if rec.DryRun {
		return "", nil
	}
	// A fuzzy gap match must not bypass the verified per-episode reservation,
	// even when the same post includes a season pack or a Quark link.
	if target.MatchKind != "request" && target.MatchKind != "new" {
		rec.Status = "skip"
		rec.Detail["reason_code"], rec.Detail["reason"] = "no_match", "未通过缺集单集核验"
		return "", nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strict && target.MediaType == "tv" && target.Season > 0 && target.Season != release.Season {
		rec.Status = "skip"
		rec.Detail["reason_code"], rec.Detail["reason"] = "no_match", "分享季号与求片季号不符"
		return "", nil
	}
	return s.transferTGIngestTarget(ctx, rec, target, release, strict)
}

func (s *Service) tgIngestShareURL(ctx context.Context, primary string, links []string) string {
	use115 := resources.TG115ShareCode(primary) != "" && s.configBool(ctx, tgMonitorID, "enable_115", true)
	if use115 && s.configBool(ctx, tgMonitorID, "prefer_115", true) {
		return primary
	}
	if s.configBool(ctx, tgMonitorID, "enable_quark", true) {
		for _, link := range links {
			if quark := tgQuarkURL(link); quark != nil {
				return quark.String()
			}
		}
	}
	if use115 {
		return primary
	}
	return ""
}

func (s *Service) transferTGIngestTarget(ctx context.Context, rec *TGMatchRecord, target *GapMatchTarget, release resources.TGRelease, strict bool) (resources.TGGapStatus, error) {
	quarkURL := tgQuarkURL(rec.ShareURL)
	use115 := quarkURL == nil
	if use115 && target.Episode > 0 && !strict {
		rec.Status = "skip"
		rec.Detail["reason_code"], rec.Detail["reason"] = "no_match", "单集分享缺少可核验的剧名及季集号"
		return "", nil
	}
	if use115 && strict {
		if titleKey := resources.TGTitleKey(target.Title); titleKey != "" {
			if resources.TGTitleKey(release.Title) != titleKey {
				rec.Status = "skip"
				rec.Detail["reason_code"], rec.Detail["reason"] = "no_match", "分享剧名与已核验剧名不符"
				return "", nil
			}
			release.Title = target.Title
		}
	}
	if rec.DryRun || s.IsCloud115DryRun(ctx) || (use115 && (s.cloud115 == nil || !s.cloud115.Configured())) {
		return resources.TGGapDeferred, nil
	}
	cid := strings.TrimSpace(s.configString(ctx, tgMonitorID, "target_cid", ""))
	if cid == "" || cid == "0" {
		var err error
		cid, _, err = s.cloud115Target(ctx, false)
		if err != nil || cid == "" || cid == "0" {
			return resources.TGGapDeferred, nil
		}
	}
	if use115 {
		drive, err := s.GetPlugin(ctx, "cloud115")
		if err != nil || !drive.Enabled {
			return resources.TGGapDeferred, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Persist the submission before calling either gateway. If the process
	// stops after the request, a later scan cannot unknowingly resubmit it.
	pending := *rec
	pending.Status = "transfer_pending"
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	err := s.store.saveTGMatch(writeCtx, pending)
	cancel()
	if err != nil {
		return "", err
	}
	if !use115 {
		live := false
		job, err := s.SubmitQuark115Job(ctx, QuarkSubmitRequest{
			ShareURL: rec.ShareURL, Passcode: quarkURL.Query().Get("pwd"), TargetCID: cid, SeriesName: rec.Title, DryRun: &live,
		})
		if job.ID != "" {
			rec.Detail["quark_job_id"] = job.ID
		}
		if err == nil && job.Status == "completed" && job.ProcessedItems > 0 {
			return resources.TGGapTransferred, nil
		}
		if job.ProcessedItems > 0 {
			return resources.TGGapPending, nil
		}
		// Item-level throttling is recorded on the job even when SubmitQuark115Job returns nil.
		if s.quark == nil || !s.quark.Configured() || errors.Is(err, quark.ErrNotConfigured) ||
			errors.Is(err, ErrPluginDisabled) || errors.Is(err, ErrDependencyNotConfigured) ||
			errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
			isRateLimitErr(err) || isRateLimitErr(errors.New(job.LastError)) {
			return resources.TGGapDeferred, nil
		}
		return resources.TGGapFailed, nil
	}
	resolveTarget := func(ctx context.Context) string {
		categoryCID, _ := s.ResolveCloud115CategoryCID(ctx, cid, target.MediaType)
		if tmdbID, err := strconv.ParseInt(rec.TMDBID, 10, 64); err == nil && tmdbID > 0 && ctx.Err() == nil {
			categoryCID, _ = s.ResolveCloud115TMDBFolderCID(ctx, categoryCID, rec.Title, target.Year, tmdbID)
		}
		return categoryCID
	}
	var receivedCID string
	if strict {
		drive, ok := s.cloud115.(interface {
			TransferVerifiedTGShare(context.Context, resources.TGRelease, TGTransferTarget) (string, error)
		})
		if !ok {
			return resources.TGGapDeferred, nil
		}
		receivedCID, err = drive.TransferVerifiedTGShare(ctx, release, resolveTarget)
	} else {
		drive, ok := s.cloud115.(interface {
			TransferTGWholeShare(context.Context, string, TGTransferTarget) (string, error)
		})
		if !ok {
			return resources.TGGapDeferred, nil
		}
		receivedCID, err = drive.TransferTGWholeShare(ctx, rec.ShareURL, resolveTarget)
	}
	if errors.Is(err, resources.ErrTransferNotStarted) {
		if errors.Is(err, resources.TGShareInvalid) || errors.Is(err, resources.NoMatch) {
			return resources.TGGapFailed, nil
		}
		return resources.TGGapDeferred, nil
	}
	if err != nil {
		return resources.TGGapPending, nil
	}
	rec.Detail["target_cid"] = receivedCID
	return resources.TGGapTransferred, nil
}
