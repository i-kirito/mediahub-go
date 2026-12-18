package aiying

import (
	"bytes"
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	_ "modernc.org/sqlite"
)

const maxSessionFile = 4 << 20

var ErrSession = errors.New("无效的 Telegram 会话")

func ImportSQLite(ctx context.Context, path string, appID int32) (string, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Ext(path) != ".session" {
		return "", errors.New("请选择规范的绝对 .session 文件路径")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", ErrSession
	}
	// macOS exposes system directories such as /tmp via standard aliases.
	if resolved != path && resolved != "/private"+path {
		return "", ErrSession
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSessionFile {
		return "", ErrSession
	}
	dsn := (&url.URL{Scheme: "file", Path: resolved, RawQuery: "mode=ro&immutable=1&_pragma=query_only(1)&_pragma=trusted_schema(0)"}).String()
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
