package upload115

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	preHashSize    = 128 * 1024 // 128 KiB
	hashBufferSize = 64 * 1024  // 64 KiB streaming chunk buffer
)

// FileDigest holds the streaming SHA-1 hashes required by 115 v4 initupload.
type FileDigest struct {
	Size   int64
	PreID  string // Uppercase SHA-1 of the first 128 KiB (or whole file if < 128 KiB)
	FileID string // Uppercase SHA-1 of the entire file
}

// ComputeFileDigest calculates PreID (first 128 KiB SHA-1 uppercase) and FileID (full SHA-1 uppercase)
// in a single streaming pass without buffering the file in memory.
func ComputeFileDigest(ctx context.Context, filePath string) (*FileDigest, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("open file for digest: %w", err)
	}
	defer f.Close()

	return ComputeReaderDigest(ctx, f)
}

// ComputeReaderDigest streams r in fixed 64 KiB chunks to compute PreID and FileID in one pass.
func ComputeReaderDigest(ctx context.Context, r io.Reader) (*FileDigest, error) {
	h := sha1.New()
	buf := make([]byte, hashBufferSize)
	var total int64
	var preID string

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		readLen := len(buf)
		if preID == "" {
			remPre := int64(preHashSize) - total
			if remPre > 0 && remPre < int64(readLen) {
				readLen = int(remPre)
			}
		}
		n, readErr := r.Read(buf[:readLen])
		if n > 0 {
			_, _ = h.Write(buf[:n])
			total += int64(n)
			if preID == "" && total == preHashSize {
				preID = strings.ToUpper(hex.EncodeToString(h.Sum(nil)))
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, fmt.Errorf("stream read for digest: %w", readErr)
		}
	}

	fullID := strings.ToUpper(hex.EncodeToString(h.Sum(nil)))
	if preID == "" {
		preID = fullID
	}
	return &FileDigest{
		Size:   total,
		PreID:  preID,
		FileID: fullID,
	}, nil
}

// ComputeRangeSHA1 computes the uppercase SHA-1 of the inclusive byte range [start, end]
// required when 115 initupload returns status == 7 (sign_check).
func ComputeRangeSHA1(ctx context.Context, filePath string, rangeSpec string) (string, error) {
	var start, end int64
	if _, err := fmt.Sscanf(strings.TrimSpace(rangeSpec), "%d-%d", &start, &end); err != nil {
		return "", fmt.Errorf("parse sign_check range %q: %w", rangeSpec, err)
	}
	if start < 0 || end < start {
		return "", fmt.Errorf("invalid sign_check range %q", rangeSpec)
	}
	f, err := os.Open(filePath)
	if err != nil {
		return "", fmt.Errorf("open file for sign_check: %w", err)
	}
	defer f.Close()

	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return "", fmt.Errorf("seek sign_check offset %d: %w", start, err)
	}

	h := sha1.New()
	remaining := end - start + 1
	buf := make([]byte, hashBufferSize)
	for remaining > 0 {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		chunk := len(buf)
		if int64(chunk) > remaining {
			chunk = int(remaining)
		}
		n, readErr := f.Read(buf[:chunk])
		if n > 0 {
			_, _ = h.Write(buf[:n])
			remaining -= int64(n)
		}
		if readErr == io.EOF {
			if remaining > 0 {
				return "", fmt.Errorf("sign_check range %q exceeds file size", rangeSpec)
			}
			break
		}
		if readErr != nil {
			return "", fmt.Errorf("read sign_check range %q: %w", rangeSpec, readErr)
		}
	}
	return strings.ToUpper(hex.EncodeToString(h.Sum(nil))), nil
}
