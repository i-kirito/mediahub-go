package library

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"strings"
)

const (
	mp4WindowBytes            = 256 * 1024 // 256 KiB sliding window per Range request
	mp4TailInitialSearchBytes = 512 * 1024 // 512 KiB tail fallback search
	mp4TailExpandedBytes      = 2 << 20    // 2 MiB expanded tail fallback search
	mp4MaxRangeReads          = 16         // Strict upper bound on Range calls per MP4 file
	mp4MaxTopLevelBoxes       = 64
	mp4MaxChildBoxes          = 256
)

var mp4KnownTopBoxes = map[string]bool{
	"ftyp": true,
	"styp": true,
	"moov": true,
	"mdat": true,
	"free": true,
	"skip": true,
	"wide": true,
	"pnot": true,
	"uuid": true,
	"pdin": true,
	"meta": true,
	"moof": true,
	"meco": true,
}

var mp4KnownMoovChildren = map[string]bool{
	"mvhd": true,
	"trak": true,
	"mvex": true,
	"udta": true,
	"meta": true,
	"iods": true,
	"free": true,
	"skip": true,
	"wide": true,
	"pssh": true,
	"cmov": true,
}

func looksLikeISOBMFFHeader(b []byte) bool {
	boxType, _, _, _, ok := parseMP4BoxHeader(b)
	return ok && mp4KnownTopBoxes[boxType]
}

// parseMP4BoxHeader parses an 8-byte standard or 16-byte largesize ISO BMFF box header.
// When size32 == 0, unbounded is true (box extends to end of enclosing scope / EOF).
func parseMP4BoxHeader(b []byte) (boxType string, hdrLen int, boxSize int64, unbounded bool, ok bool) {
	if len(b) < 8 {
		return "", 0, 0, false, false
	}
	size32 := binary.BigEndian.Uint32(b[0:4])
	for i := 4; i < 8; i++ {
		// Allow MacRoman copyright symbol (0xA9) as the leading byte of QuickTime
		// international metadata atoms (e.g. ©too, ©nam, ©xyz, ©swr).
		if i == 4 && b[i] == 0xA9 {
			continue
		}
		if b[i] < 0x20 || b[i] > 0x7E {
			return "", 0, 0, false, false
		}
	}
	boxType = string(b[4:8])

	switch {
	case size32 == 1:
		if len(b) < 16 {
			return "", 0, 0, false, false
		}
		large := binary.BigEndian.Uint64(b[8:16])
		if large < 16 || large > math.MaxInt64 {
			return "", 0, 0, false, false
		}
		return boxType, 16, int64(large), false, true
	case size32 == 0:
		return boxType, 8, 0, true, true
	case size32 < 8:
		return "", 0, 0, false, false
	default:
		return boxType, 8, int64(size32), false, true
	}
}

// mp4WindowReader caches the most recent 256 KiB Range window so sequential small box
// reads inside moov/trak/mdia/minf/stbl/stsd hit memory with zero HTTP calls, while
// multi-megabyte stsz/co64/mdat regions are skipped purely by advancing offsets.
type mp4WindowReader struct {
	src       RangeSectionReader
	winOffset int64
	winBuf    []byte
	readsUsed int
}

func newMP4WindowReader(src RangeSectionReader, initialChunk []byte) *mp4WindowReader {
	return &mp4WindowReader{
		src:       src,
		winOffset: 0,
		winBuf:    initialChunk,
		readsUsed: 1, // initialChunk already counted
	}
}

func (w *mp4WindowReader) totalSize() int64 {
	if w == nil || w.src == nil {
		return 0
	}
	return w.src.FileSize()
}

func (w *mp4WindowReader) covers(offset int64, n int) bool {
	if w == nil || offset < 0 || n <= 0 || len(w.winBuf) == 0 || offset < w.winOffset {
		return false
	}
	if total := w.totalSize(); total > 0 {
		if offset >= total {
			return false
		}
		if rem := total - offset; int64(n) > rem {
			n = int(rem)
		}
	}
	rel := offset - w.winOffset
	return rel >= 0 && rel+int64(n) <= int64(len(w.winBuf))
}

func (w *mp4WindowReader) readAt(ctx context.Context, offset int64, n int) ([]byte, error) {
	if offset < 0 || n <= 0 {
		return nil, nil
	}
	if total := w.totalSize(); total > 0 {
		if offset >= total {
			return nil, nil
		}
		if rem := total - offset; int64(n) > rem {
			n = int(rem)
		}
	}
	if n > MaxMP4SingleBoxReadBytes {
		n = MaxMP4SingleBoxReadBytes
	}

	// Serve directly from cached window when fully covered.
	if len(w.winBuf) > 0 && offset >= w.winOffset {
		rel := offset - w.winOffset
		if rel >= 0 && rel+int64(n) <= int64(len(w.winBuf)) {
			start := int(rel)
			return w.winBuf[start : start+n], nil
		}
	}

	if w.readsUsed >= mp4MaxRangeReads {
		return nil, ErrNoVideoTrackFound
	}
	fetchLen := mp4WindowBytes
	if n > fetchLen {
		fetchLen = n
	}
	chunk, err := w.src.ReadRange(ctx, offset, fetchLen)
	w.readsUsed++
	if err != nil && len(chunk) == 0 {
		return nil, err
	}
	w.winOffset = offset
	w.winBuf = chunk
	if len(chunk) < n {
		return chunk, nil
	}
	return chunk[:n], nil
}

// MaxMP4SingleBoxReadBytes bounds any single box payload read (such as stsd) to 1 MiB.
const MaxMP4SingleBoxReadBytes = 1 << 20

func probeMP4FromInitialChunk(ctx context.Context, src RangeSectionReader, firstChunk []byte) (*ContainerHeaderInfo, error) {
	if !looksLikeISOBMFFHeader(firstChunk) {
		return nil, ErrUnsupportedContainer
	}
	win := newMP4WindowReader(src, firstChunk)

	moovDataStart, moovEnd, found, err := locateMP4MoovBox(ctx, win)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrNoVideoTrackFound
	}
	return parseMP4Moov(ctx, win, moovDataStart, moovEnd)
}

func locateMP4MoovBox(ctx context.Context, win *mp4WindowReader) (dataStart int64, boxEnd int64, found bool, err error) {
	totalSize := win.totalSize()
	var pos int64

	for step := 0; step < mp4MaxTopLevelBoxes; step++ {
		if totalSize > 0 && pos+8 > totalSize {
			break
		}
		hdr, rErr := win.readAt(ctx, pos, 16)
		if rErr != nil {
			return 0, 0, false, rErr
		}
		if len(hdr) < 8 {
			break
		}
		boxType, hdrLen, boxSize, unbounded, ok := parseMP4BoxHeader(hdr)
		if !ok {
			break
		}

		if boxType == "moov" {
			dStart := pos + int64(hdrLen)
			var dEnd int64
			if unbounded {
				if totalSize > dStart {
					dEnd = totalSize
				} else {
					dEnd = math.MaxInt64
				}
			} else {
				if pos > math.MaxInt64-boxSize {
					return 0, 0, false, nil
				}
				dEnd = pos + boxSize
				if totalSize > 0 && dEnd > totalSize {
					dEnd = totalSize
				}
			}
			if dEnd > dStart {
				return dStart, dEnd, true, nil
			}
			break
		}

		if unbounded || boxSize < int64(hdrLen) || pos > math.MaxInt64-boxSize {
			break
		}
		nextPos := pos + boxSize
		if totalSize > 0 && nextPos >= totalSize {
			break
		}
		pos = nextPos
	}

	// Tail fallback when top-level chain had an unbounded mdat or non-standard layout.
	if totalSize > 16 {
		for _, tailSpan := range []int{mp4TailInitialSearchBytes, mp4TailExpandedBytes} {
			if win.readsUsed >= mp4MaxRangeReads {
				break
			}
			tailOffset := totalSize - int64(tailSpan)
			if tailOffset < 0 {
				tailOffset = 0
			}
			fetchLen := int(totalSize - tailOffset)
			chunk, rErr := win.src.ReadRange(ctx, tailOffset, fetchLen)
			win.readsUsed++
			if rErr != nil && len(chunk) == 0 {
				return 0, 0, false, rErr
			}
			if dStart, dEnd, ok := findVerifiedMoovInTailBuffer(chunk, tailOffset, totalSize); ok {
				win.winOffset = tailOffset
				win.winBuf = chunk
				return dStart, dEnd, true, nil
			}
			if tailOffset == 0 {
				break
			}
		}
	}

	return 0, 0, false, nil
}

// findVerifiedMoovInTailBuffer scans a tail byte buffer for a "moov" box header and
// verifies its immediate first child is a valid ISO BMFF moov child box so arbitrary
// mdat payload bytes cannot trigger a false match.
func findVerifiedMoovInTailBuffer(buf []byte, bufFileOffset, totalSize int64) (dataStart, boxEnd int64, ok bool) {
	for i := 0; i+16 <= len(buf); i++ {
		if buf[i+4] != 'm' || buf[i+5] != 'o' || buf[i+6] != 'o' || buf[i+7] != 'v' {
			continue
		}
		boxType, hdrLen, boxSize, unbounded, valid := parseMP4BoxHeader(buf[i:])
		if !valid || boxType != "moov" || i+hdrLen+8 > len(buf) {
			continue
		}
		absPos := bufFileOffset + int64(i)
		var absEnd int64
		if unbounded {
			absEnd = totalSize
		} else {
			if absPos > math.MaxInt64-boxSize {
				continue
			}
			absEnd = absPos + boxSize
			if totalSize > 0 && absEnd > totalSize {
				continue
			}
		}
		childType, _, _, _, childOK := parseMP4BoxHeader(buf[i+hdrLen:])
		if !childOK || !mp4KnownMoovChildren[childType] {
			continue
		}
		return absPos + int64(hdrLen), absEnd, true
	}
	return 0, 0, false
}

type mp4ParsedTrack struct {
	handlerType string // "vide" | "soun"
	width       int
	height      int
	tkhdWidth   int
	tkhdHeight  int
	codec       string
	hasHDR      bool
	hasDoVi     bool
}

func parseMP4Moov(ctx context.Context, win *mp4WindowReader, moovDataStart, moovEnd int64) (*ContainerHeaderInfo, error) {
	var bestVideo *mp4ParsedTrack
	var bestAudioCodec string

	hasCompleteVideoAndAudio := func() bool {
		return bestVideo != nil &&
			bestVideo.codec != "" &&
			bestVideo.codec != "mjpeg" &&
			(bestVideo.width > 0 || bestVideo.height > 0) &&
			bestAudioCodec != ""
	}

	pos := moovDataStart
	for idx := 0; idx < mp4MaxChildBoxes && pos+8 <= moovEnd; idx++ {
		if hasCompleteVideoAndAudio() && !win.covers(pos, 16) {
			break
		}
		hdr, err := win.readAt(ctx, pos, 16)
		if err != nil {
			if bestVideo != nil && errors.Is(err, ErrNoVideoTrackFound) && ctx.Err() == nil {
				break
			}
			return nil, err
		}
		if len(hdr) < 8 {
			break
		}
		boxType, hdrLen, boxSize, unbounded, ok := parseMP4BoxHeader(hdr)
		if !ok {
			break
		}
		childStart := pos + int64(hdrLen)
		childEnd := resolveChildBoxEnd(pos, boxSize, unbounded, moovEnd)
		if childEnd <= childStart {
			break
		}

		if boxType == "trak" {
			tr, tErr := parseMP4Trak(ctx, win, childStart, childEnd)
			if tErr != nil {
				if bestVideo != nil && errors.Is(tErr, ErrNoVideoTrackFound) && ctx.Err() == nil {
					break
				}
				return nil, tErr
			}
			switch tr.handlerType {
			case "vide":
				if tr.width == 0 && tr.tkhdWidth > 0 {
					tr.width = tr.tkhdWidth
				}
				if tr.height == 0 && tr.tkhdHeight > 0 {
					tr.height = tr.tkhdHeight
				}
				if tr.width > 0 || tr.height > 0 || tr.codec != "" {
					if isBetterMP4VideoTrack(bestVideo, &tr) {
						cp := tr
						bestVideo = &cp
					}
				}
			case "soun":
				if tr.codec != "" && bestAudioCodec == "" {
					bestAudioCodec = tr.codec
				}
			}
		}

		if childEnd <= pos {
			break
		}
		pos = childEnd
	}

	if bestVideo == nil {
		return nil, ErrNoVideoTrackFound
	}
	return &ContainerHeaderInfo{
		Container:  "mp4",
		Width:      bestVideo.width,
		Height:     bestVideo.height,
		VideoCodec: bestVideo.codec,
		AudioCodec: bestAudioCodec,
		HasHDR:     bestVideo.hasHDR || bestVideo.hasDoVi,
		HasDoVi:    bestVideo.hasDoVi,
	}, nil
}

func isBetterMP4VideoTrack(curr, cand *mp4ParsedTrack) bool {
	if cand == nil {
		return false
	}
	if curr == nil {
		return true
	}
	currCover := curr.codec == "mjpeg"
	candCover := cand.codec == "mjpeg"
	if currCover != candCover {
		return !candCover
	}
	currPixels := int64(curr.width) * int64(curr.height)
	candPixels := int64(cand.width) * int64(cand.height)
	if candPixels != currPixels {
		return candPixels > currPixels
	}
	return curr.codec == "" && cand.codec != ""
}

func resolveChildBoxEnd(boxStart, boxSize int64, unbounded bool, parentEnd int64) int64 {
	if unbounded {
		return parentEnd
	}
	if boxSize <= 0 || boxStart > math.MaxInt64-boxSize {
		return 0
	}
	end := boxStart + boxSize
	if end > parentEnd {
		end = parentEnd
	}
	return end
}

func parseMP4Trak(ctx context.Context, win *mp4WindowReader, trakStart, trakEnd int64) (mp4ParsedTrack, error) {
	var out mp4ParsedTrack
	pos := trakStart
	for idx := 0; idx < mp4MaxChildBoxes && pos+8 <= trakEnd; idx++ {
		hdr, err := win.readAt(ctx, pos, 16)
		if err != nil {
			return out, err
		}
		if len(hdr) < 8 {
			break
		}
		boxType, hdrLen, boxSize, unbounded, ok := parseMP4BoxHeader(hdr)
		if !ok {
			break
		}
		childStart := pos + int64(hdrLen)
		childEnd := resolveChildBoxEnd(pos, boxSize, unbounded, trakEnd)
		if childEnd <= childStart {
			break
		}

		switch boxType {
		case "tkhd":
			readLen := int(childEnd - childStart)
			if readLen > 128 {
				readLen = 128
			}
			if payload, err := win.readAt(ctx, childStart, readLen); err == nil {
				w, h := parseMP4TkhdDimensions(payload)
				out.tkhdWidth = w
				out.tkhdHeight = h
			}
		case "mdia":
			if err := parseMP4Mdia(ctx, win, childStart, childEnd, &out); err != nil {
				return out, err
			}
		}

		if childEnd <= pos {
			break
		}
		pos = childEnd
	}
	return out, nil
}

func parseMP4TkhdDimensions(payload []byte) (width, height int) {
	if len(payload) < 4 {
		return 0, 0
	}
	version := payload[0]
	var wOff, hOff int
	switch version {
	case 0:
		wOff, hOff = 76, 80
	case 1:
		wOff, hOff = 88, 92
	default:
		return 0, 0
	}
	if len(payload) < hOff+4 {
		return 0, 0
	}
	// tkhd width and height are 16.16 fixed-point unsigned values.
	wFixed := binary.BigEndian.Uint32(payload[wOff : wOff+4])
	hFixed := binary.BigEndian.Uint32(payload[hOff : hOff+4])
	return int(wFixed >> 16), int(hFixed >> 16)
}

func parseMP4Mdia(ctx context.Context, win *mp4WindowReader, mdiaStart, mdiaEnd int64, out *mp4ParsedTrack) error {
	var minfStart, minfEnd int64
	pos := mdiaStart
	for idx := 0; idx < mp4MaxChildBoxes && pos+8 <= mdiaEnd; idx++ {
		hdr, err := win.readAt(ctx, pos, 16)
		if err != nil {
			return err
		}
		if len(hdr) < 8 {
			break
		}
		boxType, hdrLen, boxSize, unbounded, ok := parseMP4BoxHeader(hdr)
		if !ok {
			break
		}
		childStart := pos + int64(hdrLen)
		childEnd := resolveChildBoxEnd(pos, boxSize, unbounded, mdiaEnd)
		if childEnd <= childStart {
			break
		}

		switch boxType {
		case "hdlr":
			readLen := int(childEnd - childStart)
			if readLen > 64 {
				readLen = 64
			}
			payload, err := win.readAt(ctx, childStart, readLen)
			if err != nil {
				return err
			}
			if len(payload) >= 12 {
				out.handlerType = string(payload[8:12])
			}
		case "minf":
			minfStart, minfEnd = childStart, childEnd
		}

		if childEnd <= pos {
			break
		}
		pos = childEnd
	}

	if (out.handlerType == "vide" || out.handlerType == "soun") && minfEnd > minfStart {
		return parseMP4Minf(ctx, win, minfStart, minfEnd, out)
	}
	return nil
}

func parseMP4Minf(ctx context.Context, win *mp4WindowReader, minfStart, minfEnd int64, out *mp4ParsedTrack) error {
	pos := minfStart
	for idx := 0; idx < mp4MaxChildBoxes && pos+8 <= minfEnd; idx++ {
		hdr, err := win.readAt(ctx, pos, 16)
		if err != nil {
			return err
		}
		if len(hdr) < 8 {
			break
		}
		boxType, hdrLen, boxSize, unbounded, ok := parseMP4BoxHeader(hdr)
		if !ok {
			break
		}
		childStart := pos + int64(hdrLen)
		childEnd := resolveChildBoxEnd(pos, boxSize, unbounded, minfEnd)
		if childEnd <= childStart {
			break
		}
		if boxType == "stbl" {
			return parseMP4Stbl(ctx, win, childStart, childEnd, out)
		}
		if childEnd <= pos {
			break
		}
		pos = childEnd
	}
	return nil
}

func parseMP4Stbl(ctx context.Context, win *mp4WindowReader, stblStart, stblEnd int64, out *mp4ParsedTrack) error {
	pos := stblStart
	for idx := 0; idx < mp4MaxChildBoxes && pos+8 <= stblEnd; idx++ {
		hdr, err := win.readAt(ctx, pos, 16)
		if err != nil {
			return err
		}
		if len(hdr) < 8 {
			break
		}
		boxType, hdrLen, boxSize, unbounded, ok := parseMP4BoxHeader(hdr)
		if !ok {
			break
		}
		childStart := pos + int64(hdrLen)
		childEnd := resolveChildBoxEnd(pos, boxSize, unbounded, stblEnd)
		if childEnd <= childStart {
			break
		}
		// Only read stsd; huge sample tables (stsz, stco, co64, stts, ctts) are skipped with 0 network bytes!
		if boxType == "stsd" {
			stsdLen := childEnd - childStart
			if stsdLen > MaxMP4SingleBoxReadBytes {
				stsdLen = MaxMP4SingleBoxReadBytes
			}
			payload, err := win.readAt(ctx, childStart, int(stsdLen))
			if err != nil {
				return err
			}
			parseMP4StsdPayload(payload, out)
			return nil
		}
		if childEnd <= pos {
			break
		}
		pos = childEnd
	}
	return nil
}

func parseMP4StsdPayload(payload []byte, out *mp4ParsedTrack) {
	// stsd FullBox header: 4 bytes version/flags + 4 bytes entry_count = 8 bytes.
	if len(payload) < 16 || out == nil {
		return
	}
	entryCount := int(binary.BigEndian.Uint32(payload[4:8]))
	if entryCount <= 0 {
		return
	}
	if entryCount > 16 {
		entryCount = 16
	}

	pos := 8
	for i := 0; i < entryCount && pos+8 <= len(payload); i++ {
		entryType, hdrLen, entrySize, unbounded, ok := parseMP4BoxHeader(payload[pos:])
		if !ok || hdrLen <= 0 {
			break
		}
		dataStart := pos + hdrLen
		var dataEnd int
		if unbounded || int64(pos)+entrySize > int64(len(payload)) {
			dataEnd = len(payload)
		} else {
			dataEnd = pos + int(entrySize)
		}
		if dataEnd <= dataStart {
			break
		}
		entryBody := payload[dataStart:dataEnd]

		switch out.handlerType {
		case "vide":
			parseMP4VisualSampleEntry(entryType, entryBody, out)
		case "soun":
			if c := mapMP4AudioFourCC(entryType); c != "" && out.codec == "" {
				out.codec = c
			}
		}
		pos = dataEnd
	}
}

func parseMP4VisualSampleEntry(fourCC string, body []byte, out *mp4ParsedTrack) {
	codec, dovi := mapFourCCVideoCodec(fourCC)
	if codec != "" && out.codec == "" {
		out.codec = codec
	}
	if dovi {
		out.hasDoVi = true
		out.hasHDR = true
	}

	// ISO/IEC 14496-12 VisualSampleEntry fixed fields:
	// [0..7] SampleEntry (6 reserved + 2 data_reference_index)
	// [8..23] pre_defined / reserved / QuickTime version+vendor
	// [24..25] width (uint16 BE)
	// [26..27] height (uint16 BE)
	// [28..77] horiz/vert resolution, frame_count, compressorname[32], depth, pre_defined
	// [78..] nested extension boxes (avcC, hvcC, av1C, dvcC, dvvC, dvwC, colr, sinf, ...)
	if len(body) >= 28 {
		w := int(binary.BigEndian.Uint16(body[24:26]))
		h := int(binary.BigEndian.Uint16(body[26:28]))
		if w > out.width {
			out.width = w
		}
		if h > out.height {
			out.height = h
		}
	}

	if len(body) <= 78 {
		return
	}
	childStartOffset := 78
	if !hasValidMP4ChildBoxAt(body[childStartOffset:]) && len(body) > 94 {
		qtVer := binary.BigEndian.Uint16(body[8:10])
		if qtVer == 1 && hasValidMP4ChildBoxAt(body[94:]) {
			childStartOffset = 94
		}
	}
	inspectMP4VisualChildBoxes(body[childStartOffset:], out, 0)
}

func hasValidMP4ChildBoxAt(b []byte) bool {
	_, hdrLen, sz, unbounded, ok := parseMP4BoxHeader(b)
	if !ok || hdrLen <= 0 {
		return false
	}
	return unbounded || (sz >= int64(hdrLen) && sz <= int64(len(b)))
}

func inspectMP4VisualChildBoxes(b []byte, out *mp4ParsedTrack, depth int) {
	if depth > 3 {
		return
	}
	pos := 0
	for pos+8 <= len(b) {
		boxType, hdrLen, boxSize, unbounded, ok := parseMP4BoxHeader(b[pos:])
		if !ok || hdrLen <= 0 {
			break
		}
		dataStart := pos + hdrLen
		var dataEnd int
		if unbounded || int64(pos)+boxSize > int64(len(b)) {
			dataEnd = len(b)
		} else {
			dataEnd = pos + int(boxSize)
		}
		if dataEnd < dataStart {
			break
		}
		val := b[dataStart:dataEnd]

		switch boxType {
		case "dvcC", "dvvC", "dvwC":
			out.hasDoVi = true
			out.hasHDR = true
		case "colr":
			if parseMP4ColrHasHDR(val) {
				out.hasHDR = true
			}
		case "sinf", "schi":
			inspectMP4VisualChildBoxes(val, out, depth+1)
		case "frma":
			if len(val) >= 4 {
				if origCodec, dv := mapFourCCVideoCodec(string(val[:4])); origCodec != "" {
					out.codec = origCodec
					if dv {
						out.hasDoVi = true
						out.hasHDR = true
					}
				}
			}
		}

		if dataEnd <= pos {
			break
		}
		pos = dataEnd
	}
}

func parseMP4ColrHasHDR(val []byte) bool {
	// ISO BMFF 'nclx' (11 bytes) & QuickTime 'nclc' (10 bytes):
	// [0..3]: colour_type ("nclx" or "nclc")
	// [4..5]: colour_primaries (uint16 BE)
	// [6..7]: transfer_characteristics (uint16 BE) -> 16 = PQ, 18 = HLG
	if len(val) < 8 {
		return false
	}
	colourType := string(val[0:4])
	if colourType != "nclx" && colourType != "nclc" {
		return false
	}
	tc := binary.BigEndian.Uint16(val[6:8])
	return tc == 16 || tc == 18
}

func mapFourCCVideoCodec(fourCC string) (codec string, hasDoVi bool) {
	switch strings.ToLower(strings.TrimSpace(fourCC)) {
	case "avc1", "avc3", "h264", "x264":
		return "h264", false
	case "hvc1", "hev1", "hevc", "h265", "x265":
		return "hevc", false
	case "dvh1", "dvhe":
		return "hevc", true
	case "av01":
		return "av1", false
	case "dav1":
		return "av1", true
	case "vp09", "vp90":
		return "vp9", false
	case "vp08", "vp80":
		return "vp8", false
	case "mp4v", "xvid", "divx", "dx50", "fmp4":
		return "mpeg4", false
	case "dva1", "dvav":
		return "h264", true
	case "apch", "apcn", "apcs", "apco", "ap4h", "ap4x":
		return "prores", false
	case "jpeg", "mjpa", "mjpb", "mjpg":
		return "mjpeg", false
	default:
		return "", false
	}
}

func mapMP4AudioFourCC(fourCC string) string {
	switch strings.ToLower(strings.TrimSpace(fourCC)) {
	case "mp4a":
		return "aac"
	case "ac-3":
		return "ac3"
	case "ec-3":
		return "eac3"
	case "opus":
		return "opus"
	case "flac":
		return "flac"
	case "alac":
		return "alac"
	case "mlpa":
		return "truehd"
	case "dtsc", "dtsh", "dtsl", "dtse":
		return "dts"
	default:
		return ""
	}
}
