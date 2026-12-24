package community

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/gateway/emby"
)

type miniAppFBZRequestsGateway interface {
	ListFBZRequests(ctx context.Context, statusFilter string) ([]emby.FBZRequest, error)
	FBZAdminRequestReadCall(ctx context.Context, reqPath string) (int, []byte, error)
	FBZUserRequestCall(ctx context.Context, username, password, method, reqPath string, payload any) (int, []byte, error)
}

var miniAppFBZReqIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)

func (s *Service) resolveMiniAppFBZRequestsGateway() miniAppFBZRequestsGateway {
	if s == nil {
		return nil
	}
	if gw, ok := s.botEmby.(miniAppFBZRequestsGateway); ok && s.botEmby.Configured() {
		return gw
	}
	if gw, ok := s.embyAdmin.(miniAppFBZRequestsGateway); ok && s.embyAdmin.Configured() {
		return gw
	}
	return nil
}

func (s *Service) handleMiniAppBotFBZRequestsPolicy(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	gw := s.resolveMiniAppFBZRequestsGateway()
	if gw == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "service_unavailable", "媒体服务器尚未配置")
		return
	}
	ctx := r.Context()
	ident := s.resolveMiniAppBindingInfo(ctx, p)

	var password string
	if r.Method == http.MethodPost {
		var body struct {
			Password string `json:"password"`
		}
		_ = decodeOptionalJSON(r, &body)
		password = body.Password
	}

	// Prefer user-scoped live quota when password is provided (ephemeral zero-footprint).
	if password != "" {
		code, raw, err := gw.FBZUserRequestCall(ctx, ident.EmbyUsername, password, http.MethodGet, "/api/requests/policy/public", nil)
		if err != nil {
			writeMiniAppCloud115UpstreamError(w, err)
			return
		}
		writeMiniAppCloud115RawProxy(w, code, raw, map[string]any{"zeroFootprint": true})
		return
	}

	// Admin API zero-login path (works even at 3/3 devices and cold start).
	if code, raw, err := gw.FBZAdminRequestReadCall(ctx, "/api/requests/policy/public"); err == nil && code >= 200 && code < 300 {
		writeMiniAppCloud115RawProxy(w, code, raw, map[string]any{"zeroFootprint": true, "source": "admin_api"})
		return
	}
	if code, raw, err := gw.FBZAdminRequestReadCall(ctx, "/api/admin/requests/policy"); err == nil && code >= 200 && code < 300 {
		writeMiniAppCloud115RawProxy(w, code, raw, map[string]any{"zeroFootprint": true, "source": "admin_api"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":       false,
		"zeroFootprint": true,
		"source":        "fallback",
	})
}

func (s *Service) handleMiniAppBotFBZRequestsSearch(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	gw := s.resolveMiniAppFBZRequestsGateway()
	if gw == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "service_unavailable", "媒体服务器尚未配置")
		return
	}

	var (
		q         string
		mediaType string
		limit     int
		password  string
	)
	if r.Method == http.MethodPost {
		var body struct {
			Q         string `json:"q"`
			MediaType string `json:"mediaType"`
			Limit     int    `json:"limit"`
			Password  string `json:"password"`
		}
		_ = decodeOptionalJSON(r, &body)
		q = strings.TrimSpace(body.Q)
		mediaType = strings.TrimSpace(body.MediaType)
		limit = body.Limit
		password = body.Password
	}
	if q == "" {
		q = strings.TrimSpace(r.URL.Query().Get("q"))
	}
	if mediaType == "" {
		mediaType = strings.TrimSpace(r.URL.Query().Get("mediaType"))
	}
	if limit <= 0 {
		limit = parseIntQuery(r, "limit", 12)
	}
	if q == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "请输入搜索关键词")
		return
	}
	if mediaType != "movie" && mediaType != "tv" {
		mediaType = "all"
	}
	if limit < 1 || limit > 20 {
		limit = 12
	}

	params := url.Values{}
	params.Set("q", q)
	params.Set("mediaType", mediaType)
	params.Set("limit", strconv.Itoa(limit))
	reqPath := "/api/requests/discover/search?" + params.Encode()

	ctx := r.Context()
	// Try Admin API first (zero user login, zero device slots).
	if code, raw, err := gw.FBZAdminRequestReadCall(ctx, reqPath); err == nil && code >= 200 && code < 300 {
		writeMiniAppCloud115RawProxy(w, code, raw, map[string]any{"zeroFootprint": true, "source": "admin_api"})
		return
	}

	// Fallback to zero-footprint ephemeral user call when FBZ requires user token.
	if password == "" {
		writeErrorJSON(w, http.StatusBadRequest, "password_required", "请输入当前 FBZ 登录密码验证以搜索片目")
		return
	}
	ident := s.resolveMiniAppBindingInfo(ctx, p)
	code, raw, err := gw.FBZUserRequestCall(ctx, ident.EmbyUsername, password, http.MethodGet, reqPath, nil)
	if err != nil {
		writeMiniAppCloud115UpstreamError(w, err)
		return
	}
	writeMiniAppCloud115RawProxy(w, code, raw, map[string]any{"zeroFootprint": true, "source": "fbz_live"})
}

func (s *Service) handleMiniAppBotFBZRequestsList(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	gw := s.resolveMiniAppFBZRequestsGateway()
	if gw == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "service_unavailable", "媒体服务器尚未配置")
		return
	}

	scope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	if scope != "community" {
		scope = "mine"
	}
	limit := parseIntQuery(r, "limit", 50)
	if limit <= 0 || limit > 100 {
		limit = 50
	}

	ctx := r.Context()
	ident := s.resolveMiniAppBindingInfo(ctx, p)
	all, err := gw.ListFBZRequests(ctx, "")
	if err != nil {
		writeMiniAppCloud115UpstreamError(w, err)
		return
	}

	sort.SliceStable(all, func(i, j int) bool {
		return all[i].CreatedAt > all[j].CreatedAt
	})

	items := make([]map[string]any, 0, len(all))
	for _, it := range all {
		isMine := ident.EmbyUsername != "" && strings.EqualFold(strings.TrimSpace(it.RequesterUsername), strings.TrimSpace(ident.EmbyUsername))
		if scope == "mine" && !isMine {
			continue
		}
		seasons := it.SeasonNumbers
		if seasons == nil {
			seasons = []int{}
		}
		items = append(items, map[string]any{
			"id":                it.ID,
			"tmdbId":            it.TMDBID,
			"mediaType":         it.MediaType,
			"title":             it.Title,
			"originalTitle":     it.OriginalTitle,
			"year":              it.Year,
			"posterUrl":         it.PosterURL,
			"seasonNumbers":     seasons,
			"status":            it.Status,
			"voteCount":         it.VoteCount,
			"userVoted":         isMine,
			"isMine":            isMine,
			"requesterUsername": it.RequesterUsername,
			"rejectReason":      it.RejectReason,
			"createdAt":         it.CreatedAt,
		})
		if len(items) >= limit {
			break
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "success",
		"source":        "admin_api",
		"zeroFootprint": true,
		"items":         items,
	})
}

func (s *Service) handleMiniAppBotFBZRequestsSubmit(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	var rawBody map[string]any
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&rawBody); err != nil || rawBody == nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "请求参数格式错误")
		return
	}
	password, _ := rawBody["password"].(string)
	if password == "" {
		writeErrorJSON(w, http.StatusBadRequest, "password_required", "请输入当前 FBZ 登录密码验证")
		return
	}
	delete(rawBody, "password")

	mediaType, _ := rawBody["mediaType"].(string)
	title, _ := rawBody["title"].(string)
	tmdbID := anyToInt64(rawBody["tmdbId"])
	if (mediaType != "movie" && mediaType != "tv") || tmdbID <= 0 || strings.TrimSpace(title) == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "缺少有效的片名、类型或 TMDB ID")
		return
	}

	gw := s.resolveMiniAppFBZRequestsGateway()
	if gw == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "service_unavailable", "媒体服务器尚未配置")
		return
	}
	ident := s.resolveMiniAppBindingInfo(r.Context(), p)
	code, raw, err := gw.FBZUserRequestCall(r.Context(), ident.EmbyUsername, password, http.MethodPost, "/api/requests", rawBody)
	if err != nil {
		writeMiniAppCloud115UpstreamError(w, err)
		return
	}
	writeMiniAppCloud115RawProxy(w, code, raw, map[string]any{"zeroFootprint": true})
}

func (s *Service) handleMiniAppBotFBZRequestsVote(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	reqID := strings.TrimSpace(chi.URLParam(r, "id"))
	if !miniAppFBZReqIDRe.MatchString(reqID) {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的求片 ID")
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}
	if body.Password == "" {
		writeErrorJSON(w, http.StatusBadRequest, "password_required", "请输入当前 FBZ 登录密码验证")
		return
	}
	gw := s.resolveMiniAppFBZRequestsGateway()
	if gw == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "service_unavailable", "媒体服务器尚未配置")
		return
	}
	ident := s.resolveMiniAppBindingInfo(r.Context(), p)
	code, raw, err := gw.FBZUserRequestCall(r.Context(), ident.EmbyUsername, body.Password, http.MethodPost, "/api/requests/"+reqID+"/vote", map[string]any{})
	if err != nil {
		writeMiniAppCloud115UpstreamError(w, err)
		return
	}
	writeMiniAppCloud115RawProxy(w, code, raw, map[string]any{"zeroFootprint": true})
}

func (s *Service) handleMiniAppBotFBZRequestsCancel(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	reqID := strings.TrimSpace(chi.URLParam(r, "id"))
	if !miniAppFBZReqIDRe.MatchString(reqID) {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的求片 ID")
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}
	if body.Password == "" {
		writeErrorJSON(w, http.StatusBadRequest, "password_required", "请输入当前 FBZ 登录密码验证")
		return
	}
	gw := s.resolveMiniAppFBZRequestsGateway()
	if gw == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "service_unavailable", "媒体服务器尚未配置")
		return
	}
	ident := s.resolveMiniAppBindingInfo(r.Context(), p)
	code, raw, err := gw.FBZUserRequestCall(r.Context(), ident.EmbyUsername, body.Password, http.MethodDelete, "/api/requests/"+reqID, nil)
	if err != nil {
		writeMiniAppCloud115UpstreamError(w, err)
		return
	}
	writeMiniAppCloud115RawProxy(w, code, raw, map[string]any{"zeroFootprint": true})
}
