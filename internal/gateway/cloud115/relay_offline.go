package cloud115

import (
	"context"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"mediahub-go/internal/platform/logx"
)

const (
	offlineTaskListsPath              = "/web/lixian/?ct=lixian&ac=task_lists"
	shareSendPath                     = "/share/send"
	shareUpdatePath                   = "/share/updateshare"
	defaultRelayTempDir               = "/临时离线中转"
	defaultRelayPollTimeout           = 90 * time.Second
	defaultRelayPollInterval          = 3 * time.Second
	defaultRelaySettleWait            = 1500 * time.Millisecond
	defaultRelayShareSettleWait       = 3 * time.Second
	defaultRelayReceiveVerifyInterval = 3 * time.Second
	defaultRelayReceiveVerifyTimeout  = 45 * time.Second
	defaultRelayExistingTaskMaxPages  = 3
	relayExistingListLimit            = 200
	relayReceiveVerifyListLimit       = 1150
	errnoShareSnapshotPending         = 4100021
	relayPendingMessage               = "中转小号离线下载进行中，暂未完成，未清理临时目录"
	relaySuccessMessage               = "主号离线配额不足，已通过备用中转小号完成离线并转存至主号目标目录"
	relayDeferredReceiveMessage       = "主号已受理中转分享（115 异步落盘中），后台将继续核验并自动清理中转目录"
)

// ErrRelayReceiveUnverified indicates primary /share/receive returned HTTP 200
// asynchronously, but no new entries materialized in primaryTargetCID before
// the verification timeout elapsed. The share link and relay temp folder are
// preserved so 115's async copy is never aborted prematurely.
var ErrRelayReceiveUnverified = errors.New("cloud115 relay: relay_receive_unverified")

var defaultReceiveSnapshotRetryDelays = []time.Duration{
	3 * time.Second,
	5 * time.Second,
	8 * time.Second,
	10 * time.Second,
	15 * time.Second,
	15 * time.Second,
}

var (
	reMagnetBTIH = regexp.MustCompile(`(?i)xt=urn:btih:([0-9a-zA-Z]{32,40})`)
	reHex40      = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	reUIDCookie  = regexp.MustCompile(`(?i)(?:^|;\s*)UID=([^;\s]+)`)
)

// RelayPrimaryClient is the minimal primary-account surface required by RelayOfflineToPrimary.
// Intentionally omits DeleteFiles so the relay flow can never delete files on the primary account.
type RelayPrimaryClient interface {
	Configured() bool
	DryRun() bool
	ListFiles(ctx context.Context, cid string, limit int) ([]FileEntry, error)
	TransferShare(ctx context.Context, req TransferShareRequest) (*TransferShareResult, error)
}

// RelayWorkerClient is the relay-account surface required by RelayOfflineToPrimary.
type RelayWorkerClient interface {
	Configured() bool
	DryRun() bool
	ListFolders(ctx context.Context, cid string) ([]Folder, error)
	ListFiles(ctx context.Context, cid string, limit int) ([]FileEntry, error)
	CreateFolder(ctx context.Context, name, parentCID string) (string, error)
	CreateOfflineTask(ctx context.Context, req OfflineTaskRequest) (*OfflineTaskResult, error)
	ListOfflineTasks(ctx context.Context, page int) ([]OfflineTask, error)
	WaitOfflineTask(ctx context.Context, infoHashOrURL string, timeout time.Duration) (*OfflineTask, bool, error)
	CreateShareLink(ctx context.Context, fileIDs []string, shareDurationDays int) (*ShareLinkResult, error)
	CancelShareLink(ctx context.Context, shareCode string) error
	DeleteFiles(ctx context.Context, parentCID string, fileIDs []string) error
}

var (
	_ RelayPrimaryClient = (*HTTPClient)(nil)
	_ RelayWorkerClient  = (*HTTPClient)(nil)
)

// RelayDeferredCleanup captures the state needed to verify a slow asynchronous
// primary /share/receive transfer in the background and clean up the temporary
// share link and owned relay task folder only after materialization is confirmed.
type RelayDeferredCleanup struct {
	PrimaryClient  RelayPrimaryClient
	RelayClient    RelayWorkerClient
	TargetCID      string
	ShareCode      string
	OwnsTaskFolder bool
	TaskFolderCID  string
	TempRootCID    string
	PreCount       int
	PreKeys        map[string]struct{}
	ExpectedNames  []string
}

func revokeRelayShareSafe(ctx context.Context, relayClient RelayWorkerClient, shareCode string, logger *logx.Logger) {
	if relayClient == nil {
		return
	}
	shareCode = strings.TrimSpace(shareCode)
	if shareCode == "" {
		return
	}
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if cErr := relayClient.CancelShareLink(cleanCtx, shareCode); cErr != nil && logger != nil {
		logger.Warn("cloud115 relay: revoke temporary share failed", "share_code", shareCode, "error", cErr.Error())
	}
}

func deleteRelayTempFolderSafe(ctx context.Context, relayClient RelayWorkerClient, tempRootCID, folderCID, reason string, logger *logx.Logger) {
	if relayClient == nil {
		return
	}
	tempRootCID = strings.TrimSpace(tempRootCID)
	folderCID = strings.TrimSpace(folderCID)
	if folderCID == "" || folderCID == "0" || tempRootCID == "" || tempRootCID == "0" || folderCID == tempRootCID {
		return
	}
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if dErr := relayClient.DeleteFiles(cleanCtx, tempRootCID, []string{folderCID}); dErr != nil && logger != nil {
		logger.Warn("cloud115 relay: delete temp folder failed",
			"reason", reason,
			"temp_root_cid", tempRootCID,
			"task_folder_cid", folderCID,
			"error", dErr.Error(),
		)
	}
}

// Run polls the primary target directory until the asynchronous /share/receive
// transfer materializes or timeout/cancellation occurs. Only when verified is true
// does it revoke the temporary share and delete the owned relay task folder.
func (d *RelayDeferredCleanup) Run(ctx context.Context, interval, timeout time.Duration, logger *logx.Logger) (verified bool, err error) {
	if d == nil || d.PrimaryClient == nil || d.RelayClient == nil {
		return false, ErrInvalidArgument
	}
	targetCID := strings.TrimSpace(d.TargetCID)
	if targetCID == "" {
		return false, ErrInvalidArgument
	}
	if interval <= 0 {
		interval = defaultRelayReceiveVerifyInterval
	}
	if timeout <= 0 {
		timeout = defaultRelayReceiveVerifyTimeout
	}
	verified, err = waitPrimaryReceiveMaterialized(ctx, d.PrimaryClient, targetCID, d.PreCount, d.PreKeys, d.ExpectedNames, interval, timeout)
	if !verified {
		return false, err
	}
	revokeRelayShareSafe(ctx, d.RelayClient, d.ShareCode, logger)
	taskFolderCID := strings.TrimSpace(d.TaskFolderCID)
	tempRootCID := strings.TrimSpace(d.TempRootCID)
	if d.OwnsTaskFolder && taskFolderCID != "" && taskFolderCID != "0" && taskFolderCID != tempRootCID {
		deleteRelayTempFolderSafe(ctx, d.RelayClient, tempRootCID, taskFolderCID, "relay_deferred_completed", logger)
	}
	return true, nil
}

// RelayOfflineRequest configures RelayOfflineToPrimary.
type RelayOfflineRequest struct {
	PrimaryClient              RelayPrimaryClient
	RelayClient                RelayWorkerClient
	MagnetURL                  string
	PrimaryTargetCID           string
	TaskLabel                  string
	TempDirName                string
	PollTimeout                time.Duration
	SettleDelay                time.Duration   // Optional delay before retrying empty taskFolder listing (defaults to 1.5s when zero; <0 disables).
	ShareSettleDelay           time.Duration   // Optional delay right after CreateShareLink before primary ReceiveShare (defaults to 3s when zero; <0 disables).
	ReceiveSnapshotRetryDelays []time.Duration // Optional backoff delays for transient errno=4100021 retries (defaults to 3s, 5s, 8s, 10s, 15s, 15s).
	ReceiveVerifyInterval      time.Duration   // Optional poll interval to confirm copied entries materialized in PrimaryTargetCID (defaults to 3s when zero; <0 disables).
	ReceiveVerifyTimeout       time.Duration   // Optional max wait for entries to materialize in PrimaryTargetCID after ReceiveShare (defaults to 45s when zero).
	OnDeferredCleanup          func(*RelayDeferredCleanup)
	DryRun                     bool
	NowFunc                    func() time.Time
	Logger                     *logx.Logger
}

func isShareSnapshotGenerating(errno int, msg string) bool {
	if errno == errnoShareSnapshotPending {
		return true
	}
	return isShareSnapshotGeneratingMessage(msg)
}

func isShareSnapshotGeneratingMessage(msg string) bool {
	if strings.TrimSpace(msg) == "" {
		return false
	}
	return strings.Contains(msg, "正在生成文件快照") || strings.Contains(msg, "快照生成中")
}

func isShareSnapshotGeneratingError(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		if isShareSnapshotGenerating(apiErr.ErrNo, apiErr.Message) {
			return true
		}
	}
	msg := err.Error()
	return isShareSnapshotGeneratingMessage(msg) || strings.Contains(msg, "errno=4100021")
}

func waitWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// ExtractInfoHash extracts a normalized 40-char lowercase hex BitTorrent info_hash
// from a magnet link (supporting both 40-char hex and 32-char base32 btih) or raw 40-char hex hash.
func ExtractInfoHash(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if reHex40.MatchString(trimmed) {
		return strings.ToLower(trimmed)
	}
	m := reMagnetBTIH.FindStringSubmatch(trimmed)
	if len(m) < 2 {
		return ""
	}
	token := strings.TrimSpace(m[1])
	if len(token) == 40 && reHex40.MatchString(token) {
		return strings.ToLower(token)
	}
	if len(token) == 32 {
		decoded, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(token))
		if err == nil && len(decoded) == 20 {
			return hex.EncodeToString(decoded)
		}
	}
	return strings.ToLower(token)
}

func extractUserIDFromCookie(cookie string) string {
	m := reUIDCookie.FindStringSubmatch(cookie)
	if len(m) < 2 {
		return ""
	}
	val := strings.TrimSpace(m[1])
	if idx := strings.IndexByte(val, '_'); idx > 0 {
		val = val[:idx]
	}
	return strings.TrimSpace(val)
}

// ListOfflineTasks lists 115 offline download tasks via /web/lixian/?ct=lixian&ac=task_lists.
func (c *HTTPClient) ListOfflineTasks(ctx context.Context, page int) ([]OfflineTask, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	if c.dryRun {
		return nil, ErrDryRun
	}
	if page <= 0 {
		page = 1
	}

	form := url.Values{}
	form.Set("page", strconv.Itoa(page))
	if uid := extractUserIDFromCookie(c.currentCookie()); uid != "" {
		form.Set("uid", uid)
	}

	spaceURL := c.offlineBaseURL + offlineSpacePath
	headers := map[string]string{
		"Accept":           "application/json, text/plain, */*",
		"X-Requested-With": "XMLHttpRequest",
	}
	body, err := c.doRequest(ctx, http.MethodPost, offlineTaskListsPath, c.offlineBaseURL+offlineTaskListsPath, nil, form, spaceURL, headers, false)
	if err != nil {
		return nil, err
	}

	var raw struct {
		State    any               `json:"state"`
		ErrNo    json.RawMessage   `json:"errNo"`
		Errno    json.RawMessage   `json:"errno"`
		ErrCode  json.RawMessage   `json:"errcode"`
		Error    string            `json:"error"`
		ErrorMsg string            `json:"error_msg"`
		Message  string            `json:"message"`
		Tasks    []json.RawMessage `json:"tasks"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("cloud115: decode offline task_lists response: %w", err))
	}
	msg := firstNonEmpty(raw.ErrorMsg, raw.Error, raw.Message)
	listErrNo := firstNonZero(int(rawJSONInt64(raw.ErrNo)), int(rawJSONInt64(raw.Errno)), int(rawJSONInt64(raw.ErrCode)))
	if err := c.checkAPIState(http.MethodPost, offlineTaskListsPath, http.StatusOK, nil, raw.State, listErrNo, msg, false); err != nil {
		return nil, err
	}

	tasks := make([]OfflineTask, 0, len(raw.Tasks))
	for _, entry := range raw.Tasks {
		var item struct {
			InfoHash    string          `json:"info_hash"`
			Name        string          `json:"name"`
			URL         string          `json:"url"`
			Status      json.RawMessage `json:"status"`
			PercentDone json.RawMessage `json:"percentDone"`
			PercentAlt  json.RawMessage `json:"percent_done"`
			FileID      json.RawMessage `json:"file_id"`
			TargetCID   json.RawMessage `json:"wp_path_id"`
			Size        json.RawMessage `json:"size"`
		}
		if err := json.Unmarshal(entry, &item); err != nil {
			continue
		}
		pct := rawJSONFloat64(item.PercentDone)
		if pct == 0 {
			pct = rawJSONFloat64(item.PercentAlt)
		}
		tasks = append(tasks, OfflineTask{
			InfoHash:    strings.ToLower(strings.TrimSpace(item.InfoHash)),
			Name:        strings.TrimSpace(item.Name),
			URL:         strings.TrimSpace(item.URL),
			Status:      int(rawJSONInt64(item.Status)),
			PercentDone: pct,
			FileID:      rawJSONString(item.FileID),
			TargetCID:   rawJSONString(item.TargetCID),
			Size:        rawJSONInt64(item.Size),
		})
	}
	return tasks, nil
}

// WaitOfflineTask polls ListOfflineTasks until the task matching infoHashOrURL completes (status==2 or percentDone>=100),
// fails (status==-1), or timeout elapses. When timeout elapses while still downloading, returns (lastTask, false, nil).
func (c *HTTPClient) WaitOfflineTask(ctx context.Context, infoHashOrURL string, timeout time.Duration) (*OfflineTask, bool, error) {
	return c.waitOfflineTaskWithInterval(ctx, infoHashOrURL, timeout, defaultRelayPollInterval)
}

func (c *HTTPClient) waitOfflineTaskWithInterval(ctx context.Context, infoHashOrURL string, timeout, interval time.Duration) (*OfflineTask, bool, error) {
	if !c.Configured() {
		return nil, false, ErrNotConfigured
	}
	if c.dryRun {
		return nil, false, ErrDryRun
	}
	if timeout <= 0 {
		timeout = defaultRelayPollTimeout
	}
	if interval <= 0 {
		interval = defaultRelayPollInterval
	}

	targetHash := ExtractInfoHash(infoHashOrURL)
	targetURL := strings.TrimSpace(infoHashOrURL)
	if strings.HasPrefix(strings.ToLower(targetURL), "ed2k://") {
		if norm := NormalizeED2KURL(targetURL); norm != "" {
			targetURL = norm
		}
	}

	deadline := time.Now().Add(timeout)
	var lastMatched *OfflineTask

	for {
		if err := ctx.Err(); err != nil {
			return lastMatched, false, err
		}
		var prevSig string
		matched := false
		for page := 1; page <= defaultRelayExistingTaskMaxPages; page++ {
			tasks, err := c.ListOfflineTasks(ctx, page)
			if err != nil {
				if errors.Is(err, ErrRiskControl) || errors.Is(err, ErrNotConfigured) || errors.Is(err, ErrDryRun) {
					return lastMatched, false, err
				}
				// Transient error: continue waiting until deadline unless ctx is done.
				break
			}
			if len(tasks) == 0 {
				break
			}
			sig := offlineTaskPageSignature(tasks)
			if page > 1 && sig == prevSig {
				// Avoid redundant loops when a server ignores the page parameter.
				break
			}
			prevSig = sig
			for i := range tasks {
				t := tasks[i]
				if !matchOfflineTask(t, targetHash, targetURL) {
					continue
				}
				cp := t
				lastMatched = &cp
				if t.Status == -1 {
					return &cp, false, fmt.Errorf("cloud115: relay offline task failed (status=-1, name=%s)", t.Name)
				}
				if t.Status == 2 || t.PercentDone >= 100 {
					return &cp, true, nil
				}
				matched = true
				break
			}
			if matched {
				break
			}
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			return lastMatched, false, nil
		}
		wait := interval
		if remaining < wait {
			wait = remaining
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return lastMatched, false, ctx.Err()
		case <-timer.C:
		}
	}
}

func offlineTaskPageSignature(tasks []OfflineTask) string {
	if len(tasks) == 0 {
		return ""
	}
	first := tasks[0]
	last := tasks[len(tasks)-1]
	return fmt.Sprintf("%d|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s",
		len(tasks),
		first.InfoHash, first.URL, first.Name, first.FileID, first.TargetCID,
		last.InfoHash, last.URL, last.Name, last.FileID, last.TargetCID,
	)
}

func findExistingOfflineTask(ctx context.Context, client RelayWorkerClient, infoHashOrURL string, maxPages int) (*OfflineTask, error) {
	if maxPages <= 0 {
		maxPages = defaultRelayExistingTaskMaxPages
	}
	targetHash := ExtractInfoHash(infoHashOrURL)
	targetURL := strings.TrimSpace(infoHashOrURL)
	if strings.HasPrefix(strings.ToLower(targetURL), "ed2k://") {
		if norm := NormalizeED2KURL(targetURL); norm != "" {
			targetURL = norm
		}
	}

	var prevSig string
	for page := 1; page <= maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		tasks, err := client.ListOfflineTasks(ctx, page)
		if err != nil {
			return nil, err
		}
		if len(tasks) == 0 {
			break
		}
		sig := offlineTaskPageSignature(tasks)
		if page > 1 && sig == prevSig {
			break
		}
		prevSig = sig
		for i := range tasks {
			if matchOfflineTask(tasks[i], targetHash, targetURL) {
				cp := tasks[i]
				return &cp, nil
			}
		}
	}
	return nil, nil
}

func matchOfflineTask(task OfflineTask, targetHash, targetURL string) bool {
	if targetHash != "" {
		if strings.EqualFold(strings.TrimSpace(task.InfoHash), targetHash) {
			return true
		}
		if taskHash := ExtractInfoHash(task.URL); taskHash != "" && strings.EqualFold(taskHash, targetHash) {
			return true
		}
	}
	if targetURL != "" {
		taskURL := strings.TrimSpace(task.URL)
		if strings.EqualFold(taskURL, targetURL) {
			return true
		}
		if strings.HasPrefix(strings.ToLower(taskURL), "ed2k://") {
			if norm := NormalizeED2KURL(taskURL); norm != "" && strings.EqualFold(norm, targetURL) {
				return true
			}
		}
	}
	return false
}

// CreateShareLink creates a temporary encrypted 115 share link via POST /share/send.
func (c *HTTPClient) CreateShareLink(ctx context.Context, fileIDs []string, shareDurationDays int) (*ShareLinkResult, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	if c.dryRun {
		return nil, ErrDryRun
	}
	ids := cleanIDs(fileIDs)
	if len(ids) == 0 {
		return nil, fmt.Errorf("%w: file_ids are required", ErrInvalidArgument)
	}
	if shareDurationDays <= 0 {
		shareDurationDays = 1
	}

	if err := c.throttle.Acquire(ctx); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("cloud115: throttle acquire: %w", err))
	}

	form := url.Values{}
	if uid := extractUserIDFromCookie(c.currentCookie()); uid != "" {
		form.Set("uid", uid)
		form.Set("user_id", uid)
	}
	form.Set("file_ids", strings.Join(ids, ","))
	form.Set("ignore_warn", "1")
	form.Set("is_asc", "0")
	form.Set("order", "user_ptime")
	form.Set("share_duration", strconv.Itoa(shareDurationDays))

	body, err := c.doHTTP(ctx, http.MethodPost, shareSendPath, nil, form, true)
	if err != nil {
		return nil, err
	}

	var raw struct {
		State    any    `json:"state"`
		ErrNo    any    `json:"errNo"`
		Errno    any    `json:"errno"`
		Error    string `json:"error"`
		ErrorMsg string `json:"error_msg"`
		Message  string `json:"message"`
		Data     struct {
			ShareCode   string `json:"share_code"`
			ReceiveCode string `json:"receive_code"`
			ShareURL    string `json:"share_url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("cloud115: decode /share/send response: %w", err))
	}
	errNo, _ := strconv.Atoi(strings.TrimSpace(rawStringValue(raw.ErrNo)))
	errno, _ := strconv.Atoi(strings.TrimSpace(rawStringValue(raw.Errno)))
	msg := firstNonEmpty(raw.ErrorMsg, raw.Error, raw.Message)
	if err := c.checkAPIState(http.MethodPost, shareSendPath, http.StatusOK, nil, raw.State, firstNonZero(errNo, errno), msg, true); err != nil {
		return nil, err
	}

	shareCode := strings.TrimSpace(raw.Data.ShareCode)
	receiveCode := strings.TrimSpace(raw.Data.ReceiveCode)
	if shareCode == "" && strings.TrimSpace(raw.Data.ShareURL) != "" {
		parsedCode, parsedPwd := parseShareURL(raw.Data.ShareURL)
		shareCode = parsedCode
		if receiveCode == "" {
			receiveCode = parsedPwd
		}
	}
	if shareCode == "" {
		return nil, &APIError{
			StatusCode: http.StatusOK,
			Method:     http.MethodPost,
			Path:       shareSendPath,
			Message:    "share/send response missing share_code",
			cookie:     c.currentCookie(),
			proxyURL:   c.proxyURL,
		}
	}

	shareURL := "https://115cdn.com/s/" + shareCode
	if receiveCode != "" {
		shareURL += "?password=" + receiveCode
	}
	c.throttle.RecordSuccess()

	return &ShareLinkResult{
		ShareCode:   shareCode,
		ReceiveCode: receiveCode,
		ShareURL:    shareURL,
	}, nil
}

// CancelShareLink revokes a temporary 115 share link via POST /share/updateshare.
func (c *HTTPClient) CancelShareLink(ctx context.Context, shareCode string) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	if c.dryRun {
		return ErrDryRun
	}
	code := strings.TrimSpace(shareCode)
	if code == "" {
		return fmt.Errorf("%w: share_code is required", ErrInvalidArgument)
	}

	if err := c.throttle.Acquire(ctx); err != nil {
		return c.sanitizeError(fmt.Errorf("cloud115: throttle acquire: %w", err))
	}

	form := url.Values{}
	form.Set("share_code", code)
	form.Set("action", "cancel")
	form.Set("share_state", "0")

	body, err := c.doHTTP(ctx, http.MethodPost, shareUpdatePath, nil, form, true)
	if err != nil {
		return err
	}
	if _, _, err := c.parseMutateResponse(http.MethodPost, shareUpdatePath, body); err != nil {
		return err
	}
	c.throttle.RecordSuccess()
	return nil
}

// DeleteFiles moves files/folders on this client to recycle bin via POST /rb/delete (with ignore_warn=1).
// Guardrail: rejects empty fileIDs and root CID "0". Must ONLY be called on the relay account for its temp folder.
func (c *HTTPClient) DeleteFiles(ctx context.Context, parentCID string, fileIDs []string) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	if c.dryRun {
		return ErrDryRun
	}
	ids := cleanIDs(fileIDs)
	if len(ids) == 0 {
		return fmt.Errorf("%w: file_ids are required", ErrInvalidArgument)
	}
	for _, id := range ids {
		if id == "0" {
			return fmt.Errorf("%w: refusing to delete root folder cid=0", ErrInvalidArgument)
		}
	}
	pid := strings.TrimSpace(parentCID)

	if err := c.throttle.Acquire(ctx); err != nil {
		return c.sanitizeError(fmt.Errorf("cloud115: throttle acquire: %w", err))
	}

	form := url.Values{}
	if pid != "" {
		form.Set("pid", pid)
	}
	for i, id := range ids {
		form.Set(fmt.Sprintf("fid[%d]", i), id)
	}
	form.Set("ignore_warn", "1")

	body, err := c.doHTTP(ctx, http.MethodPost, "/rb/delete", nil, form, true)
	if err != nil {
		return err
	}
	if _, _, err := c.parseMutateResponse(http.MethodPost, "/rb/delete", body); err != nil {
		return err
	}
	c.throttle.RecordSuccess()
	return nil
}

// EnsureFolderPath walks and creates nested folders on a relay client starting from root "0".
// Returns the leaf folder's CID (guaranteed non-empty and != "0").
func EnsureFolderPath(ctx context.Context, client RelayWorkerClient, rawPath string) (string, error) {
	if client == nil || !client.Configured() {
		return "", ErrNotConfigured
	}
	if client.DryRun() {
		return "", ErrDryRun
	}
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		rawPath = defaultRelayTempDir
	}
	segments := make([]string, 0, 4)
	for _, seg := range strings.Split(rawPath, "/") {
		clean := sanitizeRelayFolderName(seg)
		if clean != "" {
			segments = append(segments, clean)
		}
	}
	if len(segments) == 0 {
		segments = []string{"临时离线中转"}
	}

	parentCID := "0"
	for _, seg := range segments {
		cid, err := findOrCreateRelayFolder(ctx, client, parentCID, seg)
		if err != nil {
			return "", err
		}
		parentCID = cid
	}
	if parentCID == "" || parentCID == "0" {
		return "", errors.New("cloud115 relay: failed to resolve non-root temp directory")
	}
	return parentCID, nil
}

func findOrCreateRelayFolder(ctx context.Context, client RelayWorkerClient, parentCID, name string) (string, error) {
	if folders, err := client.ListFolders(ctx, parentCID); err == nil {
		for _, f := range folders {
			if strings.EqualFold(strings.TrimSpace(f.Name), name) && strings.TrimSpace(f.CID) != "" && strings.TrimSpace(f.CID) != "0" {
				return strings.TrimSpace(f.CID), nil
			}
		}
	}
	cid, err := client.CreateFolder(ctx, name, parentCID)
	if err == nil && strings.TrimSpace(cid) != "" && strings.TrimSpace(cid) != "0" {
		return strings.TrimSpace(cid), nil
	}
	// Concurrent creation tolerance: re-list once.
	if folders, lErr := client.ListFolders(ctx, parentCID); lErr == nil {
		for _, f := range folders {
			if strings.EqualFold(strings.TrimSpace(f.Name), name) && strings.TrimSpace(f.CID) != "" && strings.TrimSpace(f.CID) != "0" {
				return strings.TrimSpace(f.CID), nil
			}
		}
	}
	if err != nil {
		return "", err
	}
	return "", fmt.Errorf("cloud115 relay: folder %q creation returned empty cid", name)
}

func sanitizeRelayFolderName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	lastUnderscore := false
	for _, r := range s {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', '\r', '\n', '\t', ' ':
			if !lastUnderscore {
				b.WriteByte('_')
				lastUnderscore = true
			}
		default:
			b.WriteRune(r)
			lastUnderscore = false
		}
	}
	out := strings.Trim(b.String(), "._")
	runes := []rune(out)
	if len(runes) > 48 {
		out = strings.Trim(string(runes[:48]), "._")
	}
	return out
}

// RelayOfflineToPrimary offloads a magnet/ed2k download onto a backup 115 VIP relay account,
// creates a temporary encrypted share to transfer the completed files into primaryTargetCID on the
// primary account, revokes the share on exit, and deletes ONLY the per-task temp folder on the
// relay account AFTER primary ReceiveShare is confirmed successful.
func RelayOfflineToPrimary(ctx context.Context, req RelayOfflineRequest) (*OfflineTaskResult, error) {
	if req.PrimaryClient == nil || !req.PrimaryClient.Configured() {
		return nil, fmt.Errorf("%w: primary 115 client not configured", ErrNotConfigured)
	}
	if req.RelayClient == nil || !req.RelayClient.Configured() {
		return nil, fmt.Errorf("%w: relay 115 client not configured", ErrNotConfigured)
	}
	magnetURL := strings.TrimSpace(req.MagnetURL)
	if magnetURL == "" {
		return nil, fmt.Errorf("%w: magnet url is required", ErrInvalidArgument)
	}
	if strings.HasPrefix(strings.ToLower(magnetURL), "ed2k://") {
		normalized := NormalizeED2KURL(magnetURL)
		if normalized == "" {
			return nil, fmt.Errorf("%w: invalid ed2k url", ErrInvalidArgument)
		}
		magnetURL = normalized
	}
	primaryTargetCID := strings.TrimSpace(req.PrimaryTargetCID)
	if primaryTargetCID == "" {
		primaryTargetCID = "0"
	}

	// 1. Strict Dry-Run guardrail: zero outbound 115 HTTP requests.
	if req.DryRun || req.PrimaryClient.DryRun() || req.RelayClient.DryRun() {
		return &OfflineTaskResult{
			OK:        true,
			DryRun:    true,
			Relayed:   true,
			URL:       magnetURL,
			TargetCID: primaryTargetCID,
			Message:   "dry-run: relay offline fallback preview (zero outbound requests sent)",
		}, nil
	}

	nowFn := req.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}
	tempDirName := strings.TrimSpace(req.TempDirName)
	if tempDirName == "" {
		tempDirName = defaultRelayTempDir
	}
	pollTimeout := req.PollTimeout
	if pollTimeout <= 0 {
		pollTimeout = defaultRelayPollTimeout
	}

	// 2. Create unique per-task subfolder on relay client under <tempDirName>/<label>_<unix_ts>.
	tempRootCID, err := EnsureFolderPath(ctx, req.RelayClient, tempDirName)
	if err != nil {
		return nil, fmt.Errorf("cloud115 relay: ensure temp root folder: %w", err)
	}
	label := sanitizeRelayFolderName(req.TaskLabel)
	if label == "" {
		if h := ExtractInfoHash(magnetURL); len(h) >= 8 {
			label = "task_" + h[:8]
		} else {
			label = "relay"
		}
	}
	taskFolderName := fmt.Sprintf("%s_%d", label, nowFn().Unix())
	taskFolderCID, err := req.RelayClient.CreateFolder(ctx, taskFolderName, tempRootCID)
	if err != nil {
		return nil, fmt.Errorf("cloud115 relay: create task temp folder: %w", err)
	}
	taskFolderCID = strings.TrimSpace(taskFolderCID)
	if taskFolderCID == "" || taskFolderCID == "0" || taskFolderCID == tempRootCID {
		return nil, errors.New("cloud115 relay: invalid task temp folder cid")
	}

	deleteRelayTempFolder := func(folderCID, reason string) {
		deleteRelayTempFolderSafe(ctx, req.RelayClient, tempRootCID, folderCID, reason, req.Logger)
	}

	ownsTaskFolder := true
	reusedExisting := false

	// 3. Submit offline task on relay client into taskFolderCID.
	addRes, err := req.RelayClient.CreateOfflineTask(ctx, OfflineTaskRequest{
		URL:       magnetURL,
		TargetCID: taskFolderCID,
	})
	if err != nil {
		if errors.Is(err, ErrOfflineTaskAlreadyExists) {
			deleteRelayTempFolder(taskFolderCID, "reuse_existing_offline_task")
			reusedExisting = true
			ownsTaskFolder = false
			taskFolderCID = ""
			taskFolderName = ""
			if req.Logger != nil {
				req.Logger.Info("cloud115 relay: offline task already exists on relay account; reusing existing task")
			}
		} else {
			deleteRelayTempFolder(taskFolderCID, "offline_submit_failed")
			return nil, fmt.Errorf("cloud115 relay: submit offline task: %w", err)
		}
	} else if addRes != nil && addRes.URL != "" {
		magnetURL = addRes.URL
	}

	// 4. Poll relay offline task up to pollTimeout.
	// When reusing an existing task, first do a bounded paginated lookup (pages 1..3)
	// so missing tasks or task_lists API errors fail fast cleanly (never misreported as Pending).
	var (
		task      *OfflineTask
		completed bool
	)
	if reusedExisting {
		existingTask, findErr := findExistingOfflineTask(ctx, req.RelayClient, magnetURL, defaultRelayExistingTaskMaxPages)
		if findErr != nil {
			return nil, fmt.Errorf("cloud115 relay: list existing offline tasks: %w", findErr)
		}
		if existingTask == nil {
			return nil, fmt.Errorf("cloud115 relay: existing offline task not found in first %d pages of task_lists", defaultRelayExistingTaskMaxPages)
		}
		if existingTask.Status == -1 {
			return nil, fmt.Errorf("cloud115 relay: existing offline task failed on relay account (status=-1, name=%s); please remove the failed task on 115 and retry", existingTask.Name)
		}
		if existingTask.Status == 2 || existingTask.PercentDone >= 100 {
			task = existingTask
			completed = true
		} else {
			task, completed, err = req.RelayClient.WaitOfflineTask(ctx, magnetURL, pollTimeout)
			if err != nil {
				return nil, fmt.Errorf("cloud115 relay: wait existing offline task: %w", err)
			}
			if !completed {
				return &OfflineTaskResult{
					OK:        true,
					DryRun:    false,
					Relayed:   true,
					Pending:   true,
					URL:       magnetURL,
					TargetCID: primaryTargetCID,
					Message:   relayPendingMessage,
				}, nil
			}
		}
	} else {
		task, completed, err = req.RelayClient.WaitOfflineTask(ctx, magnetURL, pollTimeout)
		if err != nil {
			if ownsTaskFolder && taskFolderCID != "" && task != nil && task.Status == -1 {
				// Task explicitly failed on 115; clean up empty temp folder if nothing landed.
				if entries, lErr := req.RelayClient.ListFiles(context.WithoutCancel(ctx), taskFolderCID, 5); lErr == nil && len(entries) == 0 {
					deleteRelayTempFolder(taskFolderCID, "offline_task_failed_empty")
				}
			}
			return nil, fmt.Errorf("cloud115 relay: wait offline task: %w", err)
		}
		if !completed {
			// Still downloading after pollTimeout: return structured Pending result and do NOT delete temp folder.
			return &OfflineTaskResult{
				OK:        true,
				DryRun:    false,
				Relayed:   true,
				Pending:   true,
				URL:       magnetURL,
				TargetCID: primaryTargetCID,
				Message:   relayPendingMessage,
			}, nil
		}
	}

	// 5. Resolve completed relay entries to share.
	listOwnedTaskFolderEntries := func(cid string) ([]FileEntry, error) {
		entries, lErr := req.RelayClient.ListFiles(ctx, cid, relayExistingListLimit)
		if lErr != nil {
			return nil, fmt.Errorf("cloud115 relay: list completed files: %w", lErr)
		}
		if len(entries) == 0 {
			settle := req.SettleDelay
			if settle == 0 {
				settle = defaultRelaySettleWait
			}
			if settle > 0 {
				timer := time.NewTimer(settle)
				select {
				case <-ctx.Done():
					timer.Stop()
					return nil, ctx.Err()
				case <-timer.C:
				}
				if retryEntries, rErr := req.RelayClient.ListFiles(ctx, cid, relayExistingListLimit); rErr == nil {
					entries = retryEntries
				}
			}
		}
		if len(entries) == 0 {
			return nil, errors.New("cloud115 relay: offline task reported done but temp folder has no entries")
		}
		return entries, nil
	}

	var (
		shareIDs      []string
		expectedNames []string
	)
	if !reusedExisting {
		entries, lErr := listOwnedTaskFolderEntries(taskFolderCID)
		if lErr != nil {
			return nil, lErr
		}
		shareIDs, expectedNames = collectRelayShareTargets(entries, taskFolderCID)
		if len(shareIDs) == 0 {
			shareIDs = []string{taskFolderCID}
			if taskFolderName != "" {
				expectedNames = []string{taskFolderName}
			}
		}
	} else {
		if task == nil {
			return nil, errors.New("cloud115 relay: existing offline task not found in task_lists")
		}
		existingTargetCID := strings.TrimSpace(task.TargetCID)
		existingFileID := strings.TrimSpace(task.FileID)
		existingName := strings.TrimSpace(task.Name)

		isTempRootChild := false
		if existingTargetCID != "" && existingTargetCID != "0" && existingTargetCID != tempRootCID {
			folders, fErr := req.RelayClient.ListFolders(ctx, tempRootCID)
			if fErr != nil {
				if req.Logger != nil {
					req.Logger.Warn("cloud115 relay: list temp root folders failed while verifying existing task ownership",
						"temp_root_cid", tempRootCID,
						"existing_target_cid", existingTargetCID,
						"error", fErr.Error(),
					)
				}
			} else {
				for _, folder := range folders {
					if strings.TrimSpace(folder.CID) == existingTargetCID {
						isTempRootChild = true
						break
					}
				}
			}
		}

		// Default to non-owning for reused tasks; only mark as owned when we prove
		// existingTargetCID is a direct child of tempRootCID containing exclusively
		// this task's matched entries (zero unrelated sibling files/subdirectories).
		ownsTaskFolder = false
		taskFolderCID = ""
		canFallbackToExistingFileID := existingFileID != "" && existingFileID != "0" && existingFileID != existingTargetCID && existingFileID != tempRootCID

		if isTempRootChild {
			entries, lErr := listOwnedTaskFolderEntries(existingTargetCID)
			if lErr != nil {
				return nil, lErr
			}
			hasIdentity := (existingFileID != "" && existingFileID != "0") || existingName != ""
			if hasIdentity {
				matchedIDs, matchedNames := matchExistingRelayEntries(entries, existingTargetCID, existingFileID, existingName)
				if len(matchedIDs) == 0 {
					if len(entries) >= relayExistingListLimit && canFallbackToExistingFileID {
						shareIDs = []string{existingFileID}
						if existingName != "" {
							expectedNames = []string{existingName}
						}
					} else {
						// Never share or delete unrelated files in existingTargetCID when target files are missing.
						return nil, errors.New("cloud115 relay: existing offline task completed but files not found on relay account")
					}
				} else {
					shareIDs = matchedIDs
					expectedNames = matchedNames
					if len(matchedIDs) == len(entries) && len(entries) < relayExistingListLimit {
						// Exclusive per-task temp folder under tempRootCID with zero unrelated siblings.
						taskFolderCID = existingTargetCID
						ownsTaskFolder = true
					}
				}
			} else {
				// Without FileID or Name we cannot prove no unrelated siblings exist; share without deleting folder.
				shareIDs, expectedNames = collectRelayShareTargets(entries, existingTargetCID)
				if len(shareIDs) == 0 {
					return nil, errors.New("cloud115 relay: existing offline task completed but files not found on relay account")
				}
			}
		} else {
			// Existing task sits outside tempRootCID, equals tempRootCID, is root/empty, or
			// ownership could not be verified: NEVER delete the folder or touch unrelated siblings.
			listedTarget := false
			listTruncated := false
			if existingTargetCID != "" && existingTargetCID != "0" {
				if entries, lErr := req.RelayClient.ListFiles(ctx, existingTargetCID, relayExistingListLimit); lErr == nil {
					listedTarget = true
					listTruncated = len(entries) >= relayExistingListLimit
					shareIDs, expectedNames = matchExistingRelayEntries(entries, existingTargetCID, existingFileID, existingName)
				}
			}
			// Use task.FileID directly when TargetCID was not listed (empty/"0"/ListFiles error)
			// or listing was truncated at the page limit. Never fall back to existingTargetCID
			// or tempRootCID. When a complete listing of TargetCID succeeded and did not contain
			// task.FileID or task.Name, treat the file as missing.
			if len(shareIDs) == 0 && canFallbackToExistingFileID && (!listedTarget || listTruncated) {
				shareIDs = []string{existingFileID}
				if existingName != "" {
					expectedNames = []string{existingName}
				}
			}
			if len(shareIDs) == 0 {
				return nil, errors.New("cloud115 relay: existing offline task completed but files not found on relay account")
			}
		}
	}

	// 6. Create temporary encrypted share link on relay client.
	share, err := req.RelayClient.CreateShareLink(ctx, shareIDs, 1)
	if err != nil {
		return nil, fmt.Errorf("cloud115 relay: create temporary share: %w", err)
	}
	if share == nil || strings.TrimSpace(share.ShareCode) == "" {
		return nil, errors.New("cloud115 relay: create temporary share returned empty share_code")
	}

	// 7. Always revoke temporary share link on exit once created, UNLESS primary
	// ReceiveShare succeeded asynchronously and materialization could not be confirmed
	// before timeout (in which case revoking would abort 115's in-flight async copy).
	shareRevoked := false
	keepShareOnExit := false
	revokeShare := func() {
		if shareRevoked {
			return
		}
		shareRevoked = true
		revokeRelayShareSafe(ctx, req.RelayClient, share.ShareCode, req.Logger)
	}
	defer func() {
		if !keepShareOnExit {
			revokeShare()
		}
	}()

	// Give 115 a brief settle window after /share/send to generate the share file snapshot
	// before the primary account calls /share/receive.
	shareSettle := req.ShareSettleDelay
	if shareSettle == 0 {
		shareSettle = defaultRelayShareSettleWait
	}
	if shareSettle > 0 {
		if err := waitWithContext(ctx, shareSettle); err != nil {
			return nil, fmt.Errorf("cloud115 relay: wait share snapshot settle: %w", err)
		}
	}

	verifyInterval := req.ReceiveVerifyInterval
	if verifyInterval == 0 {
		verifyInterval = defaultRelayReceiveVerifyInterval
	}
	verifyTimeout := req.ReceiveVerifyTimeout
	if verifyTimeout <= 0 {
		verifyTimeout = defaultRelayReceiveVerifyTimeout
	}

	// 7b. Pre-receive snapshot of primaryTargetCID so we can verify 115's
	// asynchronous /share/receive copy has materialized before cleanup.
	var (
		preCount   int
		preKeys    map[string]struct{}
		preSnapErr error
	)
	if verifyInterval > 0 {
		preCount, preKeys, preSnapErr = snapshotPrimaryTargetEntries(ctx, req.PrimaryClient, primaryTargetCID)
	}

	// 8. Receive temporary share into primary account's primaryTargetCID with bounded retry
	// for transient 115 share-snapshot generation errors (errno=4100021 / 正在生成文件快照).
	retryDelays := req.ReceiveSnapshotRetryDelays
	if retryDelays == nil {
		retryDelays = defaultReceiveSnapshotRetryDelays
	}
	var recvRes *TransferShareResult
	for attempt := 0; ; attempt++ {
		recvRes, err = req.PrimaryClient.TransferShare(ctx, TransferShareRequest{
			ShareCode:   share.ShareCode,
			ShareURL:    share.ShareURL,
			ReceiveCode: share.ReceiveCode,
			TargetCID:   primaryTargetCID,
		})
		if err == nil {
			break
		}
		if !isShareSnapshotGeneratingError(err) || attempt >= len(retryDelays) {
			return nil, fmt.Errorf("cloud115 relay: primary receive share failed: %w", err)
		}
		delay := retryDelays[attempt]
		if req.Logger != nil {
			req.Logger.Info("cloud115 relay: primary receive waiting for share snapshot generation",
				"attempt", attempt+1,
				"max_retries", len(retryDelays),
				"retry_in", delay.String(),
			)
		}
		if wErr := waitWithContext(ctx, delay); wErr != nil {
			return nil, fmt.Errorf("cloud115 relay: primary receive retry cancelled: %w", wErr)
		}
	}
	if recvRes == nil || !recvRes.OK {
		return nil, errors.New("cloud115 relay: primary receive share not confirmed")
	}

	// 8b. 115 POST /share/receive completes asynchronously after returning HTTP 200.
	// Poll primaryTargetCID until at least one new entry materializes BEFORE revoking
	// the share link or deleting the relay temp folder, otherwise 115 aborts the copy
	// and leaves an empty folder on the primary account.
	if verifyInterval > 0 {
		if preSnapErr != nil {
			keepShareOnExit = true
			if req.Logger != nil {
				req.Logger.Warn("cloud115 relay: pre-receive snapshot failed; preserving share and relay temp folder to avoid false-positive cleanup",
					"target_cid", primaryTargetCID,
					"error", preSnapErr.Error(),
				)
			}
			return nil, fmt.Errorf("%w: target_cid=%s pre-receive snapshot failed (%v); share and relay temp folder preserved", ErrRelayReceiveUnverified, primaryTargetCID, preSnapErr)
		}
		verified, vErr := waitPrimaryReceiveMaterialized(ctx, req.PrimaryClient, primaryTargetCID, preCount, preKeys, expectedNames, verifyInterval, verifyTimeout)
		if !verified {
			keepShareOnExit = true
			if req.OnDeferredCleanup != nil && recvRes.Confirmed && (vErr == nil || errors.Is(vErr, context.DeadlineExceeded)) {
				clonedPreKeys := make(map[string]struct{}, len(preKeys))
				for k := range preKeys {
					clonedPreKeys[k] = struct{}{}
				}
				clonedExpectedNames := append([]string(nil), expectedNames...)
				if req.Logger != nil {
					req.Logger.Info("cloud115 relay: primary receive accepted asynchronously; deferring verification and cleanup to background",
						"target_cid", primaryTargetCID,
						"pre_count", preCount,
						"sync_timeout", verifyTimeout.String(),
					)
				}
				req.OnDeferredCleanup(&RelayDeferredCleanup{
					PrimaryClient:  req.PrimaryClient,
					RelayClient:    req.RelayClient,
					TargetCID:      primaryTargetCID,
					ShareCode:      strings.TrimSpace(share.ShareCode),
					OwnsTaskFolder: ownsTaskFolder,
					TaskFolderCID:  strings.TrimSpace(taskFolderCID),
					TempRootCID:    strings.TrimSpace(tempRootCID),
					PreCount:       preCount,
					PreKeys:        clonedPreKeys,
					ExpectedNames:  clonedExpectedNames,
				})
				return &OfflineTaskResult{
					OK:        true,
					DryRun:    false,
					Relayed:   true,
					Pending:   true,
					URL:       magnetURL,
					TargetCID: primaryTargetCID,
					Message:   relayDeferredReceiveMessage,
				}, nil
			}
			if req.Logger != nil {
				req.Logger.Warn("cloud115 relay: primary receive not yet materialized before timeout; preserving share and relay temp folder",
					"target_cid", primaryTargetCID,
					"pre_count", preCount,
					"timeout", verifyTimeout.String(),
					"error", errStringOrEmpty(vErr),
				)
			}
			if vErr != nil {
				return nil, fmt.Errorf("%w: target_cid=%s verify interrupted (%v); share and relay temp folder preserved", ErrRelayReceiveUnverified, primaryTargetCID, vErr)
			}
			return nil, fmt.Errorf("%w: target_cid=%s remained without new entries after %s; share and relay temp folder preserved", ErrRelayReceiveUnverified, primaryTargetCID, verifyTimeout)
		}
	}

	// 9. ONLY AFTER files are confirmed materialized in primaryTargetCID:
	// revoke temporary share & delete relay temp task folder (only when owned).
	revokeShare()
	if ownsTaskFolder && taskFolderCID != "" {
		deleteRelayTempFolder(taskFolderCID, "relay_completed")
	}

	// 10. Return clean receipt (zero cookies/passwords/share_codes).
	return &OfflineTaskResult{
		OK:        true,
		DryRun:    false,
		Relayed:   true,
		Pending:   false,
		URL:       magnetURL,
		TargetCID: primaryTargetCID,
		Message:   relaySuccessMessage,
	}, nil
}

func relayEntryOwnID(entry FileEntry, parentCID string) string {
	parent := strings.TrimSpace(parentCID)
	if fid := strings.TrimSpace(entry.FileID); fid != "" && fid != "0" && fid != parent {
		return fid
	}
	if cid := strings.TrimSpace(entry.CID); cid != "" && cid != "0" && cid != parent {
		return cid
	}
	return ""
}

func collectRelayShareTargets(entries []FileEntry, parentCID string) ([]string, []string) {
	shareIDs := make([]string, 0, len(entries))
	expectedNames := make([]string, 0, len(entries))
	for _, entry := range entries {
		if id := relayEntryOwnID(entry, parentCID); id != "" {
			shareIDs = append(shareIDs, id)
			if n := strings.TrimSpace(entry.Name); n != "" {
				expectedNames = append(expectedNames, n)
			}
		}
	}
	return shareIDs, expectedNames
}

func matchExistingRelayEntries(entries []FileEntry, parentCID, existingFileID, existingName string) ([]string, []string) {
	if existingFileID != "" && existingFileID != "0" {
		for _, entry := range entries {
			if id := relayEntryOwnID(entry, parentCID); id == existingFileID {
				var names []string
				if n := strings.TrimSpace(entry.Name); n != "" {
					names = []string{n}
				}
				return []string{id}, names
			}
		}
	}
	if existingName != "" {
		var shareIDs, expectedNames []string
		for _, entry := range entries {
			name := strings.TrimSpace(entry.Name)
			if !strings.EqualFold(name, existingName) {
				continue
			}
			if id := relayEntryOwnID(entry, parentCID); id != "" {
				shareIDs = append(shareIDs, id)
				expectedNames = append(expectedNames, name)
			}
		}
		if len(shareIDs) > 0 {
			return shareIDs, expectedNames
		}
	}
	return nil, nil
}

func relayEntrySnapshotKey(e FileEntry) string {
	if id := strings.TrimSpace(e.FileID); id != "" && id != "0" {
		return "fid:" + id
	}
	if cid := strings.TrimSpace(e.CID); cid != "" && cid != "0" {
		return "cid:" + cid
	}
	if name := strings.ToLower(strings.TrimSpace(e.Name)); name != "" {
		return "name:" + name
	}
	return ""
}

func snapshotPrimaryTargetEntries(ctx context.Context, client RelayPrimaryClient, targetCID string) (int, map[string]struct{}, error) {
	keys := make(map[string]struct{})
	if client == nil || !client.Configured() {
		return 0, keys, ErrNotConfigured
	}
	entries, err := client.ListFiles(ctx, targetCID, relayReceiveVerifyListLimit)
	if err != nil && ctx.Err() == nil {
		// One immediate retry for transient primary /files hiccups.
		entries, err = client.ListFiles(ctx, targetCID, relayReceiveVerifyListLimit)
	}
	if err != nil {
		return 0, keys, err
	}
	for _, e := range entries {
		if k := relayEntrySnapshotKey(e); k != "" {
			keys[k] = struct{}{}
		}
	}
	return len(entries), keys, nil
}

var relayCollisionSuffixRe = regexp.MustCompile(`^\(\d+\)$|^_\d+$`)

func splitRelayEntryStemExt(name string) (string, string) {
	if idx := strings.LastIndexByte(name, '.'); idx > 0 && idx < len(name)-1 {
		return name[:idx], name[idx:]
	}
	return name, ""
}

func matchesExpectedRelayEntryName(actual string, expectedNames []string) bool {
	act := strings.ToLower(strings.TrimSpace(actual))
	if act == "" {
		return false
	}
	if len(expectedNames) == 0 {
		return true
	}
	actStem, actExt := splitRelayEntryStemExt(act)
	for _, rawExp := range expectedNames {
		exp := strings.ToLower(strings.TrimSpace(rawExp))
		if exp == "" {
			continue
		}
		if act == exp {
			return true
		}
		expStem, expExt := splitRelayEntryStemExt(exp)
		if actExt == expExt && expStem != "" && strings.HasPrefix(actStem, expStem) {
			suffix := strings.TrimSpace(actStem[len(expStem):])
			if relayCollisionSuffixRe.MatchString(suffix) {
				return true
			}
		}
	}
	return false
}

func hasMaterializedPrimaryEntry(entries []FileEntry, preCount int, preKeys map[string]struct{}, expectedNames []string) bool {
	if len(entries) == 0 {
		return false
	}
	// When pre-snapshot hit the single-page ceiling, an external deletion/move in
	// primaryTargetCID can shift a pre-existing tail entry into view. Require
	// expected shared name (or 115 duplicate suffix) to avoid premature cleanup.
	preTruncated := preCount >= relayReceiveVerifyListLimit
	for _, e := range entries {
		k := relayEntrySnapshotKey(e)
		if k == "" {
			continue
		}
		if _, existed := preKeys[k]; existed {
			continue
		}
		if preTruncated && !matchesExpectedRelayEntryName(e.Name, expectedNames) {
			continue
		}
		return true
	}
	return false
}

func waitPrimaryReceiveMaterialized(
	ctx context.Context,
	client RelayPrimaryClient,
	targetCID string,
	preCount int,
	preKeys map[string]struct{},
	expectedNames []string,
	interval time.Duration,
	timeout time.Duration,
) (bool, error) {
	deadline := time.Now().Add(timeout)
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		entries, err := client.ListFiles(ctx, targetCID, relayReceiveVerifyListLimit)
		if err == nil && hasMaterializedPrimaryEntry(entries, preCount, preKeys, expectedNames) {
			return true, nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false, nil
		}
		wait := interval
		if remaining < wait {
			wait = remaining
		}
		if wErr := waitWithContext(ctx, wait); wErr != nil {
			return false, wErr
		}
	}
}

func errStringOrEmpty(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
