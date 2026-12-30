package upload115

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ValidatePathInsideWatchDir verifies that targetPath resolves strictly inside watchDir
// (not equal to watchDir root itself, and not escaping via ".." or symlinks).
// Returns the cleaned, resolved target path and its relative path under watchDir.
func ValidatePathInsideWatchDir(watchDir, targetPath string) (resolvedTarget string, relPath string, err error) {
	wClean := strings.TrimSpace(watchDir)
	tClean := strings.TrimSpace(targetPath)
	if wClean == "" || tClean == "" {
		return "", "", fmt.Errorf("%w: watch_dir and target_path are required", ErrInvalidArgument)
	}

	absWatch, err := filepath.Abs(filepath.Clean(wClean))
	if err != nil {
		return "", "", fmt.Errorf("resolve watch_dir: %w", err)
	}
	absTarget, err := filepath.Abs(filepath.Clean(tClean))
	if err != nil {
		return "", "", fmt.Errorf("resolve target_path: %w", err)
	}

	// Canonicalize symlinks on watchDir and targetPath (walking up existing ancestors if leaf is missing).
	realWatch, err := resolveExistingPath(absWatch)
	if err != nil {
		return "", "", fmt.Errorf("canonicalize watch_dir: %w", err)
	}
	realTarget, err := resolveExistingPath(absTarget)
	if err != nil {
		return "", "", fmt.Errorf("canonicalize target_path: %w", err)
	}

	// If target itself is a symlink, inspect its link destination too so we never traverse outside watchDir.
	if info, lErr := os.Lstat(absTarget); lErr == nil && (info.Mode()&os.ModeSymlink != 0) {
		if dest, eErr := filepath.EvalSymlinks(absTarget); eErr == nil {
			realTarget = dest
		} else {
			return "", "", fmt.Errorf("%w: dangling or unresolvable symlink %q", ErrPathOutsideRoot, targetPath)
		}
	}

	realRel, err := filepath.Rel(realWatch, realTarget)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrPathOutsideRoot, err)
	}
	if realRel == "." {
		return "", "", ErrWatchDirRoot
	}
	if realRel == ".." || strings.HasPrefix(realRel, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("%w: symlink or canonical path %q escapes %q", ErrPathOutsideRoot, targetPath, watchDir)
	}

	// Also reject any symlink component along the relative path inside realWatch that points outside realWatch.
	parts := strings.Split(realRel, string(filepath.Separator))
	cur := realWatch
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		if info, lErr := os.Lstat(cur); lErr == nil && (info.Mode()&os.ModeSymlink != 0) {
			dest, eErr := filepath.EvalSymlinks(cur)
			if eErr != nil {
				return "", "", fmt.Errorf("%w: unresolvable symlink component %q", ErrPathOutsideRoot, cur)
			}
			compRel, rErr := filepath.Rel(realWatch, dest)
			if rErr != nil || compRel == "." || compRel == ".." || strings.HasPrefix(compRel, ".."+string(filepath.Separator)) {
				return "", "", fmt.Errorf("%w: symlink component %q escapes watch_dir", ErrPathOutsideRoot, cur)
			}
		}
	}

	return realTarget, realRel, nil
}

// IsPathInsideWatchDirOrRoot checks whether candidate equals watchDir or lies inside watchDir.
// Used for checking qBittorrent save_path containment (NOT for deletion).
func IsPathInsideWatchDirOrRoot(watchDir, candidate string) bool {
	wClean := strings.TrimSpace(watchDir)
	cClean := strings.TrimSpace(candidate)
	if wClean == "" || cClean == "" {
		return false
	}
	absWatch, err1 := filepath.Abs(filepath.Clean(wClean))
	absCand, err2 := filepath.Abs(filepath.Clean(cClean))
	if err1 != nil || err2 != nil {
		return false
	}
	if realW, err := resolveExistingPath(absWatch); err == nil {
		absWatch = realW
	}
	if realC, err := resolveExistingPath(absCand); err == nil {
		absCand = realC
	}
	rel, err := filepath.Rel(absWatch, absCand)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// SafeDeleteInsideWatchDir removes targetPath (file or directory) strictly inside watchDir
// and prunes empty parent directories up to (but NEVER including) watchDir root.
func SafeDeleteInsideWatchDir(watchDir, targetPath string) error {
	realTarget, _, err := ValidatePathInsideWatchDir(watchDir, targetPath)
	if err != nil {
		return err
	}
	absWatch, err := filepath.Abs(filepath.Clean(watchDir))
	if err != nil {
		return fmt.Errorf("resolve watch_dir before delete: %w", err)
	}
	realWatch, err := resolveExistingPath(absWatch)
	if err != nil {
		return fmt.Errorf("resolve watch_dir before delete: %w", err)
	}
	if realTarget == realWatch {
		return ErrWatchDirRoot
	}

	if _, statErr := os.Lstat(realTarget); os.IsNotExist(statErr) {
		return nil
	}
	// If target is a directory, double check no nested symlinks would confuse anything (os.RemoveAll does not follow symlinks).
	if err := os.RemoveAll(realTarget); err != nil {
		return fmt.Errorf("remove %q: %w", realTarget, err)
	}

	// Prune empty intermediate parent directories strictly below watchDir.
	cur := filepath.Dir(realTarget)
	for cur != realWatch && cur != "." && cur != string(filepath.Separator) {
		rel, rErr := filepath.Rel(realWatch, cur)
		if rErr != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			break
		}
		entries, readErr := os.ReadDir(cur)
		if readErr != nil || len(entries) > 0 {
			break
		}
		if err := os.Remove(cur); err != nil {
			break
		}
		cur = filepath.Dir(cur)
	}
	return nil
}

func resolveExistingPath(absPath string) (string, error) {
	if resolved, err := filepath.EvalSymlinks(absPath); err == nil {
		return resolved, nil
	}
	// Walk upward to find the deepest existing ancestor, resolve its symlinks, then rejoin the tail.
	var tail []string
	cur := absPath
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return absPath, nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, tail...)
			return filepath.Join(parts...), nil
		}
	}
}
