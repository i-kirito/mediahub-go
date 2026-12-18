package ops

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

type fakeEmbyTasks struct {
	tasks    []map[string]any
	started  []string
	stopped  []string
	updated  []string
	lastTask map[string]any
}

func (f *fakeEmbyTasks) ListScheduledTasks(context.Context) ([]map[string]any, error) {
	return f.tasks, nil
}
func (f *fakeEmbyTasks) GetScheduledTask(_ context.Context, taskID string) (map[string]any, error) {
	for _, task := range f.tasks {
		if id, _ := task["Id"].(string); id == taskID {
			cp := make(map[string]any, len(task))
			for k, v := range task {
				cp[k] = v
			}
			return cp, nil
		}
	}
	return nil, ErrTaskNotFound
}
func (f *fakeEmbyTasks) StartScheduledTask(_ context.Context, taskID string) error {
	f.started = append(f.started, taskID)
	return nil
}
func (f *fakeEmbyTasks) StopScheduledTask(_ context.Context, taskID string) error {
	f.stopped = append(f.stopped, taskID)
	return nil
}
func (f *fakeEmbyTasks) UpdateScheduledTask(_ context.Context, taskID string, task map[string]any) error {
	f.updated = append(f.updated, taskID)
	f.lastTask = task
	return nil
}

func TestEmbyScheduledTasksShapeTranslationsAndTriggers(t *testing.T) {
	mgr := openTestDB(t)
	fake := &fakeEmbyTasks{tasks: []map[string]any{
		{"Id": "task-1", "Name": "Scan media library", "Category": "Library", "State": "Idle", "CurrentProgressPercentage": 0, "Triggers": []any{}},
		{"Id": "task-2", "Name": "Custom Emby Task", "Category": "Maintenance", "State": "Running", "CurrentProgressPercentage": 55.5},
	}}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyTaskProvider(fake),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	r := chi.NewRouter()
	svc.MountAdminRoutes(r)

	getTasks := func(wantFirst string) (string, []map[string]any) {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/tasks", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/tasks = %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Status string `json:"status"`
			Data   []struct {
				Title string           `json:"title"`
				Tasks []map[string]any `json:"tasks"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode tasks: %v", err)
		}
		if resp.Status != "success" || len(resp.Data) != 2 {
			t.Fatalf("unexpected tasks response: %s", rec.Body.String())
		}
		if resp.Data[0].Title != "媒体库扫描" || resp.Data[1].Title != "日常维护" {
			t.Fatalf("unexpected task group titles: %+v", resp.Data)
		}
		task := resp.Data[0].Tasks[0]
		if task["Name"] != wantFirst || task["OriginalName"] != "Scan media library" {
			t.Fatalf("expected translated task name: %v", task)
		}
		if resp.Data[1].Tasks[0]["Name"] != "Custom Emby Task" || resp.Data[1].Tasks[0]["OriginalName"] != "Custom Emby Task" {
			t.Fatalf("untranslated task should keep original name: %v", resp.Data[1].Tasks[0])
		}
		return rec.Body.String(), []map[string]any{resp.Data[0].Tasks[0], resp.Data[1].Tasks[0]}
	}
	getTasks("扫描媒体库")
}
