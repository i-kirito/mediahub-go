package sysops

import (
	"encoding/json"
	"regexp"
	"strings"

	"mediahub-go/internal/platform/logx"
)

const redactedValue = "[REDACTED]"

var (
	reJSONSensitiveField = regexp.MustCompile(`(?i)("[^"]*(?:token|cookie|password|passwd|pwd|secret|api[_-]?key|authorization|credential|private[_-]?key|session[_-]?id)[^"]*"\s*:\s*)("[^"]*"|[^,}\]]+)`)
	reHeaderCookie       = regexp.MustCompile(`(?i)\b(cookie|set-cookie|authorization|x-emby-token|x-mediabrowser-token|x-api-key)(\s*[:=]\s*)([^;\r\n]+)`)
	reQuerySecret        = regexp.MustCompile(`(?i)([?&](?:token|api_key|apikey|password|secret|cookie|session_id|access_token|refresh_token)=)([^&\s"']+)`)
)

// isSensitiveKey reports whether a structured key name should have its value redacted.
func isSensitiveKey(key string) bool {
	if logx.IsSensitiveKey(key) {
		return true
	}
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "" {
		return false
	}
	for _, sub := range []string{
		"token",
		"cookie",
		"password",
		"passwd",
		"pwd",
		"secret",
		"api_key",
		"apikey",
		"api-key",
		"authorization",
		"credential",
		"private_key",
		"privatekey",
		"session_id",
		"sessionid",
		"set-cookie",
	} {
		if strings.Contains(k, sub) {
			return true
		}
	}
	return false
}

// SanitizeMap recursively clones a map[string]any and redacts any sensitive keys
// as well as inline secrets inside nested string values.
func SanitizeMap(input map[string]any) map[string]any {
	if input == nil {
		return nil
	}
	out := make(map[string]any, len(input))
	for k, v := range input {
		if isSensitiveKey(k) {
			out[k] = redactedValue
			continue
		}
		out[k] = sanitizeAny(v)
	}
	return out
}

func sanitizeAny(v any) any {
	switch tv := v.(type) {
	case map[string]any:
		return SanitizeMap(tv)
	case []any:
		out := make([]any, len(tv))
		for i, item := range tv {
			out[i] = sanitizeAny(item)
		}
		return out
	case []string:
		out := make([]string, len(tv))
		for i, item := range tv {
			out[i] = SanitizeText(item)
		}
		return out
	case string:
		return SanitizeText(tv)
	default:
		return v
	}
}

// SanitizeText scrubs tokens, cookies, passwords, secrets, Bearer headers, and JSON secret fields
// from free-form text or serialized JSON strings.
func SanitizeText(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	// If raw is valid JSON object/array, parse and sanitize structurally first.
	if strings.HasPrefix(trimmed, "{") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(trimmed), &obj); err == nil {
			cleaned := SanitizeMap(obj)
			if encoded, err := json.Marshal(cleaned); err == nil {
				return string(encoded)
			}
		}
	} else if strings.HasPrefix(trimmed, "[") {
		var arr []any
		if err := json.Unmarshal([]byte(trimmed), &arr); err == nil {
			cleaned := sanitizeAny(arr)
			if encoded, err := json.Marshal(cleaned); err == nil {
				return string(encoded)
			}
		}
	}

	out := logx.RedactInlineSecrets(trimmed)
	out = reQuerySecret.ReplaceAllString(out, "${1}"+redactedValue)
	out = reHeaderCookie.ReplaceAllString(out, "${1}${2}"+redactedValue)
	out = reJSONSensitiveField.ReplaceAllString(out, `${1}"`+redactedValue+`"`)
	return out
}

// SanitizeAuditEntry returns a scrubbed copy of an AuditEntry safe for persistent storage.
func SanitizeAuditEntry(entry AuditEntry) AuditEntry {
	cleaned := entry
	cleaned.UserID = strings.TrimSpace(entry.UserID)
	cleaned.UserName = strings.TrimSpace(entry.UserName)
	cleaned.Action = strings.TrimSpace(entry.Action)
	cleaned.ResourceType = strings.TrimSpace(entry.ResourceType)
	cleaned.ResourceID = SanitizeText(entry.ResourceID)
	cleaned.IPAddress = strings.TrimSpace(entry.IPAddress)
	cleaned.UserAgent = SanitizeText(entry.UserAgent)
	cleaned.Status = strings.TrimSpace(entry.Status)
	if cleaned.Status == "" {
		cleaned.Status = "success"
	}

	var detailsText string
	if len(entry.DetailsMap) > 0 {
		scrubbedMap := SanitizeMap(entry.DetailsMap)
		if rawDetails := strings.TrimSpace(entry.Details); rawDetails != "" {
			if _, exists := scrubbedMap["message"]; !exists {
				scrubbedMap["message"] = SanitizeText(rawDetails)
			}
		}
		if b, err := json.Marshal(scrubbedMap); err == nil {
			detailsText = string(b)
		}
		cleaned.DetailsMap = scrubbedMap
	} else {
		detailsText = SanitizeText(entry.Details)
	}
	cleaned.Details = detailsText
	return cleaned
}
