package coverstudio

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	defaultHistoryRetention = 80
	defaultBackupRetention  = 50
)

var safeUUIDFilenameRe = regexp.MustCompile(`^[a-f0-9-]{36}\.[a-z0-9]{2,5}$`)

// Store manages SQLite persistence and sandboxed file storage under
// <MH_DATA_DIR>/cover_studio/{assets,fonts,history,backups}.
type Store struct {
	reader  *sql.DB
	writer  *sql.DB
	rootDir string
	nowFn   func() time.Time

	schemaMu sync.Mutex

	// In-memory fallback when SQLite handles are nil (e.g. lightweight unit tests).
	memMu        sync.RWMutex
	memProjects  map[string]Project
	memTemplates map[string]Template
	memAssets    map[string]Asset
	memFonts     map[string]FontRecord
	memJobs      map[string]Job
	memSchedules map[string]Schedule
	memHistory   map[string]HistoryRecord
	memBackups   map[string]BackupRecord
	memMPState   map[string]string
}

// NewStore creates a Cover Studio Store rooted at filepath.Join(dataDir, "cover_studio").
func NewStore(reader, writer *sql.DB, dataDir string, nowFn func() time.Time) *Store {
	if reader == nil && writer != nil {
		reader = writer
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	root := ""
	if strings.TrimSpace(dataDir) != "" {
		root = filepath.Join(filepath.Clean(dataDir), "cover_studio")
	}
	return &Store{
		reader:       reader,
		writer:       writer,
		rootDir:      root,
		nowFn:        nowFn,
		memProjects:  make(map[string]Project),
		memTemplates: make(map[string]Template),
		memAssets:    make(map[string]Asset),
		memFonts:     make(map[string]FontRecord),
		memJobs:      make(map[string]Job),
		memSchedules: make(map[string]Schedule),
		memHistory:   make(map[string]HistoryRecord),
		memBackups:   make(map[string]BackupRecord),
		memMPState:   make(map[string]string),
	}
}

func (s *Store) nowStr() string {
	return s.nowFn().UTC().Format(SQLiteTimeLayout)
}

// SubDir returns the sanitized absolute subdirectory path for kind in {assets,fonts,history,backups,local_preview}.
func (s *Store) SubDir(kind string) (string, error) {
	switch kind {
	case "assets", "fonts", "history", "backups", "local_preview":
	default:
		return "", fmt.Errorf("%w: invalid storage category %q", ErrInvalidArgument, kind)
	}
	if s.rootDir == "" {
		return "", fmt.Errorf("%w: data directory not configured", ErrInvalidArgument)
	}
	dir := filepath.Clean(filepath.Join(s.rootDir, kind))
	rootClean := filepath.Clean(s.rootDir)
	if dir != rootClean && !strings.HasPrefix(dir, rootClean+string(os.PathSeparator)) {
		return "", ErrPathTraversal
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

// SafePath validates filename against strict UUID + ext pattern and directory containment.
func (s *Store) SafePath(kind, filename string) (string, error) {
	fn := strings.TrimSpace(filename)
	if fn == "" || strings.Contains(fn, "/") || strings.Contains(fn, "\\") || strings.Contains(fn, "..") || !safeUUIDFilenameRe.MatchString(fn) {
		return "", ErrPathTraversal
	}
	dir, err := s.SubDir(kind)
	if err != nil {
		return "", err
	}
	full := filepath.Clean(filepath.Join(dir, fn))
	if !strings.HasPrefix(full, dir+string(os.PathSeparator)) {
		return "", ErrPathTraversal
	}
	return full, nil
}

// WriteBlob persists raw bytes under a fresh UUID filename in the given storage category.
func (s *Store) WriteBlob(kind, ext string, data []byte) (string, error) {
	cleanExt := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(ext), "."))
	switch cleanExt {
	case "png", "jpg", "jpeg", "gif", "webp", "ttf", "otf", "ttc":
	default:
		return "", fmt.Errorf("%w: unsupported file extension %q", ErrUnsupportedMedia, ext)
	}
	filename := uuid.NewString() + "." + cleanExt
	full, err := s.SafePath(kind, filename)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(full, data, 0o640); err != nil {
		return "", err
	}
	return filename, nil
}

// ReadBlob safely reads a stored file by category and UUID filename.
func (s *Store) ReadBlob(kind, filename string) ([]byte, error) {
	full, err := s.SafePath(kind, filename)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(full)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return raw, nil
}

// DeleteBlob safely removes a stored file if present.
func (s *Store) DeleteBlob(kind, filename string) {
	if strings.TrimSpace(filename) == "" {
		return
	}
	if full, err := s.SafePath(kind, filename); err == nil {
		_ = os.Remove(full)
	}
}

// EnsureSchema idempotently initializes all Cover Studio SQLite tables and storage subdirectories.
func (s *Store) EnsureSchema(ctx context.Context) error {
	if s.rootDir != "" {
		for _, sub := range []string{"assets", "fonts", "history", "backups", "local_preview"} {
			if _, err := s.SubDir(sub); err != nil {
				return err
			}
		}
	}
	if s == nil || s.writer == nil {
		return nil
	}
	s.schemaMu.Lock()
	defer s.schemaMu.Unlock()

	ddls := []string{
		`CREATE TABLE IF NOT EXISTS cover_studio_projects (
			library_id TEXT PRIMARY KEY,
			library_name TEXT NOT NULL DEFAULT '',
			design_json TEXT NOT NULL DEFAULT '{}',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS cover_studio_templates (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			mode TEXT NOT NULL DEFAULT 'subx',
			tags_json TEXT NOT NULL DEFAULT '[]',
			design_json TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS cover_studio_assets (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL DEFAULT '',
			category TEXT NOT NULL DEFAULT 'poster',
			source TEXT NOT NULL DEFAULT 'upload',
			library_id TEXT NOT NULL DEFAULT '',
			item_id TEXT NOT NULL DEFAULT '',
			mime_type TEXT NOT NULL DEFAULT 'image/png',
			width INTEGER NOT NULL DEFAULT 0,
			height INTEGER NOT NULL DEFAULT 0,
			size_bytes INTEGER NOT NULL DEFAULT 0,
			filename TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_cs_assets_lib ON cover_studio_assets (library_id, created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS cover_studio_fonts (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			family TEXT NOT NULL DEFAULT '',
			format TEXT NOT NULL DEFAULT 'ttf',
			has_cjk INTEGER NOT NULL DEFAULT 0,
			size_bytes INTEGER NOT NULL DEFAULT 0,
			filename TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS cover_studio_jobs (
			id TEXT PRIMARY KEY,
			kind TEXT NOT NULL DEFAULT 'single',
			status TEXT NOT NULL DEFAULT 'pending',
			library_ids_json TEXT NOT NULL DEFAULT '[]',
			apply_to_server INTEGER NOT NULL DEFAULT 0,
			total_count INTEGER NOT NULL DEFAULT 0,
			done_count INTEGER NOT NULL DEFAULT 0,
			success_count INTEGER NOT NULL DEFAULT 0,
			failed_count INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			output_mime TEXT NOT NULL DEFAULT '',
			output_history_id TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			finished_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_cs_jobs_created ON cover_studio_jobs (created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS cover_studio_schedules (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			cron_expr TEXT NOT NULL,
			timezone TEXT NOT NULL DEFAULT 'Asia/Shanghai',
			library_ids_json TEXT NOT NULL DEFAULT '[]',
			template_id TEXT NOT NULL DEFAULT '',
			apply_to_server INTEGER NOT NULL DEFAULT 1,
			enabled INTEGER NOT NULL DEFAULT 1,
			last_run_at TEXT NOT NULL DEFAULT '',
			last_status TEXT NOT NULL DEFAULT '',
			last_error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS cover_studio_history (
			id TEXT PRIMARY KEY,
			job_id TEXT NOT NULL DEFAULT '',
			library_id TEXT NOT NULL DEFAULT '',
			library_name TEXT NOT NULL DEFAULT '',
			mode TEXT NOT NULL DEFAULT 'fbz',
			style_or_layout TEXT NOT NULL DEFAULT '',
			format TEXT NOT NULL DEFAULT 'png',
			mime_type TEXT NOT NULL DEFAULT 'image/png',
			width INTEGER NOT NULL DEFAULT 0,
			height INTEGER NOT NULL DEFAULT 0,
			size_bytes INTEGER NOT NULL DEFAULT 0,
			applied INTEGER NOT NULL DEFAULT 0,
			upload_target TEXT NOT NULL DEFAULT '',
			filename TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_cs_history_created ON cover_studio_history (created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS cover_studio_backups (
			id TEXT PRIMARY KEY,
			library_id TEXT NOT NULL,
			library_name TEXT NOT NULL DEFAULT '',
			mime_type TEXT NOT NULL DEFAULT 'image/jpeg',
			size_bytes INTEGER NOT NULL DEFAULT 0,
			filename TEXT NOT NULL,
			restored_at TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_cs_backups_created ON cover_studio_backups (created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS cover_studio_mp_state (
			key TEXT PRIMARY KEY,
			value_json TEXT NOT NULL DEFAULT '{}',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
	}
	for _, ddl := range ddls {
		if _, err := s.writer.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("coverstudio ensure schema: %w", err)
		}
	}
	return nil
}

// ---------------- Projects ----------------

func (s *Store) ListProjects(ctx context.Context) ([]Project, error) {
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make([]Project, 0, len(s.memProjects))
		for _, p := range s.memProjects {
			out = append(out, p)
		}
		return out, nil
	}
	rows, err := s.reader.QueryContext(ctx, `SELECT library_id, library_name, design_json, updated_at FROM cover_studio_projects ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Project, 0)
	for rows.Next() {
		var p Project
		var raw string
		if err := rows.Scan(&p.LibraryID, &p.LibraryName, &raw, &p.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(raw), &p.Design)
		p.Design = NormalizeDesign(p.Design)
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) GetProject(ctx context.Context, libraryID string) (*Project, error) {
	libID := strings.TrimSpace(libraryID)
	if libID == "" {
		return nil, ErrInvalidArgument
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		p, ok := s.memProjects[libID]
		if !ok {
			return nil, ErrNotFound
		}
		return &p, nil
	}
	var p Project
	var raw string
	err := s.reader.QueryRowContext(ctx, `SELECT library_id, library_name, design_json, updated_at FROM cover_studio_projects WHERE library_id = ?`, libID).
		Scan(&p.LibraryID, &p.LibraryName, &raw, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(raw), &p.Design)
	p.Design = NormalizeDesign(p.Design)
	return &p, nil
}

func (s *Store) SaveProject(ctx context.Context, p Project) (Project, error) {
	p.LibraryID = strings.TrimSpace(p.LibraryID)
	if p.LibraryID == "" {
		return Project{}, fmt.Errorf("%w: library_id is required", ErrInvalidArgument)
	}
	p.Design = NormalizeDesign(p.Design)
	p.UpdatedAt = s.nowStr()
	if s.writer == nil {
		s.memMu.Lock()
		s.memProjects[p.LibraryID] = p
		s.memMu.Unlock()
		return p, nil
	}
	raw, _ := json.Marshal(p.Design)
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO cover_studio_projects (library_id, library_name, design_json, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(library_id) DO UPDATE SET
			library_name = excluded.library_name,
			design_json = excluded.design_json,
			updated_at = excluded.updated_at`,
		p.LibraryID, p.LibraryName, string(raw), p.UpdatedAt)
	return p, err
}

func (s *Store) DeleteProject(ctx context.Context, libraryID string) error {
	libID := strings.TrimSpace(libraryID)
	if libID == "" {
		return ErrInvalidArgument
	}
	if s.writer == nil {
		s.memMu.Lock()
		delete(s.memProjects, libID)
		s.memMu.Unlock()
		return nil
	}
	_, err := s.writer.ExecContext(ctx, `DELETE FROM cover_studio_projects WHERE library_id = ?`, libID)
	return err
}

// ---------------- Templates ----------------

func (s *Store) ListTemplates(ctx context.Context) ([]Template, error) {
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make([]Template, 0, len(s.memTemplates))
		for _, t := range s.memTemplates {
			out = append(out, t)
		}
		return out, nil
	}
	rows, err := s.reader.QueryContext(ctx, `SELECT id, name, description, mode, tags_json, design_json, created_at, updated_at FROM cover_studio_templates ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Template, 0)
	for rows.Next() {
		var t Template
		var tagsRaw, designRaw string
		if err := rows.Scan(&t.ID, &t.Name, &t.Description, &t.Mode, &tagsRaw, &designRaw, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(tagsRaw), &t.Tags)
		_ = json.Unmarshal([]byte(designRaw), &t.Design)
		t.Design = NormalizeDesign(t.Design)
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) GetTemplate(ctx context.Context, id string) (*Template, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrInvalidArgument
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		t, ok := s.memTemplates[id]
		if !ok {
			return nil, ErrNotFound
		}
		return &t, nil
	}
	var t Template
	var tagsRaw, designRaw string
	err := s.reader.QueryRowContext(ctx, `SELECT id, name, description, mode, tags_json, design_json, created_at, updated_at FROM cover_studio_templates WHERE id = ?`, id).
		Scan(&t.ID, &t.Name, &t.Description, &t.Mode, &tagsRaw, &designRaw, &t.CreatedAt, &t.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(tagsRaw), &t.Tags)
	_ = json.Unmarshal([]byte(designRaw), &t.Design)
	t.Design = NormalizeDesign(t.Design)
	return &t, nil
}

func (s *Store) SaveTemplate(ctx context.Context, t Template) (Template, error) {
	t.Name = strings.TrimSpace(t.Name)
	if t.Name == "" {
		return Template{}, fmt.Errorf("%w: template name is required", ErrInvalidArgument)
	}
	now := s.nowStr()
	if strings.TrimSpace(t.ID) == "" {
		t.ID = uuid.NewString()
		t.CreatedAt = now
	}
	if t.CreatedAt == "" {
		t.CreatedAt = now
	}
	t.UpdatedAt = now
	t.Design = NormalizeDesign(t.Design)
	t.Mode = t.Design.Mode
	if t.Tags == nil {
		t.Tags = []string{}
	}
	if s.writer == nil {
		s.memMu.Lock()
		s.memTemplates[t.ID] = t
		s.memMu.Unlock()
		return t, nil
	}
	tagsRaw, _ := json.Marshal(t.Tags)
	designRaw, _ := json.Marshal(t.Design)
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO cover_studio_templates (id, name, description, mode, tags_json, design_json, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			description = excluded.description,
			mode = excluded.mode,
			tags_json = excluded.tags_json,
			design_json = excluded.design_json,
			updated_at = excluded.updated_at`,
		t.ID, t.Name, t.Description, t.Mode, string(tagsRaw), string(designRaw), t.CreatedAt, t.UpdatedAt)
	return t, err
}

func (s *Store) DeleteTemplate(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return ErrInvalidArgument
	}
	if s.writer == nil {
		s.memMu.Lock()
		delete(s.memTemplates, id)
		s.memMu.Unlock()
		return nil
	}
	res, err := s.writer.ExecContext(ctx, `DELETE FROM cover_studio_templates WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------------- Assets ----------------

func (s *Store) ListAssets(ctx context.Context, libraryID string) ([]Asset, error) {
	libID := strings.TrimSpace(libraryID)
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make([]Asset, 0, len(s.memAssets))
		for _, a := range s.memAssets {
			if libID != "" && a.LibraryID != libID {
				continue
			}
			out = append(out, a)
		}
		return out, nil
	}
	q := `SELECT id, name, category, source, library_id, item_id, mime_type, width, height, size_bytes, filename, created_at FROM cover_studio_assets`
	var args []any
	if libID != "" {
		q += ` WHERE library_id = ?`
		args = append(args, libID)
	}
	q += ` ORDER BY created_at DESC LIMIT 300`
	rows, err := s.reader.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Asset, 0)
	for rows.Next() {
		var a Asset
		if err := rows.Scan(&a.ID, &a.Name, &a.Category, &a.Source, &a.LibraryID, &a.ItemID, &a.MimeType, &a.Width, &a.Height, &a.SizeBytes, &a.Filename, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) GetAsset(ctx context.Context, id string) (*Asset, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrInvalidArgument
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		a, ok := s.memAssets[id]
		if !ok {
			return nil, ErrNotFound
		}
		return &a, nil
	}
	var a Asset
	err := s.reader.QueryRowContext(ctx, `SELECT id, name, category, source, library_id, item_id, mime_type, width, height, size_bytes, filename, created_at FROM cover_studio_assets WHERE id = ?`, id).
		Scan(&a.ID, &a.Name, &a.Category, &a.Source, &a.LibraryID, &a.ItemID, &a.MimeType, &a.Width, &a.Height, &a.SizeBytes, &a.Filename, &a.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func (s *Store) InsertAsset(ctx context.Context, a Asset) (Asset, error) {
	if strings.TrimSpace(a.ID) == "" {
		a.ID = uuid.NewString()
	}
	if a.CreatedAt == "" {
		a.CreatedAt = s.nowStr()
	}
	if s.writer == nil {
		s.memMu.Lock()
		s.memAssets[a.ID] = a
		s.memMu.Unlock()
		return a, nil
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO cover_studio_assets (id, name, category, source, library_id, item_id, mime_type, width, height, size_bytes, filename, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.Name, a.Category, a.Source, a.LibraryID, a.ItemID, a.MimeType, a.Width, a.Height, a.SizeBytes, a.Filename, a.CreatedAt)
	return a, err
}

func (s *Store) DeleteAsset(ctx context.Context, id string) (*Asset, error) {
	a, err := s.GetAsset(ctx, id)
	if err != nil {
		return nil, err
	}
	if s.writer == nil {
		s.memMu.Lock()
		delete(s.memAssets, a.ID)
		s.memMu.Unlock()
	} else {
		if _, err := s.writer.ExecContext(ctx, `DELETE FROM cover_studio_assets WHERE id = ?`, a.ID); err != nil {
			return nil, err
		}
	}
	s.DeleteBlob("assets", a.Filename)
	return a, nil
}

// ---------------- Fonts ----------------

func (s *Store) ListUploadedFonts(ctx context.Context) ([]FontRecord, error) {
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make([]FontRecord, 0, len(s.memFonts))
		for _, f := range s.memFonts {
			out = append(out, f)
		}
		return out, nil
	}
	rows, err := s.reader.QueryContext(ctx, `SELECT id, name, family, format, has_cjk, size_bytes, filename, created_at FROM cover_studio_fonts ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]FontRecord, 0)
	for rows.Next() {
		var f FontRecord
		var hasCJK int
		if err := rows.Scan(&f.ID, &f.Name, &f.Family, &f.Format, &hasCJK, &f.SizeBytes, &f.Filename, &f.CreatedAt); err != nil {
			return nil, err
		}
		f.Source = "upload"
		f.HasCJK = hasCJK != 0
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Store) InsertFont(ctx context.Context, f FontRecord) (FontRecord, error) {
	if strings.TrimSpace(f.ID) == "" {
		f.ID = uuid.NewString()
	}
	if f.CreatedAt == "" {
		f.CreatedAt = s.nowStr()
	}
	f.Source = "upload"
	if s.writer == nil {
		s.memMu.Lock()
		s.memFonts[f.ID] = f
		s.memMu.Unlock()
		return f, nil
	}
	hasCJK := 0
	if f.HasCJK {
		hasCJK = 1
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO cover_studio_fonts (id, name, family, format, has_cjk, size_bytes, filename, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		f.ID, f.Name, f.Family, f.Format, hasCJK, f.SizeBytes, f.Filename, f.CreatedAt)
	return f, err
}

func (s *Store) DeleteFont(ctx context.Context, id string) (*FontRecord, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrInvalidArgument
	}
	fonts, err := s.ListUploadedFonts(ctx)
	if err != nil {
		return nil, err
	}
	var target *FontRecord
	for i := range fonts {
		if fonts[i].ID == id {
			target = &fonts[i]
			break
		}
	}
	if target == nil {
		return nil, ErrNotFound
	}
	if s.writer == nil {
		s.memMu.Lock()
		delete(s.memFonts, id)
		s.memMu.Unlock()
	} else {
		if _, err := s.writer.ExecContext(ctx, `DELETE FROM cover_studio_fonts WHERE id = ?`, id); err != nil {
			return nil, err
		}
	}
	s.DeleteBlob("fonts", target.Filename)
	return target, nil
}

// ---------------- Jobs ----------------

func (s *Store) SaveJob(ctx context.Context, j Job) (Job, error) {
	now := s.nowStr()
	if strings.TrimSpace(j.ID) == "" {
		j.ID = uuid.NewString()
	}
	if j.CreatedAt == "" {
		j.CreatedAt = now
	}
	j.UpdatedAt = now
	if j.LibraryIDs == nil {
		j.LibraryIDs = []string{}
	}
	if s.writer == nil {
		s.memMu.Lock()
		if existing, ok := s.memJobs[j.ID]; ok && existing.Status == "cancelled" {
			j.Status = "cancelled"
			if existing.FinishedAt != "" {
				j.FinishedAt = existing.FinishedAt
			}
		}
		s.memJobs[j.ID] = j
		s.memMu.Unlock()
		return j, nil
	}
	libsRaw, _ := json.Marshal(j.LibraryIDs)
	applyInt := 0
	if j.ApplyToServer {
		applyInt = 1
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO cover_studio_jobs (
			id, kind, status, library_ids_json, apply_to_server,
			total_count, done_count, success_count, failed_count,
			last_error, output_mime, output_history_id, created_at, updated_at, finished_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			status = CASE WHEN cover_studio_jobs.status = 'cancelled' THEN 'cancelled' ELSE excluded.status END,
			done_count = excluded.done_count,
			success_count = excluded.success_count,
			failed_count = excluded.failed_count,
			last_error = excluded.last_error,
			output_mime = excluded.output_mime,
			output_history_id = excluded.output_history_id,
			updated_at = excluded.updated_at,
			finished_at = CASE WHEN cover_studio_jobs.status = 'cancelled' AND cover_studio_jobs.finished_at != '' THEN cover_studio_jobs.finished_at ELSE excluded.finished_at END`,
		j.ID, j.Kind, j.Status, string(libsRaw), applyInt,
		j.TotalCount, j.DoneCount, j.SuccessCount, j.FailedCount,
		j.LastError, j.OutputMime, j.OutputHistoryID, j.CreatedAt, j.UpdatedAt, j.FinishedAt)
	return j, err
}

func (s *Store) GetJob(ctx context.Context, id string) (*Job, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrInvalidArgument
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		j, ok := s.memJobs[id]
		if !ok {
			return nil, ErrNotFound
		}
		return &j, nil
	}
	var j Job
	var libsRaw string
	var applyInt int
	err := s.reader.QueryRowContext(ctx, `
		SELECT id, kind, status, library_ids_json, apply_to_server,
		       total_count, done_count, success_count, failed_count,
		       last_error, output_mime, output_history_id, created_at, updated_at, finished_at
		FROM cover_studio_jobs WHERE id = ?`, id).
		Scan(&j.ID, &j.Kind, &j.Status, &libsRaw, &applyInt,
			&j.TotalCount, &j.DoneCount, &j.SuccessCount, &j.FailedCount,
			&j.LastError, &j.OutputMime, &j.OutputHistoryID, &j.CreatedAt, &j.UpdatedAt, &j.FinishedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	j.ApplyToServer = applyInt != 0
	_ = json.Unmarshal([]byte(libsRaw), &j.LibraryIDs)
	return &j, nil
}

func (s *Store) ListJobs(ctx context.Context, limit int) ([]Job, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make([]Job, 0, len(s.memJobs))
		for _, j := range s.memJobs {
			out = append(out, j)
		}
		return out, nil
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, kind, status, library_ids_json, apply_to_server,
		       total_count, done_count, success_count, failed_count,
		       last_error, output_mime, output_history_id, created_at, updated_at, finished_at
		FROM cover_studio_jobs ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Job, 0)
	for rows.Next() {
		var j Job
		var libsRaw string
		var applyInt int
		if err := rows.Scan(&j.ID, &j.Kind, &j.Status, &libsRaw, &applyInt,
			&j.TotalCount, &j.DoneCount, &j.SuccessCount, &j.FailedCount,
			&j.LastError, &j.OutputMime, &j.OutputHistoryID, &j.CreatedAt, &j.UpdatedAt, &j.FinishedAt); err != nil {
			return nil, err
		}
		j.ApplyToServer = applyInt != 0
		_ = json.Unmarshal([]byte(libsRaw), &j.LibraryIDs)
		out = append(out, j)
	}
	return out, rows.Err()
}

// ---------------- Schedules ----------------

func (s *Store) ListSchedules(ctx context.Context) ([]Schedule, error) {
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make([]Schedule, 0, len(s.memSchedules))
		for _, sc := range s.memSchedules {
			out = append(out, sc)
		}
		return out, nil
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, name, cron_expr, timezone, library_ids_json, template_id,
		       apply_to_server, enabled, last_run_at, last_status, last_error, created_at, updated_at
		FROM cover_studio_schedules ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Schedule, 0)
	for rows.Next() {
		var sc Schedule
		var libsRaw string
		var applyInt, enInt int
		if err := rows.Scan(&sc.ID, &sc.Name, &sc.CronExpr, &sc.Timezone, &libsRaw, &sc.TemplateID,
			&applyInt, &enInt, &sc.LastRunAt, &sc.LastStatus, &sc.LastError, &sc.CreatedAt, &sc.UpdatedAt); err != nil {
			return nil, err
		}
		sc.ApplyToServer = applyInt != 0
		sc.Enabled = enInt != 0
		_ = json.Unmarshal([]byte(libsRaw), &sc.LibraryIDs)
		out = append(out, sc)
	}
	return out, rows.Err()
}

func (s *Store) SaveSchedule(ctx context.Context, sc Schedule) (Schedule, error) {
	now := s.nowStr()
	if strings.TrimSpace(sc.ID) == "" {
		sc.ID = uuid.NewString()
		sc.CreatedAt = now
	}
	if sc.CreatedAt == "" {
		sc.CreatedAt = now
	}
	if sc.Timezone == "" {
		sc.Timezone = "Asia/Shanghai"
	}
	sc.UpdatedAt = now
	if sc.LibraryIDs == nil {
		sc.LibraryIDs = []string{}
	}
	if s.writer == nil {
		s.memMu.Lock()
		s.memSchedules[sc.ID] = sc
		s.memMu.Unlock()
		return sc, nil
	}
	libsRaw, _ := json.Marshal(sc.LibraryIDs)
	applyInt, enInt := 0, 0
	if sc.ApplyToServer {
		applyInt = 1
	}
	if sc.Enabled {
		enInt = 1
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO cover_studio_schedules (
			id, name, cron_expr, timezone, library_ids_json, template_id,
			apply_to_server, enabled, last_run_at, last_status, last_error, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			cron_expr = excluded.cron_expr,
			timezone = excluded.timezone,
			library_ids_json = excluded.library_ids_json,
			template_id = excluded.template_id,
			apply_to_server = excluded.apply_to_server,
			enabled = excluded.enabled,
			last_run_at = excluded.last_run_at,
			last_status = excluded.last_status,
			last_error = excluded.last_error,
			updated_at = excluded.updated_at`,
		sc.ID, sc.Name, sc.CronExpr, sc.Timezone, string(libsRaw), sc.TemplateID,
		applyInt, enInt, sc.LastRunAt, sc.LastStatus, sc.LastError, sc.CreatedAt, sc.UpdatedAt)
	return sc, err
}

func (s *Store) UpdateScheduleRunStatus(ctx context.Context, id, lastRunAt, lastStatus, lastError string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return ErrInvalidArgument
	}
	now := s.nowStr()
	if s.writer == nil {
		s.memMu.Lock()
		if cur, ok := s.memSchedules[id]; ok {
			cur.LastRunAt = lastRunAt
			cur.LastStatus = lastStatus
			cur.LastError = lastError
			cur.UpdatedAt = now
			s.memSchedules[id] = cur
		}
		s.memMu.Unlock()
		return nil
	}
	_, err := s.writer.ExecContext(ctx, `
		UPDATE cover_studio_schedules
		SET last_run_at = ?, last_status = ?, last_error = ?, updated_at = ?
		WHERE id = ?`,
		lastRunAt, lastStatus, lastError, now, id)
	return err
}

func (s *Store) DeleteSchedule(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return ErrInvalidArgument
	}
	if s.writer == nil {
		s.memMu.Lock()
		delete(s.memSchedules, id)
		s.memMu.Unlock()
		return nil
	}
	res, err := s.writer.ExecContext(ctx, `DELETE FROM cover_studio_schedules WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------------- History & Backups ----------------

func (s *Store) InsertHistory(ctx context.Context, h HistoryRecord) (HistoryRecord, error) {
	if strings.TrimSpace(h.ID) == "" {
		h.ID = uuid.NewString()
	}
	if h.CreatedAt == "" {
		h.CreatedAt = s.nowStr()
	}
	if s.writer == nil {
		s.memMu.Lock()
		s.memHistory[h.ID] = h
		s.memMu.Unlock()
		return h, nil
	}
	applied := 0
	if h.Applied {
		applied = 1
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO cover_studio_history (
			id, job_id, library_id, library_name, mode, style_or_layout,
			format, mime_type, width, height, size_bytes, applied, upload_target, filename, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		h.ID, h.JobID, h.LibraryID, h.LibraryName, h.Mode, h.StyleOrLayout,
		h.Format, h.MimeType, h.Width, h.Height, h.SizeBytes, applied, h.UploadTarget, h.Filename, h.CreatedAt)
	if err == nil {
		s.pruneHistory(ctx, defaultHistoryRetention)
	}
	return h, err
}

// InsertHistoryPerLibrary inserts a history record without applying the legacy
// 80-row global cap, pruning per library to keepPerLib and enforcing a high global safety cap.
func (s *Store) InsertHistoryPerLibrary(ctx context.Context, h HistoryRecord, keepPerLib int) (HistoryRecord, error) {
	if strings.TrimSpace(h.ID) == "" {
		h.ID = uuid.NewString()
	}
	if h.CreatedAt == "" {
		h.CreatedAt = s.nowStr()
	}
	if s.writer == nil {
		s.memMu.Lock()
		s.memHistory[h.ID] = h
		s.memMu.Unlock()
		if keepPerLib > 0 {
			s.PruneHistoryPerLibrary(ctx, h.LibraryID, keepPerLib)
		}
		return h, nil
	}
	applied := 0
	if h.Applied {
		applied = 1
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO cover_studio_history (
			id, job_id, library_id, library_name, mode, style_or_layout,
			format, mime_type, width, height, size_bytes, applied, upload_target, filename, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		h.ID, h.JobID, h.LibraryID, h.LibraryName, h.Mode, h.StyleOrLayout,
		h.Format, h.MimeType, h.Width, h.Height, h.SizeBytes, applied, h.UploadTarget, h.Filename, h.CreatedAt)
	if err == nil {
		if keepPerLib > 0 {
			s.PruneHistoryPerLibrary(ctx, h.LibraryID, keepPerLib)
		}
		safetyCap := max(500, keepPerLib*50)
		s.pruneHistory(ctx, safetyCap)
	}
	return h, err
}

func (s *Store) GetHistory(ctx context.Context, id string) (*HistoryRecord, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrInvalidArgument
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		h, ok := s.memHistory[id]
		if !ok {
			return nil, ErrNotFound
		}
		return &h, nil
	}
	var h HistoryRecord
	var applied int
	err := s.reader.QueryRowContext(ctx, `
		SELECT id, job_id, library_id, library_name, mode, style_or_layout,
		       format, mime_type, width, height, size_bytes, applied, upload_target, filename, created_at
		FROM cover_studio_history WHERE id = ?`, id).
		Scan(&h.ID, &h.JobID, &h.LibraryID, &h.LibraryName, &h.Mode, &h.StyleOrLayout,
			&h.Format, &h.MimeType, &h.Width, &h.Height, &h.SizeBytes, &applied, &h.UploadTarget, &h.Filename, &h.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	h.Applied = applied != 0
	return &h, nil
}

func (s *Store) ListHistory(ctx context.Context, limit int) ([]HistoryRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	if s.reader == nil {
		s.memMu.RLock()
		out := make([]HistoryRecord, 0, len(s.memHistory))
		for _, h := range s.memHistory {
			out = append(out, h)
		}
		s.memMu.RUnlock()
		sort.SliceStable(out, func(i, j int) bool {
			return out[i].CreatedAt > out[j].CreatedAt
		})
		if len(out) > limit {
			out = out[:limit]
		}
		return out, nil
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, job_id, library_id, library_name, mode, style_or_layout,
		       format, mime_type, width, height, size_bytes, applied, upload_target, filename, created_at
		FROM cover_studio_history ORDER BY created_at DESC, rowid DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]HistoryRecord, 0)
	for rows.Next() {
		var h HistoryRecord
		var applied int
		if err := rows.Scan(&h.ID, &h.JobID, &h.LibraryID, &h.LibraryName, &h.Mode, &h.StyleOrLayout,
			&h.Format, &h.MimeType, &h.Width, &h.Height, &h.SizeBytes, &applied, &h.UploadTarget, &h.Filename, &h.CreatedAt); err != nil {
			return nil, err
		}
		h.Applied = applied != 0
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *Store) pruneHistory(ctx context.Context, keep int) {
	if s.writer == nil || keep <= 0 {
		return
	}
	rows, err := s.reader.QueryContext(ctx, `SELECT id, filename FROM cover_studio_history ORDER BY created_at DESC, rowid DESC LIMIT -1 OFFSET ?`, keep)
	if err != nil {
		return
	}
	defer rows.Close()
	type item struct{ id, fn string }
	var stale []item
	for rows.Next() {
		var it item
		if rows.Scan(&it.id, &it.fn) == nil {
			stale = append(stale, it)
		}
	}
	for _, it := range stale {
		_, _ = s.writer.ExecContext(ctx, `DELETE FROM cover_studio_history WHERE id = ?`, it.id)
		s.DeleteBlob("history", it.fn)
	}
}

func (s *Store) InsertBackup(ctx context.Context, b BackupRecord) (BackupRecord, error) {
	if strings.TrimSpace(b.ID) == "" {
		b.ID = uuid.NewString()
	}
	if b.CreatedAt == "" {
		b.CreatedAt = s.nowStr()
	}
	if s.writer == nil {
		s.memMu.Lock()
		s.memBackups[b.ID] = b
		s.memMu.Unlock()
		return b, nil
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO cover_studio_backups (id, library_id, library_name, mime_type, size_bytes, filename, restored_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		b.ID, b.LibraryID, b.LibraryName, b.MimeType, b.SizeBytes, b.Filename, b.RestoredAt, b.CreatedAt)
	if err == nil {
		s.pruneBackups(ctx, defaultBackupRetention)
	}
	return b, err
}

func (s *Store) GetBackup(ctx context.Context, id string) (*BackupRecord, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrInvalidArgument
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		b, ok := s.memBackups[id]
		if !ok {
			return nil, ErrNotFound
		}
		return &b, nil
	}
	var b BackupRecord
	err := s.reader.QueryRowContext(ctx, `SELECT id, library_id, library_name, mime_type, size_bytes, filename, restored_at, created_at FROM cover_studio_backups WHERE id = ?`, id).
		Scan(&b.ID, &b.LibraryID, &b.LibraryName, &b.MimeType, &b.SizeBytes, &b.Filename, &b.RestoredAt, &b.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func (s *Store) MarkBackupRestored(ctx context.Context, id string) error {
	now := s.nowStr()
	if s.writer == nil {
		s.memMu.Lock()
		if b, ok := s.memBackups[id]; ok {
			b.RestoredAt = now
			s.memBackups[id] = b
		}
		s.memMu.Unlock()
		return nil
	}
	_, err := s.writer.ExecContext(ctx, `UPDATE cover_studio_backups SET restored_at = ? WHERE id = ?`, now, id)
	return err
}

func (s *Store) ListBackups(ctx context.Context, limit int) ([]BackupRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if s.reader == nil {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make([]BackupRecord, 0, len(s.memBackups))
		for _, b := range s.memBackups {
			out = append(out, b)
		}
		return out, nil
	}
	rows, err := s.reader.QueryContext(ctx, `SELECT id, library_id, library_name, mime_type, size_bytes, filename, restored_at, created_at FROM cover_studio_backups ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]BackupRecord, 0)
	for rows.Next() {
		var b BackupRecord
		if err := rows.Scan(&b.ID, &b.LibraryID, &b.LibraryName, &b.MimeType, &b.SizeBytes, &b.Filename, &b.RestoredAt, &b.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) pruneBackups(ctx context.Context, keep int) {
	if s.writer == nil || keep <= 0 {
		return
	}
	rows, err := s.reader.QueryContext(ctx, `SELECT id, filename FROM cover_studio_backups ORDER BY created_at DESC LIMIT -1 OFFSET ?`, keep)
	if err != nil {
		return
	}
	defer rows.Close()
	type item struct{ id, fn string }
	var stale []item
	for rows.Next() {
		var it item
		if rows.Scan(&it.id, &it.fn) == nil {
			stale = append(stale, it)
		}
	}
	for _, it := range stale {
		_, _ = s.writer.ExecContext(ctx, `DELETE FROM cover_studio_backups WHERE id = ?`, it.id)
		s.DeleteBlob("backups", it.fn)
	}
}

// ---------------- MP State KV, History Delete/Prune & Safe Cache Cleanup ----------------

func (s *Store) GetMPState(ctx context.Context, key string, dst any) (bool, error) {
	k := strings.TrimSpace(key)
	if k == "" {
		return false, ErrInvalidArgument
	}
	var raw string
	if s.reader == nil {
		s.memMu.RLock()
		v, ok := s.memMPState[k]
		s.memMu.RUnlock()
		if !ok {
			return false, nil
		}
		raw = v
	} else {
		err := s.reader.QueryRowContext(ctx, `SELECT value_json FROM cover_studio_mp_state WHERE key = ?`, k).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	if err := json.Unmarshal([]byte(raw), dst); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) SaveMPState(ctx context.Context, key string, val any) error {
	k := strings.TrimSpace(key)
	if k == "" {
		return ErrInvalidArgument
	}
	raw, err := json.Marshal(val)
	if err != nil {
		return err
	}
	now := s.nowStr()
	if s.writer == nil {
		s.memMu.Lock()
		s.memMPState[k] = string(raw)
		s.memMu.Unlock()
		return nil
	}
	_, err = s.writer.ExecContext(ctx, `
		INSERT INTO cover_studio_mp_state (key, value_json, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET
			value_json = excluded.value_json,
			updated_at = excluded.updated_at`,
		k, string(raw), now)
	return err
}

func (s *Store) DeleteHistory(ctx context.Context, id string) (*HistoryRecord, error) {
	h, err := s.GetHistory(ctx, id)
	if err != nil {
		return nil, err
	}
	if s.writer == nil {
		s.memMu.Lock()
		delete(s.memHistory, h.ID)
		s.memMu.Unlock()
	} else {
		if _, err := s.writer.ExecContext(ctx, `DELETE FROM cover_studio_history WHERE id = ?`, h.ID); err != nil {
			return nil, err
		}
	}
	s.DeleteBlob("history", h.Filename)
	return h, nil
}

// PruneHistoryPerLibrary keeps at most `keep` newest history records for libraryID.
func (s *Store) PruneHistoryPerLibrary(ctx context.Context, libraryID string, keep int) {
	libID := strings.TrimSpace(libraryID)
	if libID == "" || keep <= 0 {
		return
	}
	if s.writer == nil {
		s.memMu.Lock()
		type memItem struct {
			id        string
			fn        string
			createdAt string
		}
		var list []memItem
		for _, h := range s.memHistory {
			if h.LibraryID == libID {
				list = append(list, memItem{id: h.ID, fn: h.Filename, createdAt: h.CreatedAt})
			}
		}
		if len(list) > keep {
			// Sort newest first.
			for i := 0; i < len(list); i++ {
				for j := i + 1; j < len(list); j++ {
					if list[j].createdAt > list[i].createdAt {
						list[i], list[j] = list[j], list[i]
					}
				}
			}
			for _, it := range list[keep:] {
				delete(s.memHistory, it.id)
				s.DeleteBlob("history", it.fn)
			}
		}
		s.memMu.Unlock()
		return
	}
	rows, err := s.reader.QueryContext(ctx, `SELECT id, filename FROM cover_studio_history WHERE library_id = ? ORDER BY created_at DESC, rowid DESC LIMIT -1 OFFSET ?`, libID, keep)
	if err != nil {
		return
	}
	defer rows.Close()
	type item struct{ id, fn string }
	var stale []item
	for rows.Next() {
		var it item
		if rows.Scan(&it.id, &it.fn) == nil {
			stale = append(stale, it)
		}
	}
	for _, it := range stale {
		_, _ = s.writer.ExecContext(ctx, `DELETE FROM cover_studio_history WHERE id = ?`, it.id)
		s.DeleteBlob("history", it.fn)
	}
}

// ClearHistoryAndAssets removes all history rows, asset rows, and files strictly inside plugin data subdirs.
func (s *Store) ClearHistoryAndAssets(ctx context.Context) error {
	if s.writer == nil {
		s.memMu.Lock()
		clear(s.memHistory)
		clear(s.memAssets)
		s.memMu.Unlock()
	} else {
		_, _ = s.writer.ExecContext(ctx, `DELETE FROM cover_studio_history`)
		_, _ = s.writer.ExecContext(ctx, `DELETE FROM cover_studio_assets`)
	}
	for _, sub := range []string{"history", "assets", "local_preview"} {
		s.cleanSubDirFiles(sub)
	}
	return nil
}

// ClearUploadedFonts removes all user-uploaded font rows and files strictly inside <rootDir>/fonts.
func (s *Store) ClearUploadedFonts(ctx context.Context) error {
	if s.writer == nil {
		s.memMu.Lock()
		clear(s.memFonts)
		s.memMu.Unlock()
	} else {
		_, _ = s.writer.ExecContext(ctx, `DELETE FROM cover_studio_fonts`)
	}
	s.cleanSubDirFiles("fonts")
	return nil
}

func (s *Store) cleanSubDirFiles(kind string) {
	if s.rootDir == "" {
		return
	}
	dir, err := s.SubDir(kind)
	if err != nil {
		return
	}
	rootClean := filepath.Clean(s.rootDir)
	if !strings.HasPrefix(dir, rootClean+string(os.PathSeparator)) {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		target := filepath.Clean(filepath.Join(dir, e.Name()))
		if strings.HasPrefix(target, dir+string(os.PathSeparator)) {
			_ = os.Remove(target)
		}
	}
}

// DirStats sums file count and byte size for one or more plugin subdirectories.
func (s *Store) DirStats(kinds ...string) (count int, totalBytes int64) {
	if s.rootDir == "" {
		return 0, 0
	}
	for _, kind := range kinds {
		dir, err := s.SubDir(kind)
		if err != nil {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			if fi, fErr := e.Info(); fErr == nil {
				count++
				totalBytes += fi.Size()
			}
		}
	}
	return count, totalBytes
}

// LocalPreviewPath returns a safe path strictly inside <rootDir>/local_preview/.
func (s *Store) LocalPreviewPath(filename string) (string, error) {
	fn := strings.TrimSpace(filename)
	if fn == "" || strings.Contains(fn, "/") || strings.Contains(fn, "\\") || strings.Contains(fn, "..") {
		return "", ErrPathTraversal
	}
	dir, err := s.SubDir("local_preview")
	if err != nil {
		return "", err
	}
	full := filepath.Clean(filepath.Join(dir, fn))
	if !strings.HasPrefix(full, dir+string(os.PathSeparator)) {
		return "", ErrPathTraversal
	}
	return full, nil
}
