package automation

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type keywordDispatchJob struct {
	historyID           int64
	rule                KeywordRule
	msg                 IncomingMessage
	disarmReserved      bool
	reservedTriggeredAt string
	prevTriggeredAt     string
}

// NormalizeKeywordText performs clean pure-Go NFKC-style width folding + whitespace normalization + trim + casefold
// without external dependencies.
func NormalizeKeywordText(input string) string {
	var b strings.Builder
	b.Grow(len(input))
	for _, r := range input {
		switch {
		case r == '\u3000' || r == '\u00a0':
			b.WriteByte(' ')
		case r >= 0xFF01 && r <= 0xFF5E:
			b.WriteRune(unicode.ToLower(r - 0xFEE0))
		default:
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return strings.TrimSpace(b.String())
}

// foldWidthOnly preserves letter case for regexes while converting fullwidth ASCII and special spaces.
func foldWidthOnly(input string) string {
	var b strings.Builder
	b.Grow(len(input))
	for _, r := range input {
		switch {
		case r == '\u3000' || r == '\u00a0':
			b.WriteByte(' ')
		case r >= 0xFF01 && r <= 0xFF5E:
			b.WriteRune(r - 0xFEE0)
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func (s *Service) compileKeywordRegex(pattern string) (*regexp.Regexp, error) {
	if s == nil {
		return regexp.Compile(pattern)
	}
	s.regexMu.RLock()
	if re, ok := s.regexCache[pattern]; ok {
		s.regexMu.RUnlock()
		return re, nil
	}
	s.regexMu.RUnlock()

	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	s.regexMu.Lock()
	if len(s.regexCache) >= 512 {
		s.regexCache = make(map[string]*regexp.Regexp)
	}
	s.regexCache[pattern] = re
	s.regexMu.Unlock()
	return re, nil
}

// ExtractLastNumericValue implements SubX's numeric_gte extractor:
// `<escape(label)>\s*[:：]\s*([0-9][0-9,]*)` checking trailing char is NOT `[0-9.,]`,
// taking the LAST valid occurrence in the text.
func ExtractLastNumericValue(text, label string) (int64, string, bool) {
	normText := NormalizeKeywordText(text)
	normLabel := NormalizeKeywordText(label)
	if normText == "" || normLabel == "" {
		return 0, "", false
	}
	pattern := regexp.QuoteMeta(normLabel) + `\s*[:：]\s*([0-9]+(?:,[0-9]+)*)`
	re, err := regexp.Compile(pattern)
	if err != nil {
		return 0, "", false
	}
	allIdx := re.FindAllStringSubmatchIndex(normText, -1)
	if len(allIdx) == 0 {
		return 0, "", false
	}
	var (
		found   bool
		lastVal int64
		lastRaw string
	)
	for _, loc := range allIdx {
		if len(loc) < 4 {
			continue
		}
		numStart, numEnd := loc[2], loc[3]
		if numEnd < len(normText) {
			nextRune, _ := utf8.DecodeRuneInString(normText[numEnd:])
			if (nextRune >= '0' && nextRune <= '9') || nextRune == '.' || nextRune == ',' {
				continue
			}
		}
		rawNum := normText[numStart:numEnd]
		cleaned := strings.ReplaceAll(rawNum, ",", "")
		v, err := strconv.ParseInt(cleaned, 10, 64)
		if err != nil {
			continue
		}
		found = true
		lastVal = v
		lastRaw = rawNum
	}
	return lastVal, lastRaw, found
}

// ValidateKeywordRule enforces SubX Phase 2 keyword rule constraints (rejects channel targets).
func ValidateKeywordRule(rule *KeywordRule) error {
	if rule == nil {
		return fmt.Errorf("%w: 规则不能为空", ErrInvalidArgument)
	}
	rule.Name = strings.TrimSpace(rule.Name)
	if rule.Name == "" || utf8.RuneCountInString(rule.Name) > MaxTaskNameRunes {
		return fmt.Errorf("%w: 规则名称不能为空且不能超过 %d 字符", ErrInvalidArgument, MaxTaskNameRunes)
	}
	if rule.TargetPeerID == 0 && strings.TrimSpace(rule.TargetUsername) == "" {
		return fmt.Errorf("%w: 目标 peer_id 或 username 不能为空", ErrInvalidArgument)
	}
	rule.TargetType = strings.ToLower(strings.TrimSpace(rule.TargetType))
	switch rule.TargetType {
	case "group", "bot":
	case "channel":
		return fmt.Errorf("%w: 关键词触发规则不支持广播频道 (channel)，仅支持 group 或 bot", ErrInvalidArgument)
	default:
		return fmt.Errorf("%w: target_type 仅支持 group 或 bot", ErrInvalidArgument)
	}
	rule.Keyword = strings.TrimSpace(rule.Keyword)
	if rule.Keyword == "" || utf8.RuneCountInString(rule.Keyword) > MaxKeywordRunes {
		return fmt.Errorf("%w: 关键词/标签不能为空且不能超过 %d 字符", ErrInvalidArgument, MaxKeywordRunes)
	}
	rule.MatchType = strings.ToLower(strings.TrimSpace(rule.MatchType))
	switch rule.MatchType {
	case "contains", "exact", "numeric_gte":
	case "regex":
		if _, err := regexp.Compile(rule.Keyword); err != nil {
			return fmt.Errorf("%w: 正则表达式无效 (%v)", ErrInvalidArgument, err)
		}
	default:
		return fmt.Errorf("%w: match_type 仅支持 contains / exact / regex / numeric_gte", ErrInvalidArgument)
	}
	rule.ResponseText = strings.TrimSpace(rule.ResponseText)
	if rule.ResponseText == "" || utf8.RuneCountInString(rule.ResponseText) > MaxMessageRunes {
		return fmt.Errorf("%w: 回复内容不能为空且不能超过 %d 字符", ErrInvalidArgument, MaxMessageRunes)
	}
	if rule.CooldownSeconds < 0 || rule.CooldownSeconds > 86400 {
		return fmt.Errorf("%w: cooldown_seconds 须在 0..86400 之间", ErrInvalidArgument)
	}
	if rule.NumericThreshold < 0 {
		return fmt.Errorf("%w: numeric_threshold 不能为负数", ErrInvalidArgument)
	}
	if rule.Priority <= 0 {
		rule.Priority = 100
	}
	return nil
}

// ListKeywordRules returns all keyword rules ordered by priority ASC, id ASC.
func (s *Service) ListKeywordRules(ctx context.Context) ([]KeywordRule, error) {
	return s.store.ListKeywordRules(ctx, 0, false)
}

// CreateKeywordRule validates and inserts a keyword/threshold rule.
func (s *Service) CreateKeywordRule(ctx context.Context, rule KeywordRule) (*KeywordRule, error) {
	if err := ValidateKeywordRule(&rule); err != nil {
		return nil, err
	}
	return s.store.CreateKeywordRule(ctx, rule)
}

// UpdateKeywordRule validates and updates an existing keyword/threshold rule.
func (s *Service) UpdateKeywordRule(ctx context.Context, id int64, rule KeywordRule) (*KeywordRule, error) {
	if err := ValidateKeywordRule(&rule); err != nil {
		return nil, err
	}
	return s.store.UpdateKeywordRule(ctx, id, rule)
}

// DeleteKeywordRule deletes a keyword rule.
func (s *Service) DeleteKeywordRule(ctx context.Context, id int64) error {
	return s.store.DeleteKeywordRule(ctx, id)
}

// ReorderKeywordRules updates priorities according to the ordered IDs slice.
func (s *Service) ReorderKeywordRules(ctx context.Context, orderedIDs []int64) error {
	if len(orderedIDs) == 0 {
		return fmt.Errorf("%w: ordered_ids 不能为空", ErrInvalidArgument)
	}
	return s.store.ReorderKeywordRules(ctx, orderedIDs)
}

// RearmKeywordRule manually re-arms a numeric_gte threshold rule.
func (s *Service) RearmKeywordRule(ctx context.Context, id int64) (*KeywordRule, error) {
	rule, err := s.store.GetKeywordRule(ctx, id)
	if err != nil {
		return nil, err
	}
	if rule.MatchType != "numeric_gte" {
		return nil, fmt.Errorf("%w: 仅 numeric_gte 阈值规则支持手动重武装", ErrInvalidArgument)
	}
	nowStr := s.nowFn().UTC().Format(time.RFC3339Nano)
	if err := s.store.UpdateKeywordRuleThresholdState(ctx, id, true, nil, "armed", "已手动重武装", nowStr); err != nil {
		return nil, err
	}
	return s.store.GetKeywordRule(ctx, id)
}

// ListKeywordHistory returns keyword trigger logs with optional filters.
func (s *Service) ListKeywordHistory(ctx context.Context, ruleID, peerID int64, status string, limit int) ([]KeywordHistory, error) {
	return s.store.ListKeywordHistory(ctx, ruleID, peerID, status, limit)
}

// ReserveMatchingMessage evaluates an incoming Telegram message against enabled rules for msg.PeerID
// in (priority ASC, id ASC) order:
//   - Refuses peerID == 0, outgoing, service, and broadcast channel messages.
//   - Observes & re-arms ALL enabled numeric_gte rules on msg.PeerID (even if a higher-priority
//     rule matches) so lower-priority threshold rules are never starved from re-arming.
//   - First matching rule wins for reply dispatch.
//   - Atomically reserves cooldown (and one-shot disarm) ONLY after cooldown & UNIQUE dedupe pass,
//     preventing burst replies while allowing clean rollback on queue-full, safety stop, or send error.
func (s *Service) ReserveMatchingMessage(ctx context.Context, msg IncomingMessage) (*keywordDispatchJob, bool, error) {
	if msg.PeerID == 0 || msg.Out || msg.IsService {
		return nil, false, nil
	}
	if strings.EqualFold(strings.TrimSpace(msg.PeerType), "channel") {
		return nil, false, nil
	}
	normText := NormalizeKeywordText(msg.Text)
	if normText == "" {
		return nil, false, nil
	}
	foldedText := foldWidthOnly(msg.Text)

	s.kwReserveMu.Lock()
	defer s.kwReserveMu.Unlock()

	cfg, err := s.store.GetTelegramConfig(ctx)
	if err != nil {
		return nil, false, err
	}
	if !cfg.KeywordsEnabled || strings.TrimSpace(cfg.KeywordsStopState) != "" {
		return nil, false, nil
	}

	rules, err := s.store.ListEnabledKeywordRulesByPeer(ctx, msg.PeerID)
	if err != nil || len(rules) == 0 {
		return nil, false, err
	}

	now := s.nowFn().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	budgetStart := time.Now()

	var (
		matchedRule  *KeywordRule
		matchedValue string
	)

	for i := range rules {
		rule := rules[i]
		if rule.TargetType == "channel" {
			continue
		}

		if rule.MatchType == "numeric_gte" {
			val, _, ok := ExtractLastNumericValue(msg.Text, rule.Keyword)
			if !ok {
				continue
			}
			obs := val
			if val < rule.NumericThreshold {
				// Always observe & re-arm even if a higher-priority rule already matched!
				rearmMsg := fmt.Sprintf("当前值 %d，等待达到 %d", val, rule.NumericThreshold)
				_ = s.store.UpdateKeywordRuleThresholdState(ctx, rule.ID, true, &obs, "armed", rearmMsg, nowStr)
				continue
			}
			// val >= rule.NumericThreshold
			if matchedRule != nil {
				// Still record observation without altering armed state when another higher-priority rule won.
				_ = s.store.UpdateKeywordRuleThresholdState(ctx, rule.ID, rule.ThresholdArmed, &obs, rule.LastStatus, rule.LastMessage, nowStr)
				continue
			}
			if rule.NumericRepeat {
				_ = s.store.UpdateKeywordRuleThresholdState(ctx, rule.ID, true, &obs, "matched", fmt.Sprintf("当前值 %d >= %d（重复触发）", val, rule.NumericThreshold), nowStr)
				r := rule
				matchedRule = &r
				matchedValue = strconv.FormatInt(val, 10)
			} else if !rule.ThresholdArmed {
				waitMsg := fmt.Sprintf("当前值 %d，等待跌破 %d", val, rule.NumericThreshold)
				_ = s.store.UpdateKeywordRuleThresholdState(ctx, rule.ID, false, &obs, "disarmed", waitMsg, nowStr)
			} else {
				// Record observation while keeping armed=true until cooldown + dedupe pass!
				_ = s.store.UpdateKeywordRuleThresholdState(ctx, rule.ID, true, &obs, "matched", fmt.Sprintf("当前值 %d >= %d，待发送回复", val, rule.NumericThreshold), nowStr)
				r := rule
				matchedRule = &r
				matchedValue = strconv.FormatInt(val, 10)
			}
			continue
		}

		// Non-numeric rules only need evaluation if no higher-priority rule has matched yet.
		if matchedRule != nil {
			continue
		}
		if time.Since(budgetStart) > KeywordRegexLimit {
			continue
		}

		switch rule.MatchType {
		case "contains":
			normKw := NormalizeKeywordText(rule.Keyword)
			if normKw != "" && strings.Contains(normText, normKw) {
				r := rule
				matchedRule = &r
				matchedValue = rule.Keyword
			}
		case "exact":
			normKw := NormalizeKeywordText(rule.Keyword)
			if normKw != "" && normText == normKw {
				r := rule
				matchedRule = &r
				matchedValue = rule.Keyword
			}
		case "regex":
			re, err := s.compileKeywordRegex(rule.Keyword)
			if err != nil {
				continue
			}
			if m := re.FindString(foldedText); m != "" {
				r := rule
				matchedRule = &r
				matchedValue = m
			} else if m := re.FindString(normText); m != "" {
				r := rule
				matchedRule = &r
				matchedValue = m
			}
		}
	}

	if matchedRule == nil {
		return nil, false, nil
	}

	targetName := matchedRule.TargetName
	if targetName == "" {
		targetName = msg.PeerName
	}
	targetUsername := matchedRule.TargetUsername
	if targetUsername == "" {
		targetUsername = msg.Username
	}
	recvStr := nowStr
	if !msg.ReceivedAt.IsZero() {
		recvStr = msg.ReceivedAt.UTC().Format(time.RFC3339Nano)
	}

	// Check cooldown before enqueuing; skipped writes history without disarming or enqueuing.
	if matchedRule.CooldownSeconds > 0 && strings.TrimSpace(matchedRule.LastTriggeredAt) != "" {
		lastTrig, err := time.Parse(time.RFC3339Nano, matchedRule.LastTriggeredAt)
		if err != nil {
			lastTrig, err = time.Parse(time.RFC3339, matchedRule.LastTriggeredAt)
		}
		if err == nil && now.Before(lastTrig.Add(time.Duration(matchedRule.CooldownSeconds)*time.Second)) {
			_, dup, hErr := s.store.InsertKeywordHistory(ctx, KeywordHistory{
				RuleID:          matchedRule.ID,
				RuleName:        matchedRule.Name,
				TargetPeerID:    Int64String(msg.PeerID),
				TargetName:      targetName,
				TargetUsername:  targetUsername,
				SourceMessageID: msg.MessageID,
				MatchType:       matchedRule.MatchType,
				Keyword:         matchedRule.Keyword,
				MatchedValue:    matchedValue,
				Status:          "skipped",
				Message:         "规则处于冷却时间内",
				ReceivedAt:      recvStr,
				CompletedAt:     nowStr,
			})
			if hErr != nil || dup {
				return nil, false, hErr
			}
			return nil, true, nil
		}
	}

	// Reserve history row with UNIQUE(target_peer_id, source_message_id) dedupe.
	histID, dup, err := s.store.InsertKeywordHistory(ctx, KeywordHistory{
		RuleID:          matchedRule.ID,
		RuleName:        matchedRule.Name,
		TargetPeerID:    Int64String(msg.PeerID),
		TargetName:      targetName,
		TargetUsername:  targetUsername,
		SourceMessageID: msg.MessageID,
		MatchType:       matchedRule.MatchType,
		Keyword:         matchedRule.Keyword,
		MatchedValue:    matchedValue,
		Status:          "queued",
		Message:         "已入队等待发送",
		ReceivedAt:      recvStr,
	})
	if err != nil {
		return nil, false, err
	}
	if dup {
		return nil, false, nil
	}

	// Atomically reserve cooldown (last_triggered_at) and one-shot disarm state BEFORE queuing
	// so burst messages arriving prior to async worker send cannot bypass cooldown or double-fire.
	disarmReserved := matchedRule.MatchType == "numeric_gte" && !matchedRule.NumericRepeat
	prevTriggeredAt := matchedRule.LastTriggeredAt
	if err := s.store.ReserveKeywordDispatch(ctx, matchedRule.ID, disarmReserved, nowStr); err != nil {
		_ = s.store.UpdateKeywordHistoryStatus(ctx, histID, "failed", "预留冷却状态失败", "", nowStr)
		return nil, false, err
	}

	return &keywordDispatchJob{
		historyID:           histID,
		rule:                *matchedRule,
		msg:                 msg,
		disarmReserved:      disarmReserved,
		reservedTriggeredAt: nowStr,
		prevTriggeredAt:     prevTriggeredAt,
	}, true, nil
}

// HandleIncomingMessage reserves any matching rule and enqueues it onto the bounded keyword queue (cap 100).
// If the queue is full, cooldown and one-shot disarm reservations are cleanly rolled back.
func (s *Service) HandleIncomingMessage(ctx context.Context, msg IncomingMessage) (bool, error) {
	job, matched, err := s.ReserveMatchingMessage(ctx, msg)
	if err != nil || !matched || job == nil {
		return matched, err
	}
	select {
	case s.keywordQueue <- *job:
		return true, nil
	default:
		nowStr := s.nowFn().UTC().Format(time.RFC3339Nano)
		reason := "发送队列已满 (100)，已丢弃本次触发"
		_ = s.store.UpdateKeywordHistoryStatus(ctx, job.historyID, "skipped", reason, "", nowStr)
		s.kwReserveMu.Lock()
		_ = s.store.RollbackKeywordReservation(ctx, job.rule.ID, job.disarmReserved, job.reservedTriggeredAt, job.prevTriggeredAt, "skipped", reason)
		s.kwReserveMu.Unlock()
		return true, nil
	}
}

// ProcessIncomingMessageSync reserves and immediately dispatches a matching keyword message (ideal for tests & direct hooks).
func (s *Service) ProcessIncomingMessageSync(ctx context.Context, msg IncomingMessage) (bool, error) {
	job, matched, err := s.ReserveMatchingMessage(ctx, msg)
	if err != nil || !matched || job == nil {
		return matched, err
	}
	return true, s.executeKeywordDispatch(ctx, *job)
}

func (s *Service) acquireLeaseWithWait(ctx context.Context, maxWait time.Duration) (string, error) {
	deadline := time.Now().Add(maxWait)
	for {
		owner, ok, err := s.lease.Acquire(ctx, DefaultLeaseTTL)
		if err != nil {
			return "", err
		}
		if ok {
			return owner, nil
		}
		if time.Now().After(deadline) {
			return "", ErrLeaseBusy
		}
		timer := time.NewTimer(KeywordLeasePoll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		case <-timer.C:
		}
	}
}

func (s *Service) abortBufferedKeywordJob(ctx context.Context, job keywordDispatchJob, startStr, reason string) {
	doneStr := s.nowFn().UTC().Format(time.RFC3339Nano)
	_ = s.store.UpdateKeywordHistoryStatus(ctx, job.historyID, "skipped", reason, startStr, doneStr)
	s.kwReserveMu.Lock()
	_ = s.store.RollbackKeywordReservation(ctx, job.rule.ID, job.disarmReserved, job.reservedTriggeredAt, job.prevTriggeredAt, "skipped", reason)
	s.kwReserveMu.Unlock()
}

func (s *Service) executeKeywordDispatch(ctx context.Context, job keywordDispatchJob) error {
	startStr := s.nowFn().UTC().Format(time.RFC3339Nano)

	// Guard 1: Check config before acquiring lease/session so buffered jobs abort immediately after a safety stop!
	preCfg, err := s.store.GetTelegramConfig(ctx)
	if err == nil && (!preCfg.KeywordsEnabled || strings.TrimSpace(preCfg.KeywordsStopState) != "") {
		s.abortBufferedKeywordJob(ctx, job, startStr, "关键词触发已停用或触发安全停机，已中止发送")
		return nil
	}

	_ = s.store.UpdateKeywordHistoryStatus(ctx, job.historyID, "queued", "正在获取账号租约", startStr, "")

	var aborted bool
	sendErr := s.withMTProtoClient(ctx, "keywords", KeywordLeaseWait, func(client MTProtoClient, cfg *TelegramAutomationConfig) error {
		// Guard 2: Re-check config right before sending (inside tgOpMu) in case a prior job just tripped a safety stop.
		if !cfg.KeywordsEnabled || strings.TrimSpace(cfg.KeywordsStopState) != "" {
			aborted = true
			return nil
		}
		err := client.SendMessage(ctx, Dialog{
			PeerID:     job.rule.TargetPeerID,
			AccessHash: job.rule.TargetAccessHash,
			Username:   job.rule.TargetUsername,
			Name:       job.rule.TargetName,
			Type:       job.rule.TargetType,
		}, job.rule.ResponseText)
		if err != nil {
			clean := s.redactTGError(err, cfg)
			s.handleKeywordsSafetyStop(ctx, clean, cfg)
			return clean
		}
		return nil
	})

	if aborted {
		s.abortBufferedKeywordJob(ctx, job, startStr, "关键词触发已停用或触发安全停机，已中止发送")
		return nil
	}

	doneStr := s.nowFn().UTC().Format(time.RFC3339Nano)
	if sendErr == nil {
		msg := "回复发送成功"
		if job.disarmReserved {
			msg = "回复发送成功（已触发并解除武装）"
		}
		_ = s.store.UpdateKeywordHistoryStatus(ctx, job.historyID, "success", msg, startStr, doneStr)
		_ = s.store.UpdateKeywordRuleDispatchResult(ctx, job.rule.ID, "success", msg, doneStr, doneStr)
		return nil
	}

	errText := truncateRunes(sendErr.Error(), 240)
	_ = s.store.UpdateKeywordHistoryStatus(ctx, job.historyID, "failed", errText, startStr, doneStr)
	// Restore one-shot armed state & previous cooldown timestamp on non-success so a failed send
	// never permanently disarms the rule or locks out retries on a future valid message.
	s.kwReserveMu.Lock()
	_ = s.store.RollbackKeywordReservation(ctx, job.rule.ID, job.disarmReserved, job.reservedTriggeredAt, job.prevTriggeredAt, "failed", errText)
	s.kwReserveMu.Unlock()
	return sendErr
}
