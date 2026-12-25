package library

import (
	"context"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	containerInitialProbeChunkBytes = 256 * 1024 // 256 KiB initial header read
)

var (
	// ErrUnsupportedContainer indicates the byte stream is neither Matroska/WebM nor ISO BMFF.
	ErrUnsupportedContainer = errors.New("unsupported media container header")
	// ErrNoVideoTrackFound indicates the container header was parsed without a usable video track.
	ErrNoVideoTrackFound = errors.New("no video track found in container header")

	headerProbeContainerExts = map[string]bool{
		".mkv":  true,
		".webm": true,
		".mp4":  true,
		".m4v":  true,
		".mov":  true,
	}
)

// ContainerHeaderInfo holds authoritative video/audio stream metadata parsed directly
// from an MKV/WebM or MP4/MOV container header without CGO or ffprobe.
type ContainerHeaderInfo struct {
	Container  string // "mkv" | "mp4"
	Width      int
	Height     int
	VideoCodec string
	AudioCodec string
	HasHDR     bool
	HasDoVi    bool
}

// RangeSectionReader abstracts bounded random-access byte reads over either a
// local *os.File / io.ReaderAt or a remote 115 HTTP Range stream.
type RangeSectionReader interface {
	FileSize() int64
	ReadRange(ctx context.Context, offset int64, length int) ([]byte, error)
}

type readerAtSectionAdapter struct {
	r    io.ReaderAt
	size int64
}

// NewReaderAtSectionReader adapts any io.ReaderAt (such as *os.File or *bytes.Reader)
// with a known byte size into a RangeSectionReader.
func NewReaderAtSectionReader(r io.ReaderAt, size int64) RangeSectionReader {
	return &readerAtSectionAdapter{r: r, size: size}
}

func (a *readerAtSectionAdapter) FileSize() int64 {
	if a == nil {
		return 0
	}
	return a.size
}

func (a *readerAtSectionAdapter) ReadRange(ctx context.Context, offset int64, length int) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a == nil || a.r == nil || offset < 0 || length <= 0 {
		return nil, io.EOF
	}
	if a.size > 0 {
		if offset >= a.size {
			return nil, io.EOF
		}
		if rem := a.size - offset; int64(length) > rem {
			length = int(rem)
		}
	}
	if length > 4<<20 {
		length = 4 << 20
	}
	buf := make([]byte, length)
	n, err := a.r.ReadAt(buf, offset)
	if n > 0 {
		return buf[:n], nil
	}
	if err != nil {
		return nil, err
	}
	return nil, io.EOF
}

// IsHeaderProbeSupportedFileName reports whether fileName's extension is eligible
// for MKV/WebM or MP4/M4V/MOV container header probing (or empty when unknown).
func IsHeaderProbeSupportedFileName(fileName string) bool {
	ext := strings.ToLower(path.Ext(strings.TrimSpace(fileName)))
	if ext == "" || ext == ".strm" {
		return true
	}
	return headerProbeContainerExts[ext]
}

// ProbeContainerHeader reads the initial 256 KiB from src and dispatches to the
// pure-Go Matroska/EBML or ISO-BMFF/MP4 parser based on magic bytes (with extension
// hint verification), performing bounded follow-up Range reads only when required.
func ProbeContainerHeader(ctx context.Context, src RangeSectionReader, fileNameHint string) (*ContainerHeaderInfo, error) {
	if src == nil {
		return nil, ErrUnsupportedContainer
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	firstChunk, err := src.ReadRange(ctx, 0, containerInitialProbeChunkBytes)
	if err != nil && len(firstChunk) == 0 {
		return nil, err
	}
	if len(firstChunk) < 8 {
		return nil, ErrUnsupportedContainer
	}

	if hasEBMLHeaderMagic(firstChunk) {
		return probeMKVFromInitialChunk(ctx, src, firstChunk)
	}
	if looksLikeISOBMFFHeader(firstChunk) {
		return probeMP4FromInitialChunk(ctx, src, firstChunk)
	}

	// Fallback by extension only if magic was preceded by leading zero padding (rare).
	ext := strings.ToLower(path.Ext(strings.TrimSpace(fileNameHint)))
	switch ext {
	case ".mkv", ".webm":
		return probeMKVFromInitialChunk(ctx, src, firstChunk)
	case ".mp4", ".m4v", ".mov":
		return probeMP4FromInitialChunk(ctx, src, firstChunk)
	default:
		return nil, ErrUnsupportedContainer
	}
}

// ProbeLocalMediaContainerHeader opens a validated local regular file and parses
// its MKV/MP4 container header with zero network I/O.
func ProbeLocalMediaContainerHeader(ctx context.Context, localPath string) (*ContainerHeaderInfo, int64, error) {
	f, err := os.Open(localPath)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !fi.Mode().IsRegular() || fi.Size() < 16 {
		return nil, 0, ErrUnsupportedContainer
	}
	info, err := ProbeContainerHeader(ctx, NewReaderAtSectionReader(f, fi.Size()), filepath.Base(localPath))
	if err != nil {
		return nil, fi.Size(), err
	}
	return info, fi.Size(), nil
}
