package sysops

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func seedLegacyScrapeDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "emby-scrape-history.sqlite3")
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open legacy scrape db: %v", err)
	}
	defer conn.Close()
	stmts := []string{
		`CREATE TABLE observations (
			key TEXT PRIMARY KEY, server TEXT NOT NULL, item_id TEXT NOT NULL DEFAULT '',
			library_id TEXT NOT NULL, library_name TEXT NOT NULL, path TEXT NOT NULL,
			name TEXT NOT NULL, kind TEXT NOT NULL, tmdb TEXT NOT NULL DEFAULT '',
			season INTEGER, episode INTEGER, state TEXT NOT NULL, reasons TEXT NOT NULL,
			fingerprint TEXT NOT NULL, snapshot TEXT NOT NULL, first_seen REAL NOT NULL,
			checked_at REAL NOT NULL, source_seen REAL NOT NULL DEFAULT 0)`,
		`CREATE TABLE events (id INTEGER PRIMARY KEY, key TEXT NOT NULL, at REAL NOT NULL, event TEXT NOT NULL, detail TEXT NOT NULL)`,
		`CREATE TABLE jobs (key TEXT PRIMARY KEY, state TEXT NOT NULL, created REAL NOT NULL, updated REAL NOT NULL,
			next_check REAL NOT NULL, deadline REAL NOT NULL, attempts INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`CREATE VIEW grouped_observations_v1 AS SELECT *, (CASE
			WHEN kind='Series' AND item_id!='' THEN 'series:'||item_id
			WHEN kind='Episode' AND COALESCE(json_extract(snapshot,'$.SeriesId'),'')!=''
			THEN 'series:'||CAST(json_extract(snapshot,'$.SeriesId') AS TEXT)
			ELSE 'item:'||key END) AS group_identity FROM observations`,
		`INSERT INTO meta (key,value) VALUES
			('server','"srv-1"'),
			('libraries','[{"id":"lib1","name":"动漫","normal":true},{"id":"lib2","name":"其他","normal":false}]'),
			('heartbeat','1797333892.5'),
			('connection_error','""')`,
		`INSERT INTO observations (key,server,item_id,library_id,library_name,path,name,kind,tmdb,season,episode,state,reasons,fingerprint,snapshot,first_seen,checked_at)
			VALUES
			('k-series','srv-1','s-series','lib1','动漫','/media/a/Show','Show','Series','42',NULL,NULL,'ok','["资料完整"]','fp1','{"Name":"Show"}',100,200),
			('k-ep','srv-1','s-ep','lib1','动漫','/media/a/Show/S01E01.mkv','Show · Ep1','Episode','42',1,1,'incomplete','["缺少封面"]','fp2','{"SeriesId":"s-series","SeriesName":"Show"}',100,200)`,
		`INSERT INTO events (key,at,event,detail) VALUES ('k-ep', 201, '首次盘点', '资料不全：缺少封面')`,
		`INSERT INTO jobs (key,state,created,updated,next_check,deadline,attempts,error) VALUES ('k-ep','queued',200,200,200,2100,1,'')`,
	}
	for _, stmt := range stmts {
		if _, err := conn.Exec(stmt); err != nil {
			t.Fatalf("seed legacy scrape db (%s): %v", stmt, err)
		}
	}
	return path
}

func TestLegacyScrapeHistoryGroupsItemsAndDetail(t *testing.T) {
	path := seedLegacyScrapeDB(t)
	t.Setenv("MH_SCRAPE_HISTORY_DB", path)
	svc := NewService()
	h := svc.Routes()

	rr := doReq(t, h, http.MethodGet, "/api/scrape-history/groups?library=&state=&q=&page=1&page_size=20", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("groups status=%d body=%s", rr.Code, rr.Body.String())
	}
	var groupsResp struct {
		Status    string            `json:"status"`
		Groups    []map[string]any  `json:"groups"`
		Total     int               `json:"total"`
		Libraries []map[string]any  `json:"libraries"`
		States    map[string]string `json:"states"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &groupsResp); err != nil {
		t.Fatalf("decode groups: %v", err)
	}
	if groupsResp.Status != "success" || groupsResp.Total != 1 || len(groupsResp.Groups) != 1 {
		t.Fatalf("unexpected groups response: %s", rr.Body.String())
	}
	g := groupsResp.Groups[0]
	if g["name"] != "Show" || g["is_series"] != true || int(g["total"].(float64)) != 2 || int(g["working"].(float64)) != 1 {
		t.Fatalf("unexpected group: %v", g)
	}
	if len(groupsResp.Libraries) != 1 || groupsResp.Libraries[0]["name"] != "动漫" {
		t.Fatalf("unexpected libraries: %v", groupsResp.Libraries)
	}
	groupID, _ := g["id"].(string)
	rr = doReq(t, h, http.MethodGet, "/api/scrape-history/groups/"+groupID+"/items?page=1", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("group items status=%d body=%s", rr.Code, rr.Body.String())
	}
	var itemsResp struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &itemsResp); err != nil {
		t.Fatalf("decode items: %v", err)
	}
	if itemsResp.Total != 2 || len(itemsResp.Items) != 2 {
		t.Fatalf("unexpected group items: %s", rr.Body.String())
	}
	if itemsResp.Items[0]["kind"] != "Series" || itemsResp.Items[1]["job_state"] != "queued" {
		t.Fatalf("unexpected item ordering/fields: %v", itemsResp.Items)
	}
	if _, ok := itemsResp.Items[1]["reasons"].([]any); !ok {
		t.Fatalf("reasons must be decoded array: %v", itemsResp.Items[1])
	}

	rr = doReq(t, h, http.MethodGet, "/api/scrape-history/k-ep", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("detail status=%d body=%s", rr.Code, rr.Body.String())
	}
	var detail struct {
		Item   map[string]any   `json:"item"`
		Events []map[string]any `json:"events"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	if detail.Item["name"] != "Show · Ep1" || len(detail.Events) != 1 || detail.Events[0]["event"] != "首次盘点" {
		t.Fatalf("unexpected detail: %s", rr.Body.String())
	}
}

func TestLegacyScrapeHistoryUnavailableReturnsEmptyShape(t *testing.T) {
	t.Setenv("MH_SCRAPE_HISTORY_DB", filepath.Join(t.TempDir(), "missing.sqlite3"))
	svc := NewService()
	h := svc.Routes()
	rr := doReq(t, h, http.MethodGet, "/api/scrape-history/groups?page=1&page_size=20", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("groups fallback status=%d body=%s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode fallback: %v", err)
	}
	if resp["status"] != "success" || resp["total"].(float64) != 0 {
		t.Fatalf("unexpected fallback shape: %s", rr.Body.String())
	}
}

func TestLegacyScrapeHistoryGroupsPaginationAndFilters(t *testing.T) {
	path := seedLegacyScrapeDB(t)
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open seeded legacy scrape db: %v", err)
	}
	for i := 1; i <= 21; i++ {
		checkedAt := 300 + i
		if _, err := conn.Exec(`INSERT INTO observations
			(key,server,item_id,library_id,library_name,path,name,kind,tmdb,season,episode,state,reasons,fingerprint,snapshot,first_seen,checked_at)
			VALUES (?, 'srv-1', ?, 'lib1', '动漫', ?, ?, 'Series', ?, NULL, NULL, 'ok', '["资料完整"]', ?, ?, 100, ?)`,
			fmt.Sprintf("k-extra-%02d", i), fmt.Sprintf("s-extra-%02d", i),
			fmt.Sprintf("/media/a/Drama %02d", i), fmt.Sprintf("Drama %02d", i),
			fmt.Sprintf("%d", 5000+i), fmt.Sprintf("fp-extra-%02d", i),
			fmt.Sprintf(`{"Name":"Drama %02d"}`, i), checkedAt); err != nil {
			conn.Close()
			t.Fatalf("seed extra observation %d: %v", i, err)
		}
	}
	// Non-visible libraries must stay excluded from totals and pages.
	if _, err := conn.Exec(`INSERT INTO observations
		(key,server,item_id,library_id,library_name,path,name,kind,tmdb,season,episode,state,reasons,fingerprint,snapshot,first_seen,checked_at)
		VALUES ('k-hidden','srv-1','s-hidden','lib2','其他','/media/b/Hidden','Hidden','Series','9999',NULL,NULL,'ok','[]','fp-hidden','{"Name":"Hidden"}',100,999)`); err != nil {
		conn.Close()
		t.Fatalf("seed hidden observation: %v", err)
	}
	// One failed job so the error filter exercises the jobs join path in count/page queries.
	if _, err := conn.Exec(`INSERT INTO jobs (key,state,created,updated,next_check,deadline,attempts,error)
		VALUES ('k-extra-21','error',300,300,300,2100,2,'boom')`); err != nil {
		conn.Close()
		t.Fatalf("seed error job: %v", err)
	}
	conn.Close()

	t.Setenv("MH_SCRAPE_HISTORY_DB", path)
	svc := NewService()
	h := svc.Routes()

	type groupsPage struct {
		Status      string           `json:"status"`
		Groups      []map[string]any `json:"groups"`
		Total       int              `json:"total"`
		RecordTotal int              `json:"record_total"`
		Page        int              `json:"page"`
		Pages       int              `json:"pages"`
		PageSize    int              `json:"page_size"`
	}
	getGroups := func(query string) groupsPage {
		t.Helper()
		rr := doReq(t, h, http.MethodGet, "/api/scrape-history/groups?"+query, nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("groups(%s) status=%d body=%s", query, rr.Code, rr.Body.String())
		}
		var out groupsPage
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode groups(%s): %v", query, err)
		}
		return out
	}

	first := getGroups("page=1&page_size=10")
	if first.Total != 22 || first.RecordTotal != 23 || first.Pages != 3 || len(first.Groups) != 10 {
		t.Fatalf("unexpected first page metadata: total=%d records=%d pages=%d len=%d", first.Total, first.RecordTotal, first.Pages, len(first.Groups))
	}
	if first.Groups[0]["name"] != "Drama 21" || first.Groups[9]["name"] != "Drama 12" {
		t.Fatalf("unexpected first page ordering: first=%v last=%v", first.Groups[0]["name"], first.Groups[9]["name"])
	}
	last := getGroups("page=99&page_size=10")
	if last.Page != 3 || len(last.Groups) != 2 || last.Groups[0]["name"] != "Drama 01" || last.Groups[1]["name"] != "Show" {
		t.Fatalf("unexpected clamped last page: page=%d groups=%v", last.Page, last.Groups)
	}

	working := getGroups("state=working&page=1&page_size=20")
	if working.Total != 1 || working.RecordTotal != 1 || len(working.Groups) != 1 || working.Groups[0]["name"] != "Show" {
		t.Fatalf("unexpected working filter: total=%d records=%d groups=%v", working.Total, working.RecordTotal, working.Groups)
	}
	if int(working.Groups[0]["working"].(float64)) != 1 || int(working.Groups[0]["total"].(float64)) != 1 {
		t.Fatalf("unexpected working group counts: %v", working.Groups[0])
	}

	failed := getGroups("state=error&page=1&page_size=20")
	if failed.Total != 1 || failed.RecordTotal != 1 || len(failed.Groups) != 1 || failed.Groups[0]["name"] != "Drama 21" {
		t.Fatalf("unexpected error filter: total=%d records=%d groups=%v", failed.Total, failed.RecordTotal, failed.Groups)
	}
	if int(failed.Groups[0]["errors"].(float64)) != 1 {
		t.Fatalf("unexpected error group counts: %v", failed.Groups[0])
	}

	search := getGroups("q=Show&page=1&page_size=20")
	if search.Total != 1 || search.RecordTotal != 2 || len(search.Groups) != 1 || search.Groups[0]["name"] != "Show" {
		t.Fatalf("unexpected q filter: total=%d records=%d groups=%v", search.Total, search.RecordTotal, search.Groups)
	}
}
