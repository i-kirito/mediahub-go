package aiying

import (
	"bytes"
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	_ "modernc.org/sqlite"
)

const maxSessionFile = 4 << 20

var ErrSession = errors.New("无效的 Telegram 会话")

func ImportSQLite(ctx context.Context, allowedRoot, path string, appID int32) (string, error) {
	if !filepath.IsAbs(allowedRoot) || !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Ext(path) != ".session" {
		return "", ErrSession
	}
	rootClean := filepath.Clean(allowedRoot)
	rootPath, err := filepath.EvalSymlinks(rootClean)
	if err != nil || rootPath == string(filepath.Separator) {
		return "", ErrSession
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || !strings.HasPrefix(resolved, rootPath+string(filepath.Separator)) {
		return "", ErrSession
	}
	relative, err := filepath.Rel(rootPath, resolved)
	if err != nil {
		return "", ErrSession
	}
	// Reject symlinks inside allowedRoot (even when targeting another file within allowedRoot),
	// while still permitting platform symlinks on allowedRoot itself (e.g. /var -> /private/var).
	rawRel, relErr := filepath.Rel(rootClean, path)
	if relErr != nil || rawRel != relative {
		return "", ErrSession
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return "", ErrSession
	}
	defer root.Close()
	// Root + O_NOFOLLOW confines traversal even if a path element is swapped after EvalSymlinks.
	file, err := root.OpenFile(relative, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", ErrSession
	}
	defer file.Close()
	info, err := file.Stat()
	magic := []byte("SQLite format 3\x00")
	if err != nil || !info.Mode().IsRegular() || info.Size() < int64(len(magic)) || info.Size() > maxSessionFile {
		return "", ErrSession
	}
	header := make([]byte, len(magic))
	if _, err = io.ReadFull(file, header); err != nil || !bytes.Equal(header, magic) {
		return "", ErrSession
	}

	// SQLite opens by pathname. Read a private snapshot from the checked fd
	// so it cannot reopen a replacement at the supplied path.
	snapshotDir, err := os.MkdirTemp(rootPath, ".session-read-")
	if err != nil {
		return "", ErrSession
	}
	defer os.RemoveAll(snapshotDir)
	snapshot := filepath.Join(snapshotDir, "session.sqlite")
	out, err := os.OpenFile(snapshot, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", ErrSession
	}
	n, copyErr := io.Copy(out, io.LimitReader(io.MultiReader(bytes.NewReader(header), file), maxSessionFile+1))
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil || n != info.Size() || n > maxSessionFile {
		return "", ErrSession
	}

	dsn := (&url.URL{Scheme: "file", Path: snapshot, RawQuery: "mode=ro&immutable=1&_pragma=query_only(1)&_pragma=trusted_schema(0)"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return "", ErrSession
	}
	defer db.Close()
	var dc, port int
	var host string
	var key []byte
	var count int
	err = db.QueryRowContext(ctx, `SELECT dc_id, server_address, port, auth_key, count(*) OVER () FROM sessions LIMIT 1`).Scan(&dc, &host, &port, &key, &count)
	if err != nil || count != 1 {
		return "", ErrSession
	}
	return encodeSession(key, dc, host, port, appID)
}

func ImportString(raw string, appID int32) (string, error) {
	raw = strings.TrimSpace(raw)
	if len(raw) < 2 || len(raw) > 1024 {
		return "", ErrSession
	}
	if strings.HasPrefix(raw, "1BvX") {
		value, err := base64.RawURLEncoding.DecodeString(raw[4:])
		if err != nil {
			return "", ErrSession
		}
		parts := bytes.Split(value, []byte(":_:"))
		if len(parts) != 5 {
			parts = bytes.Split(value, []byte("::"))
		}
		if len(parts) != 5 || len(parts[0]) != 256 {
			return "", ErrSession
		}
		sum := sha1.Sum(parts[0])
		if !bytes.Equal(parts[1], sum[12:]) {
			return "", ErrSession
		}
		host, portText, err := net.SplitHostPort(string(parts[2]))
		if err != nil {
			return "", ErrSession
		}
		port, err := strconv.Atoi(portText)
		if err != nil {
			return "", ErrSession
		}
		dc, err := strconv.Atoi(string(parts[3]))
		if err != nil {
			return "", ErrSession
		}
		originalID, err := strconv.ParseInt(string(parts[4]), 10, 32)
		if err != nil || originalID < 0 {
			return "", ErrSession
		}
		if appID == 0 {
			appID = int32(originalID)
		}
		return encodeSession(parts[0], dc, host, port, appID)
	}
	if raw[0] != '1' {
		return "", ErrSession
	}
	value, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(raw[1:], "="))
	if err != nil || (len(value) != 263 && len(value) != 275) {
		return "", ErrSession
	}
	ipEnd := len(value) - 258
	return encodeSession(value[ipEnd+2:], int(value[0]), net.IP(value[1:ipEnd]).String(), int(binary.BigEndian.Uint16(value[ipEnd:])), appID)
}

func encodeSession(key []byte, dc int, host string, port int, appID int32) (string, error) {
	ip := net.ParseIP(host)
	if len(key) != 256 || bytes.Equal(key, make([]byte, 256)) || dc < 0 || dc > 5 || ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || port < 1 || port > 65535 {
		return "", ErrSession
	}
	sum := sha1.Sum(key)
	fields := []string{string(key), string(sum[12:]), net.JoinHostPort(ip.String(), strconv.Itoa(port)), strconv.Itoa(dc), strconv.Itoa(int(appID))}
	value := strings.Join(fields, ":_:")
	if strings.Count(value, ":_:") != 4 {
		return "", ErrSession
	}
	return "1BvX" + base64.RawURLEncoding.EncodeToString([]byte(value)), nil
}
