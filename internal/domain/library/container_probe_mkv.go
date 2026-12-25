package library

import (
	"bytes"
	"context"
	"math"
	"math/bits"
	"strings"
)

const (
	ebmlIDHeader               = 0x1A45DFA3
	ebmlIDVoid                 = 0xEC
	ebmlIDCRC32                = 0xBF
	mkvIDSegment               = 0x18538067
	mkvIDSeekHead              = 0x114D9B74
	mkvIDSeek                  = 0x4DBB
	mkvIDSeekID                = 0x53AB
	mkvIDSeekPosition          = 0x53AC
	mkvIDTracks                = 0x1654AE6B
	mkvIDCluster               = 0x1F43B675
	mkvIDTrackEntry            = 0xAE
	mkvIDTrackType             = 0x83
	mkvIDFlagDefault           = 0x88
	mkvIDCodecID               = 0x86
	mkvIDCodecPrivate          = 0x63A2
	mkvIDVideo                 = 0xE0
	mkvIDPixelWidth            = 0xB0
	mkvIDPixelHeight           = 0xBA
	mkvIDDisplayWidth          = 0x54B0
	mkvIDDisplayHeight         = 0x54BA
	mkvIDColour                = 0x55B0
	mkvIDTransferChar          = 0x55BA
	mkvIDBlockAdditionMapping  = 0x41E4
	mkvIDBlockAddIDName        = 0x41A4
	mkvIDBlockAddIDType        = 0x41E7
	mkvBlockAddTypeDoViDvcC    = 0x64766343 // "dvcC"
	mkvBlockAddTypeDoViDvvC    = 0x64767643 // "dvvC"
	mkvBlockAddTypeDoViDvwC    = 0x64767743 // "dvwC"
	mkvFollowupRangeChunkBytes = 256 * 1024 // Bounded 256 KiB follow-up Range read
)

func hasEBMLHeaderMagic(b []byte) bool {
	return len(b) >= 4 && b[0] == 0x1A && b[1] == 0x45 && b[2] == 0xDF && b[3] == 0xA3
}

// readEBMLID reads a 1..4 byte EBML Element ID, preserving the leading VINT marker bit.
func readEBMLID(b []byte) (id uint64, n int, ok bool) {
	if len(b) == 0 || b[0] == 0 {
		return 0, 0, false
	}
	width := bits.LeadingZeros8(b[0]) + 1
	if width < 1 || width > 4 || len(b) < width {
		return 0, 0, false
	}
	var v uint64
	for i := 0; i < width; i++ {
		v = (v << 8) | uint64(b[i])
	}
	return v, width, true
}

// readEBMLSize reads a 1..8 byte EBML Element Data Size, stripping the leading VINT
// marker bit and flagging unknown-size sentinel values (all data bits == 1).
func readEBMLSize(b []byte) (size int64, unknown bool, n int, ok bool) {
	if len(b) == 0 || b[0] == 0 {
		return 0, false, 0, false
	}
	lz := bits.LeadingZeros8(b[0])
	width := lz + 1
	if width < 1 || width > 8 || len(b) < width {
		return 0, false, 0, false
	}
	mask := byte(0xFF >> (lz + 1))
	val := uint64(b[0] & mask)
	for i := 1; i < width; i++ {
		val = (val << 8) | uint64(b[i])
	}
	allOnes := (uint64(1) << uint(7*width)) - 1
	if val == allOnes {
		return 0, true, width, true
	}
	if val > math.MaxInt64 {
		return 0, false, 0, false
	}
	return int64(val), false, width, true
}

func readEBMLHeader(b []byte) (id uint64, size int64, unknown bool, hdrLen int, ok bool) {
	eid, idLen, ok := readEBMLID(b)
	if !ok {
		return 0, 0, false, 0, false
	}
	sz, unk, szLen, ok := readEBMLSize(b[idLen:])
	if !ok {
		return 0, 0, false, 0, false
	}
	return eid, sz, unk, idLen + szLen, true
}

func readEBMLUint(b []byte) uint64 {
	if len(b) == 0 || len(b) > 8 {
		return 0
	}
	var v uint64
	for _, x := range b {
		v = (v << 8) | uint64(x)
	}
	return v
}

func probeMKVFromInitialChunk(ctx context.Context, src RangeSectionReader, firstChunk []byte) (*ContainerHeaderInfo, error) {
	if !hasEBMLHeaderMagic(firstChunk) {
		return nil, ErrUnsupportedContainer
	}

	// Step 1: Locate Segment (0x18538067) after EBML header.
	pos := 0
	segmentDataOffset := int64(-1)
	segmentEnd := int64(math.MaxInt64)
	for pos < len(firstChunk) {
		id, sz, unk, hdrLen, ok := readEBMLHeader(firstChunk[pos:])
		if !ok || hdrLen <= 0 {
			break
		}
		dataStart := pos + hdrLen
		if id == mkvIDSegment {
			segmentDataOffset = int64(dataStart)
			if !unk && sz >= 0 && int64(dataStart) <= math.MaxInt64-sz {
				segmentEnd = int64(dataStart) + sz
			}
			break
		}
		if unk || sz < 0 || int64(dataStart) > int64(len(firstChunk))-sz {
			return nil, ErrNoVideoTrackFound
		}
		pos = dataStart + int(sz)
	}
	if segmentDataOffset < 0 || segmentDataOffset >= int64(len(firstChunk)) {
		return nil, ErrNoVideoTrackFound
	}

	// Step 2: Scan Segment children in initial 256 KiB buffer for Tracks or SeekHead.
	scanPos := int(segmentDataOffset)
	scanLimit := len(firstChunk)
	if segmentEnd < int64(scanLimit) {
		scanLimit = int(segmentEnd)
	}

	tracksSeekOffset := int64(-1)
	partialTracksOffset := int64(-1)
	nextAfterLargeElemOffset := int64(-1)

	for scanPos < scanLimit {
		id, sz, unk, hdrLen, ok := readEBMLHeader(firstChunk[scanPos:scanLimit])
		if !ok || hdrLen <= 0 {
			break
		}
		elemDataStart := scanPos + hdrLen

		if id == mkvIDTracks {
			if unk {
				return parseMKVTracksPayload(firstChunk[elemDataStart:scanLimit])
			}
			if sz >= 0 && int64(elemDataStart)+sz <= int64(scanLimit) {
				payload := firstChunk[elemDataStart : elemDataStart+int(sz)]
				return parseMKVTracksPayload(payload)
			}
			// Tracks starts near the end of the initial 256 KiB chunk and straddles the boundary.
			partialTracksOffset = int64(scanPos)
			break
		}

		if id == mkvIDSeekHead && !unk && sz > 0 && int64(elemDataStart)+sz <= int64(scanLimit) {
			if relPos, found := parseMKVSeekHeadForTracks(firstChunk[elemDataStart : elemDataStart+int(sz)]); found {
				if relPos <= uint64(math.MaxInt64-segmentDataOffset) {
					tracksSeekOffset = segmentDataOffset + int64(relPos)
				}
			}
		}

		if id == mkvIDCluster {
			// Media clusters follow metadata headers; stop linear scan and use SeekHead if Tracks wasn't before Clusters.
			break
		}
		if unk || sz < 0 {
			break
		}
		if int64(elemDataStart)+sz > int64(scanLimit) {
			// A large non-Cluster metadata element (e.g. anime font Attachments / Void) straddles 256 KiB;
			// remember its exact end offset as a fallback jump target if SeekHead did not point to Tracks.
			if int64(elemDataStart) <= math.MaxInt64-sz {
				nextAfterLargeElemOffset = int64(elemDataStart) + sz
			}
			break
		}
		scanPos = elemDataStart + int(sz)
	}

	// Step 3: At most 1 bounded 256 KiB follow-up Range request when Tracks was straddling
	// the initial chunk boundary, located via SeekHead, or immediately after a large metadata block.
	followupOffset := partialTracksOffset
	if followupOffset < 0 && tracksSeekOffset >= segmentDataOffset {
		followupOffset = tracksSeekOffset
	}
	if followupOffset < 0 && nextAfterLargeElemOffset >= segmentDataOffset {
		followupOffset = nextAfterLargeElemOffset
	}
	if followupOffset < 0 {
		return nil, ErrNoVideoTrackFound
	}
	if total := src.FileSize(); total > 0 && followupOffset >= total {
		return nil, ErrNoVideoTrackFound
	}

	secondChunk, err := src.ReadRange(ctx, followupOffset, mkvFollowupRangeChunkBytes)
	if err != nil && len(secondChunk) == 0 {
		return nil, err
	}
	if len(secondChunk) < 4 {
		return nil, ErrNoVideoTrackFound
	}

	// Locate Tracks inside the follow-up chunk (usually right at offset 0).
	p := 0
	for p < len(secondChunk) {
		id, sz, unk, hdrLen, ok := readEBMLHeader(secondChunk[p:])
		if !ok || hdrLen <= 0 {
			break
		}
		dataStart := p + hdrLen
		if id == mkvIDTracks {
			dataEnd := len(secondChunk)
			if !unk && sz >= 0 && int64(dataStart)+sz < int64(dataEnd) {
				dataEnd = dataStart + int(sz)
			}
			if dataStart >= dataEnd {
				return nil, ErrNoVideoTrackFound
			}
			return parseMKVTracksPayload(secondChunk[dataStart:dataEnd])
		}
		if unk || sz < 0 || int64(dataStart)+sz > int64(len(secondChunk)) {
			break
		}
		p = dataStart + int(sz)
	}

	return nil, ErrNoVideoTrackFound
}

func parseMKVSeekHeadForTracks(seekHeadPayload []byte) (uint64, bool) {
	pos := 0
	for pos < len(seekHeadPayload) {
		id, sz, unk, hdrLen, ok := readEBMLHeader(seekHeadPayload[pos:])
		if !ok || hdrLen <= 0 || unk || sz < 0 {
			break
		}
		dataStart := pos + hdrLen
		if int64(dataStart)+sz > int64(len(seekHeadPayload)) {
			break
		}
		if id == mkvIDSeek {
			seekID, seekPos, hasPos := parseMKVSeekEntry(seekHeadPayload[dataStart : dataStart+int(sz)])
			if hasPos && seekID == mkvIDTracks {
				return seekPos, true
			}
		}
		pos = dataStart + int(sz)
	}
	return 0, false
}

func parseMKVSeekEntry(entry []byte) (seekID uint64, seekPos uint64, hasPos bool) {
	pos := 0
	for pos < len(entry) {
		id, sz, unk, hdrLen, ok := readEBMLHeader(entry[pos:])
		if !ok || hdrLen <= 0 || unk || sz < 0 {
			break
		}
		dataStart := pos + hdrLen
		if int64(dataStart)+sz > int64(len(entry)) {
			break
		}
		val := entry[dataStart : dataStart+int(sz)]
		switch id {
		case mkvIDSeekID:
			seekID = readEBMLUint(val)
		case mkvIDSeekPosition:
			seekPos = readEBMLUint(val)
			hasPos = true
		}
		pos = dataStart + int(sz)
	}
	return seekID, seekPos, hasPos
}

type mkvParsedTrack struct {
	trackType   uint64
	flagDefault bool
	isCoverImg  bool
	width       int
	height      int
	codec       string
	hasHDR      bool
	hasDoVi     bool
}

func parseMKVTracksPayload(tracksPayload []byte) (*ContainerHeaderInfo, error) {
	var bestVideo *mkvParsedTrack
	var bestAudioCodec string

	pos := 0
	for pos < len(tracksPayload) {
		id, sz, unk, hdrLen, ok := readEBMLHeader(tracksPayload[pos:])
		if !ok || hdrLen <= 0 {
			break
		}
		dataStart := pos + hdrLen
		var dataEnd int
		if unk || int64(dataStart)+sz > int64(len(tracksPayload)) {
			// Allow parsing complete TrackEntry children even if outer Tracks was slightly truncated at chunk tail.
			dataEnd = len(tracksPayload)
		} else if sz >= 0 {
			dataEnd = dataStart + int(sz)
		} else {
			break
		}
		if id == mkvIDTrackEntry && dataEnd > dataStart {
			tr := parseMKVTrackEntry(tracksPayload[dataStart:dataEnd])
			switch tr.trackType {
			case 1: // Video track
				if tr.width > 0 || tr.height > 0 || tr.codec != "" {
					if isBetterMKVVideoTrack(bestVideo, &tr) {
						cp := tr
						bestVideo = &cp
					}
				}
			case 2: // Audio track
				if tr.codec != "" && bestAudioCodec == "" {
					bestAudioCodec = tr.codec
				}
			}
		}
		if dataEnd <= pos {
			break
		}
		pos = dataEnd
	}

	if bestVideo == nil {
		return nil, ErrNoVideoTrackFound
	}
	hasHDR := bestVideo.hasHDR || bestVideo.hasDoVi
	return &ContainerHeaderInfo{
		Container:  "mkv",
		Width:      bestVideo.width,
		Height:     bestVideo.height,
		VideoCodec: bestVideo.codec,
		AudioCodec: bestAudioCodec,
		HasHDR:     hasHDR,
		HasDoVi:    bestVideo.hasDoVi,
	}, nil
}

func isBetterMKVVideoTrack(curr, cand *mkvParsedTrack) bool {
	if cand == nil {
		return false
	}
	if curr == nil {
		return true
	}
	// Prefer real video streams over attached MJPEG/PNG cover art tracks.
	if curr.isCoverImg != cand.isCoverImg {
		return !cand.isCoverImg
	}
	currPixels := int64(curr.width) * int64(curr.height)
	candPixels := int64(cand.width) * int64(cand.height)
	if candPixels != currPixels {
		return candPixels > currPixels
	}
	if cand.flagDefault != curr.flagDefault {
		return cand.flagDefault
	}
	return curr.codec == "" && cand.codec != ""
}

func parseMKVTrackEntry(entry []byte) mkvParsedTrack {
	out := mkvParsedTrack{flagDefault: true}
	var rawCodecID string
	var codecPrivate []byte
	var pixelW, pixelH, dispW, dispH int

	pos := 0
	for pos < len(entry) {
		id, sz, unk, hdrLen, ok := readEBMLHeader(entry[pos:])
		if !ok || hdrLen <= 0 || unk || sz < 0 {
			break
		}
		dataStart := pos + hdrLen
		if int64(dataStart)+sz > int64(len(entry)) {
			break
		}
		val := entry[dataStart : dataStart+int(sz)]
		switch id {
		case mkvIDTrackType:
			out.trackType = readEBMLUint(val)
		case mkvIDFlagDefault:
			out.flagDefault = readEBMLUint(val) != 0
		case mkvIDCodecID:
			rawCodecID = strings.TrimSpace(strings.TrimRight(string(val), "\x00"))
		case mkvIDCodecPrivate:
			codecPrivate = val
		case mkvIDVideo:
			pw, ph, dw, dh, hdr := parseMKVVideoElement(val)
			if pw > 0 {
				pixelW = pw
			}
			if ph > 0 {
				pixelH = ph
			}
			if dw > 0 {
				dispW = dw
			}
			if dh > 0 {
				dispH = dh
			}
			if hdr {
				out.hasHDR = true
			}
		case mkvIDBlockAdditionMapping:
			if parseMKVBlockAdditionHasDoVi(val) {
				out.hasDoVi = true
				out.hasHDR = true
			}
		}
		pos = dataStart + int(sz)
	}

	if pixelW > 0 {
		out.width = pixelW
	} else if dispW > 0 {
		out.width = dispW
	}
	if pixelH > 0 {
		out.height = pixelH
	} else if dispH > 0 {
		out.height = dispH
	}

	switch out.trackType {
	case 1:
		codec, isImg, doviFromCodec := normalizeMKVVideoCodec(rawCodecID, codecPrivate)
		out.codec = codec
		out.isCoverImg = isImg
		if doviFromCodec {
			out.hasDoVi = true
			out.hasHDR = true
		}
	case 2:
		out.codec = normalizeMKVAudioCodec(rawCodecID)
	}
	return out
}

func parseMKVVideoElement(b []byte) (pixelW, pixelH, dispW, dispH int, hasHDR bool) {
	pos := 0
	for pos < len(b) {
		id, sz, unk, hdrLen, ok := readEBMLHeader(b[pos:])
		if !ok || hdrLen <= 0 || unk || sz < 0 {
			break
		}
		dataStart := pos + hdrLen
		if int64(dataStart)+sz > int64(len(b)) {
			break
		}
		val := b[dataStart : dataStart+int(sz)]
		switch id {
		case mkvIDPixelWidth:
			if u := readEBMLUint(val); u <= 65535 {
				pixelW = int(u)
			}
		case mkvIDPixelHeight:
			if u := readEBMLUint(val); u <= 65535 {
				pixelH = int(u)
			}
		case mkvIDDisplayWidth:
			if u := readEBMLUint(val); u <= 65535 {
				dispW = int(u)
			}
		case mkvIDDisplayHeight:
			if u := readEBMLUint(val); u <= 65535 {
				dispH = int(u)
			}
		case mkvIDColour:
			if parseMKVColourHasHDR(val) {
				hasHDR = true
			}
		}
		pos = dataStart + int(sz)
	}
	return pixelW, pixelH, dispW, dispH, hasHDR
}

func parseMKVColourHasHDR(b []byte) bool {
	pos := 0
	for pos < len(b) {
		id, sz, unk, hdrLen, ok := readEBMLHeader(b[pos:])
		if !ok || hdrLen <= 0 || unk || sz < 0 {
			break
		}
		dataStart := pos + hdrLen
		if int64(dataStart)+sz > int64(len(b)) {
			break
		}
		if id == mkvIDTransferChar {
			tc := readEBMLUint(b[dataStart : dataStart+int(sz)])
			// ITU-T H.273 TransferCharacteristics: 16 = SMPTE ST 2084 (PQ), 18 = ARIB STD-B67 (HLG).
			if tc == 16 || tc == 18 {
				return true
			}
		}
		pos = dataStart + int(sz)
	}
	return false
}

func parseMKVBlockAdditionHasDoVi(b []byte) bool {
	pos := 0
	for pos < len(b) {
		id, sz, unk, hdrLen, ok := readEBMLHeader(b[pos:])
		if !ok || hdrLen <= 0 || unk || sz < 0 {
			break
		}
		dataStart := pos + hdrLen
		if int64(dataStart)+sz > int64(len(b)) {
			break
		}
		val := b[dataStart : dataStart+int(sz)]
		switch id {
		case mkvIDBlockAddIDType:
			switch readEBMLUint(val) {
			case mkvBlockAddTypeDoViDvcC, mkvBlockAddTypeDoViDvvC, mkvBlockAddTypeDoViDvwC:
				return true
			}
		case mkvIDBlockAddIDName:
			low := strings.ToLower(string(val))
			if strings.Contains(low, "dolby vision") || strings.Contains(low, "dovi") {
				return true
			}
		}
		pos = dataStart + int(sz)
	}
	return false
}

func normalizeMKVVideoCodec(codecID string, codecPrivate []byte) (codec string, isCoverImg bool, hasDoVi bool) {
	upper := strings.ToUpper(strings.TrimSpace(codecID))
	if len(codecPrivate) >= 4 && (bytes.Contains(codecPrivate, []byte("dvcC")) || bytes.Contains(codecPrivate, []byte("dvvC")) || bytes.Contains(codecPrivate, []byte("dvwC"))) {
		hasDoVi = true
	}

	switch {
	case upper == "V_MPEG4/ISO/AVC":
		return "h264", false, hasDoVi
	case upper == "V_MPEGH/ISO/HEVC":
		return "hevc", false, hasDoVi
	case upper == "V_AV1":
		return "av1", false, hasDoVi
	case upper == "V_VP9":
		return "vp9", false, hasDoVi
	case upper == "V_VP8":
		return "vp8", false, hasDoVi
	case upper == "V_MPEG2" || upper == "V_MPEG1":
		return "mpeg2video", false, hasDoVi
	case strings.HasPrefix(upper, "V_MPEG4/ISO/") || upper == "V_MPEG4/MS/V3":
		return "mpeg4", false, hasDoVi
	case upper == "V_THEORA":
		return "theora", false, hasDoVi
	case upper == "V_PRORES":
		return "prores", false, hasDoVi
	case upper == "V_MJPEG" || strings.HasPrefix(upper, "V_PNG") || strings.HasPrefix(upper, "V_JPEG") || strings.HasPrefix(upper, "V_BMP"):
		return "mjpeg", true, false
	case upper == "V_MS/VFW/FOURCC":
		// BITMAPINFOHEADER stores biCompression FourCC at byte offset 16..20.
		if len(codecPrivate) >= 20 {
			fourCC := string(codecPrivate[16:20])
			if mapped, dv := mapFourCCVideoCodec(fourCC); mapped != "" {
				return mapped, mapped == "mjpeg", hasDoVi || dv
			}
		}
		return "", false, hasDoVi
	default:
		return "", false, hasDoVi
	}
}

func normalizeMKVAudioCodec(codecID string) string {
	upper := strings.ToUpper(strings.TrimSpace(codecID))
	switch {
	case strings.HasPrefix(upper, "A_AAC"):
		return "aac"
	case upper == "A_EAC3":
		return "eac3"
	case upper == "A_AC3":
		return "ac3"
	case upper == "A_TRUEHD":
		return "truehd"
	case upper == "A_MLP":
		return "mlp"
	case strings.HasPrefix(upper, "A_DTS"):
		return "dts"
	case upper == "A_FLAC":
		return "flac"
	case upper == "A_OPUS":
		return "opus"
	case upper == "A_VORBIS":
		return "vorbis"
	case upper == "A_MPEG/L3":
		return "mp3"
	case strings.HasPrefix(upper, "A_PCM"):
		return "pcm"
	default:
		return ""
	}
}
