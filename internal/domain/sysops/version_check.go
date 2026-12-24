package sysops

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	defaultUpdateCheckRepo  = "i-kirito/mediahub-go"
	defaultUpdateCheckImage = "ikirito/mediahub"
	updateCheckCacheTTL     = 10 * time.Minute
	updateCheckHTTPTimeout  = 12 * time.Second
	dockerHubAuthTokenURL   = "https://auth.docker.io/token"
	dockerHubRegistryBase   = "https://registry-1.docker.io"
	dockerHubTagsPageBase   = "https://hub.docker.com/r"
)

var semverTokenRe = regexp.MustCompile(`^v?(\d+(?:\.\d+)*)(?:[-+].*)?$`)

// WithUpdateCheckProxy configures the HTTP proxy used by the cloud version check.
func WithUpdateCheckProxy(proxy string) Option {
	return func(s *Service) { s.updateCheckProxy = strings.TrimSpace(proxy) }
}

// WithUpdateCheckRepo overrides the GitHub repository used for changelog lookups.
func WithUpdateCheckRepo(repo string) Option {
	return func(s *Service) {
		if trimmed := strings.TrimSpace(repo); trimmed != "" {
			s.updateCheckRepo = trimmed
		}
	}
}

// WithUpdateCheckImage overrides the Docker Hub image used for version checks.
func WithUpdateCheckImage(image string) Option {
	return func(s *Service) {
		if trimmed := strings.TrimSpace(image); trimmed != "" {
			s.updateCheckImage = trimmed
		}
	}
}

// WithUpdateCheckGitHubToken supplies an optional GitHub token so private
// repositories can still return the remote CHANGELOG.md.
func WithUpdateCheckGitHubToken(token string) Option {
	return func(s *Service) { s.updateCheckGitHubToken = strings.TrimSpace(token) }
}

func (s *Service) updateCheckHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if proxy := strings.TrimSpace(s.updateCheckProxy); proxy != "" {
		if parsed, err := url.Parse(proxy); err == nil && parsed.Scheme != "" {
			transport.Proxy = http.ProxyURL(parsed)
		}
	}
	return &http.Client{Transport: transport, Timeout: updateCheckHTTPTimeout}
}

func (s *Service) updateCheckRepoName() string {
	if s == nil || strings.TrimSpace(s.updateCheckRepo) == "" {
		return defaultUpdateCheckRepo
	}
	return strings.TrimSpace(s.updateCheckRepo)
}

func (s *Service) updateCheckImageName() string {
	if s == nil || strings.TrimSpace(s.updateCheckImage) == "" {
		return defaultUpdateCheckImage
	}
	return strings.TrimSpace(s.updateCheckImage)
}

func (s *Service) dockerHubToken(ctx context.Context, client *http.Client, image string) (string, error) {
	tokenReq, err := http.NewRequestWithContext(ctx, http.MethodGet, dockerHubAuthTokenURL+"?service=registry.docker.io&scope=repository:"+image+":pull", nil)
	if err != nil {
		return "", err
	}
	tokenReq.Header.Set("User-Agent", "MediaHub-Go")
	tokenResp, err := client.Do(tokenReq)
	if err != nil {
		return "", err
	}
	defer tokenResp.Body.Close()
	if tokenResp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Docker Hub 鉴权 HTTP %d", tokenResp.StatusCode)
	}
	var tokenPayload struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(tokenResp.Body, 1<<20)).Decode(&tokenPayload); err != nil || strings.TrimSpace(tokenPayload.Token) == "" {
		return "", fmt.Errorf("Docker Hub 鉴权响应无效")
	}
	return tokenPayload.Token, nil
}

func (s *Service) currentAppVersionLabel() string {
	raw, _ := s.loadChangelogMarkdown()
	if entries := parseChangelogMarkdown(raw); len(entries) > 0 && strings.TrimSpace(entries[0].Version) != "" {
		return normalizeVersionLabel(entries[0].Version)
	}
	return normalizeVersionLabel(defaultAppVersion)
}

func normalizeVersionLabel(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if !strings.HasPrefix(v, "v") {
		return "v" + v
	}
	return v
}

func (s *Service) handleSystemVersionCheck(w http.ResponseWriter, r *http.Request) {
	refresh := parseBoolQuery(r.URL.Query().Get("refresh")) || parseBoolQuery(r.URL.Query().Get("force"))
	result, err := s.SystemVersionCheck(r.Context(), refresh)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":          "error",
			"success":         false,
			"current_version": s.currentAppVersionLabel(),
			"message":         err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// SystemVersionCheck compares the running version against the latest Docker Hub
// tag and returns the remote changelog entry when available. Results are cached
// for updateCheckCacheTTL unless refresh is true.
func (s *Service) SystemVersionCheck(ctx context.Context, refresh bool) (map[string]any, error) {
	if s == nil {
		return nil, fmt.Errorf("sysops service unavailable")
	}
	s.updateCheckMu.Lock()
	if !refresh && s.updateCheckResult != nil && s.nowFn().Sub(s.updateCheckAt) < updateCheckCacheTTL {
		cached := s.updateCheckResult
		s.updateCheckMu.Unlock()
		out := cloneAnyMap(cached)
		out["cached"] = true
		return out, nil
	}
	s.updateCheckMu.Unlock()

	current := s.currentAppVersionLabel()
	image := s.updateCheckImageName()
	repo := s.updateCheckRepoName()
	latest, err := s.fetchLatestDockerHubVersion(ctx, image)
	if err != nil {
		return nil, err
	}
	release := s.fetchGitHubChangelogEntry(ctx, repo, latest)
	if release == nil {
		release = s.fetchDockerHubChangelogLabel(ctx, image, latest)
	}
	updateAvailable := compareVersionLabels(latest, current) > 0
	tagsURL := fmt.Sprintf("%s/%s/tags", dockerHubTagsPageBase, image)

	result := map[string]any{
		"status":           "success",
		"success":          true,
		"current_version":  current,
		"latest_version":   normalizeVersionLabel(latest),
		"update_available": updateAvailable,
		"source":           "dockerhub",
		"image":            image,
		"repo":             repo,
		"release_url":      tagsURL,
		"checked_at":       s.nowFn().UTC().Format(time.RFC3339),
		"cached":           false,
		"release":          release,
		"message":          "已是最新版本 " + current,
	}
	if release != nil {
		if url, ok := release["release_url"].(string); ok && url != "" {
			result["release_url"] = url
		}
	}
	if updateAvailable {
		result["message"] = fmt.Sprintf("发现新版本 %s，当前 %s", normalizeVersionLabel(latest), current)
	}

	s.updateCheckMu.Lock()
	s.updateCheckResult = cloneAnyMap(result)
	s.updateCheckAt = s.nowFn()
	s.updateCheckMu.Unlock()
	return result, nil
}

func (s *Service) fetchLatestDockerHubVersion(ctx context.Context, image string) (string, error) {
	client := s.updateCheckHTTPClient()
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, updateCheckHTTPTimeout)
	defer cancel()

	token, err := s.dockerHubToken(ctx, client, image)
	if err != nil {
		return "", fmt.Errorf("获取云端版本失败: %w", err)
	}

	listReq, err := http.NewRequestWithContext(ctx, http.MethodGet, dockerHubRegistryBase+"/v2/"+image+"/tags/list", nil)
	if err != nil {
		return "", err
	}
	listReq.Header.Set("Authorization", "Bearer "+token)
	listReq.Header.Set("User-Agent", "MediaHub-Go")
	listResp, err := client.Do(listReq)
	if err != nil {
		return "", fmt.Errorf("获取云端版本失败: %w", err)
	}
	defer listResp.Body.Close()
	if listResp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("获取云端版本失败: Docker Hub HTTP %d", listResp.StatusCode)
	}
	var payload struct {
		Tags []string `json:"tags"`
	}
	if err := json.NewDecoder(io.LimitReader(listResp.Body, 2<<20)).Decode(&payload); err != nil {
		return "", fmt.Errorf("解析云端版本失败: %w", err)
	}
	latest := ""
	for _, tag := range payload.Tags {
		name := normalizeVersionLabel(tag)
		if name == "" || !semverTokenRe.MatchString(name) {
			continue
		}
		if latest == "" || compareVersionLabels(name, latest) > 0 {
			latest = name
		}
	}
	if latest == "" {
		return "", fmt.Errorf("云端仓库暂无可用版本标签")
	}
	return latest, nil
}

func (s *Service) fetchGitHubChangelogEntry(ctx context.Context, repo, version string) map[string]any {
	if version == "" {
		return nil
	}
	client := s.updateCheckHTTPClient()
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, updateCheckHTTPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/CHANGELOG.md", repo, version), nil)
	if err != nil {
		return nil
	}
	req.Header.Set("User-Agent", "MediaHub-Go")
	if token := strings.TrimSpace(s.updateCheckGitHubToken); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil
	}
	entries := parseChangelogMarkdown(string(raw))
	target := strings.TrimPrefix(strings.ToLower(version), "v")
	for _, entry := range entries {
		if strings.TrimPrefix(strings.ToLower(strings.TrimSpace(entry.Version)), "v") == target {
			return map[string]any{
				"version":     normalizeVersionLabel(entry.Version),
				"date":        entry.Date,
				"summary":     entry.Summary,
				"items":       entry.Items,
				"release_url": fmt.Sprintf("https://github.com/%s/releases/tag/%s", repo, version),
			}
		}
	}
	return nil
}

func (s *Service) logVersionCheckWarn(msg string, args ...any) {
	if s != nil && s.logger != nil {
		s.logger.Warn(msg, args...)
	}
}

func (s *Service) fetchDockerHubChangelogLabel(ctx context.Context, image, version string) map[string]any {
	if version == "" {
		return nil
	}
	client := s.updateCheckHTTPClient()
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, updateCheckHTTPTimeout)
	defer cancel()
	token, err := s.dockerHubToken(ctx, client, image)
	if err != nil {
		s.logVersionCheckWarn("cloud version check: dockerhub token failed", "error", err.Error())
		return nil
	}
	manifestReq, err := http.NewRequestWithContext(ctx, http.MethodGet, dockerHubRegistryBase+"/v2/"+image+"/manifests/"+version, nil)
	if err != nil {
		return nil
	}
	manifestReq.Header.Set("Authorization", "Bearer "+token)
	manifestReq.Header.Set("Accept", strings.Join([]string{
		"application/vnd.docker.distribution.manifest.list.v2+json",
		"application/vnd.docker.distribution.manifest.v2+json",
		"application/vnd.oci.image.index.v1+json",
		"application/vnd.oci.image.manifest.v1+json",
	}, ", "))
	manifestResp, err := client.Do(manifestReq)
	if err != nil {
		s.logVersionCheckWarn("cloud version check: manifest request failed", "error", err.Error())
		return nil
	}
	defer manifestResp.Body.Close()
	if manifestResp.StatusCode != http.StatusOK {
		s.logVersionCheckWarn("cloud version check: manifest status", "status", manifestResp.StatusCode)
		return nil
	}
	var manifest struct {
		MediaType string `json:"mediaType"`
		Manifests []struct {
			Digest   string `json:"digest"`
			Platform struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
			} `json:"platform"`
		} `json:"manifests"`
		Config struct {
			Digest string `json:"digest"`
		} `json:"config"`
	}
	if err := json.NewDecoder(io.LimitReader(manifestResp.Body, 4<<20)).Decode(&manifest); err != nil {
		s.logVersionCheckWarn("cloud version check: manifest decode failed", "error", err.Error())
		return nil
	}
	configDigest := strings.TrimSpace(manifest.Config.Digest)
	if configDigest == "" && len(manifest.Manifests) > 0 {
		for _, item := range manifest.Manifests {
			if item.Platform.OS == "linux" && item.Platform.Architecture == "amd64" {
				configDigest = strings.TrimSpace(item.Digest)
				break
			}
		}
		if configDigest == "" {
			configDigest = strings.TrimSpace(manifest.Manifests[0].Digest)
		}
		if configDigest != "" {
			// The digest above points to a platform manifest; fetch it to find the config.
			platReq, err := http.NewRequestWithContext(ctx, http.MethodGet, dockerHubRegistryBase+"/v2/"+image+"/manifests/"+configDigest, nil)
			if err != nil {
				return nil
			}
			platReq.Header.Set("Authorization", "Bearer "+token)
			platReq.Header.Set("Accept", "application/vnd.docker.distribution.manifest.v2+json, application/vnd.oci.image.manifest.v1+json")
			platResp, err := client.Do(platReq)
			if err != nil {
				return nil
			}
			defer platResp.Body.Close()
			if platResp.StatusCode != http.StatusOK {
				return nil
			}
			var plat struct {
				Config struct {
					Digest string `json:"digest"`
				} `json:"config"`
			}
			if err := json.NewDecoder(io.LimitReader(platResp.Body, 1<<20)).Decode(&plat); err == nil {
				configDigest = strings.TrimSpace(plat.Config.Digest)
			}
		}
	}
	if configDigest == "" {
		return nil
	}
	blobReq, err := http.NewRequestWithContext(ctx, http.MethodGet, dockerHubRegistryBase+"/v2/"+image+"/blobs/"+configDigest, nil)
	if err != nil {
		return nil
	}
	blobReq.Header.Set("Authorization", "Bearer "+token)
	blobResp, err := client.Do(blobReq)
	if err != nil {
		s.logVersionCheckWarn("cloud version check: blob request failed", "error", err.Error())
		return nil
	}
	defer blobResp.Body.Close()
	if blobResp.StatusCode != http.StatusOK {
		s.logVersionCheckWarn("cloud version check: blob status", "status", blobResp.StatusCode, "digest", configDigest)
		return nil
	}
	var imageConfig map[string]any
	if err := json.NewDecoder(io.LimitReader(blobResp.Body, 4<<20)).Decode(&imageConfig); err != nil {
		s.logVersionCheckWarn("cloud version check: config decode failed", "error", err.Error())
		return nil
	}
	cfgObj, _ := imageConfig["config"].(map[string]any)
	if cfgObj == nil {
		s.logVersionCheckWarn("cloud version check: config object missing", "image", image, "version", version)
		return nil
	}
	labelsRaw, _ := cfgObj["Labels"].(map[string]any)
	labels := make(map[string]string, len(labelsRaw))
	for key, value := range labelsRaw {
		if str, ok := value.(string); ok {
			labels[key] = str
		}
	}
	if len(labels) == 0 {
		s.logVersionCheckWarn("cloud version check: image has no labels", "image", image, "version", version)
		return nil
	}
	rawChangelog := ""
	if encoded := strings.TrimSpace(labels["io.mediahub.changelog_b64"]); encoded != "" {
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			if decoded, err = base64.RawStdEncoding.DecodeString(encoded); err != nil {
				decoded = nil
			}
		}
		if len(decoded) > 0 {
			rawChangelog = string(decoded)
		}
	}
	if rawChangelog == "" {
		rawChangelog = strings.TrimSpace(labels["io.mediahub.changelog"])
	}
	if rawChangelog == "" {
		s.logVersionCheckWarn("cloud version check: no changelog label", "image", image, "version", version)
		return nil
	}
	entries := parseChangelogMarkdown(rawChangelog)
	target := strings.TrimPrefix(strings.ToLower(version), "v")
	for _, entry := range entries {
		if strings.TrimPrefix(strings.ToLower(strings.TrimSpace(entry.Version)), "v") == target {
			return map[string]any{
				"version":     normalizeVersionLabel(entry.Version),
				"date":        entry.Date,
				"summary":     entry.Summary,
				"items":       entry.Items,
				"release_url": fmt.Sprintf("%s/%s/tags", dockerHubTagsPageBase, image),
			}
		}
	}
	return nil
}

func compareVersionLabels(a, b string) int {
	return compareVersionStrings(strings.TrimPrefix(strings.TrimSpace(a), "v"), strings.TrimPrefix(strings.TrimSpace(b), "v"))
}

func compareVersionStrings(a, b string) int {
	if a == b {
		return 0
	}
	aParts := strings.Split(a, ".")
	bParts := strings.Split(b, ".")
	maxLen := len(aParts)
	if len(bParts) > maxLen {
		maxLen = len(bParts)
	}
	for i := 0; i < maxLen; i++ {
		an, aok := semverPart(aParts, i)
		bn, bok := semverPart(bParts, i)
		if !aok && !bok {
			continue
		}
		if !aok {
			return -1
		}
		if !bok {
			return 1
		}
		if an != bn {
			if an > bn {
				return 1
			}
			return -1
		}
	}
	return 0
}

func semverPart(parts []string, idx int) (int, bool) {
	if idx >= len(parts) {
		return 0, false
	}
	token := parts[idx]
	if i := strings.IndexAny(token, "-+"); i >= 0 {
		token = token[:i]
	}
	n, err := strconv.Atoi(token)
	if err != nil {
		return 0, false
	}
	return n, true
}

func cloneAnyMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
