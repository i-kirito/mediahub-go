package logx

import (
	"regexp"
	"strings"
)

var (
	upstreamLink       = regexp.MustCompile(`(?i)(?:\b[a-z][a-z0-9+.-]*://|//|\b(?:[a-z0-9-]+\.)+[a-z]{2,}(?:[/:?]|\b))[^\s<>"'，。；！？]*`)
	upstreamCredential = regexp.MustCompile(`(?im)["']?\b(?:authorization|(?:x[-_])?api[-_ ]?key|[a-z0-9_-]*token|cookie|password|passwd|pwd|secret|session(?:_id|_string)?|uid|cid|seid|access_code|passcode)\b["']?\s*[:=：].*$|(?:密码|口令|提取码)\s*[:=：].*$`)
	upstreamAccountID  = regexp.MustCompile(`(?im)^\s*\d+\s*$|\b\d{6,}\b|(?:账号|账户|用户|Telegram|ID)\s*(?:ID)?\s*[:：=#]?\s*\d+`)
)

// UpstreamExcerpt removes links, credential fields and account IDs before
// truncating untrusted upstream text for a diagnostic log.
func UpstreamExcerpt(message string, maxRunes int, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, RedactedValue)
		}
	}
	message = upstreamLink.ReplaceAllString(message, RedactedValue)
	message = upstreamCredential.ReplaceAllString(message, RedactedValue)
	message = upstreamAccountID.ReplaceAllString(message, RedactedValue)
	message = RedactInlineSecrets(message)
	runes := []rune(strings.Join(strings.Fields(message), " "))
	return string(runes[:max(0, min(len(runes), maxRunes))])
}
