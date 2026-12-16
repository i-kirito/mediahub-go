package ops

import (
	"net/http"
	"strings"
)

var taskCategoryTranslations = map[string]string{
	"Library":     "媒体库扫描",
	"Application": "系统与应用",
	"Maintenance": "日常维护",
	"Live TV":     "电视直播",
	"Sync":        "状态同步",
	"Plugins":     "插件自动化",
}

func (s *Service) loadTaskTranslationOverrides(r *http.Request) map[string]string {
	out := make(map[string]string)
	if s.dbReader == nil {
		return out
	}
	_ = s.ensureTaskCalendarCompatSchema(r.Context())
	rows, err := s.dbReader.QueryContext(r.Context(), `SELECT original_name, translated_name FROM task_translations`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var orig, trans string
		if rows.Scan(&orig, &trans) == nil && strings.TrimSpace(orig) != "" && strings.TrimSpace(trans) != "" {
			out[strings.TrimSpace(orig)] = strings.TrimSpace(trans)
		}
	}
	return out
}

func (s *Service) handleEmbyScheduledTasks(w http.ResponseWriter, r *http.Request) {
	tasks, err := s.embyTasks.ListScheduledTasks(r.Context())
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "error",
			"message": "操作失败，请查看日志",
		})
		return
	}
	overrides := s.loadTaskTranslationOverrides(r)

	order := make([]string, 0)
	grouped := make(map[string][]map[string]any)
	for _, rawTask := range tasks {
		if rawTask == nil {
			continue
		}
		task := make(map[string]any, len(rawTask)+1)
		for k, v := range rawTask {
			task[k] = v
		}
		origName, _ := task["Name"].(string)
		task["OriginalName"] = origName
		if translated := overrides[origName]; translated != "" {
			task["Name"] = translated
		} else if translated := commonTaskTranslations[origName]; translated != "" {
			task["Name"] = translated
		}
		category, _ := task["Category"].(string)
		category = strings.TrimSpace(category)
		if category == "" {
			category = "未分类"
		}
		if _, exists := grouped[category]; !exists {
			order = append(order, category)
		}
		grouped[category] = append(grouped[category], task)
	}
	groups := make([]map[string]any, 0, len(order))
	for _, category := range order {
		title := category
		if translated, ok := taskCategoryTranslations[category]; ok {
			title = translated
		}
		entries := grouped[category]
		if entries == nil {
			entries = []map[string]any{}
		}
		groups = append(groups, map[string]any{
			"title": title,
			"tasks": entries,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   groups,
		"total":  len(tasks),
	})
}
