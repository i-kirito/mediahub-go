package library

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"testing"
)

// countingRangeReader wraps a byte slice as a RangeSectionReader and counts Range calls.
type countingRangeReader struct {
	data        []byte
	reportSize  int64 // -1 hides total size; 0 uses len(data)
	readOffsets []int64
	readLengths []int
}

func newCountingRangeReader(data []byte) *countingRangeReader {
	return &countingRangeReader{data: data, reportSize: int64(len(data))}
}

func (c *countingRangeReader) FileSize() int64 {
	if c.reportSize < 0 {
		return 0
	}
	return c.reportSize
}

func (c *countingRangeReader) ReadRange(_ context.Context, offset int64, length int) ([]byte, error) {
	c.readOffsets = append(c.readOffsets, offset)
	c.readLengths = append(c.readLengths, length)
	if offset < 0 || offset >= int64(len(c.data)) || length <= 0 {
		return nil, nil
	}
	end := offset + int64(length)
	if end > int64(len(c.data)) {
		end = int64(len(c.data))
	}
	out := make([]byte, end-offset)
	copy(out, c.data[offset:end])
	return out, nil
}

// --- EBML / MKV binary builders for unit tests ---

func ebmlEncodeID(id uint64) []byte {
	switch {
	case id <= 0xFF:
		return []byte{byte(id)}
	case id <= 0xFFFF:
		return []byte{byte(id >> 8), byte(id)}
	case id <= 0xFFFFFF:
		return []byte{byte(id >> 16), byte(id >> 8), byte(id)}
	default:
		return []byte{byte(id >> 24), byte(id >> 16), byte(id >> 8), byte(id)}
	}
}

func ebmlEncodeSize(sz int) []byte {
	switch {
	case sz < 0x7F:
		return []byte{0x80 | byte(sz)}
	case sz < 0x3FFF:
		return []byte{0x40 | byte(sz>>8), byte(sz)}
	case sz < 0x1FFFFF:
		return []byte{0x20 | byte(sz>>16), byte(sz >> 8), byte(sz)}
	default:
		return []byte{0x10 | byte(sz>>24), byte(sz >> 16), byte(sz >> 8), byte(sz)}
	}
}

func ebmlElem(id uint64, payload []byte) []byte {
	var b bytes.Buffer
	b.Write(ebmlEncodeID(id))
	b.Write(ebmlEncodeSize(len(payload)))
	b.Write(payload)
	return b.Bytes()
}

func ebmlUintElem(id uint64, v uint64) []byte {
	if v == 0 {
		return ebmlElem(id, []byte{0})
	}
	var tmp [8]byte
	binary.BigEndian.PutUint64(tmp[:], v)
	i := 0
	for i < 7 && tmp[i] == 0 {
		i++
	}
	return ebmlElem(id, tmp[i:])
}

func ebmlStrElem(id uint64, s string) []byte {
	return ebmlElem(id, []byte(s))
}

type synthMKVTrackSpec struct {
	trackType     uint64
	codecID       string
	codecPrivate  []byte
	pixelW        uint64
	pixelH        uint64
	displayW      uint64
	displayH      uint64
	transferChar  uint64
	blockAddType  uint64
	blockAddName  string
	flagDefault   *uint64
}

func buildSynthMKVTrackEntry(sp synthMKVTrackSpec) []byte {
	var body bytes.Buffer
	body.Write(ebmlUintElem(mkvIDTrackType, sp.trackType))
	if sp.flagDefault != nil {
		body.Write(ebmlUintElem(mkvIDFlagDefault, *sp.flagDefault))
	}
	if sp.codecID != "" {
		body.Write(ebmlStrElem(mkvIDCodecID, sp.codecID))
	}
	if len(sp.codecPrivate) > 0 {
		body.Write(ebmlElem(mkvIDCodecPrivate, sp.codecPrivate))
	}
	if sp.trackType == 1 {
		var vid bytes.Buffer
		if sp.pixelW > 0 {
			vid.Write(ebmlUintElem(mkvIDPixelWidth, sp.pixelW))
		}
		if sp.pixelH > 0 {
			vid.Write(ebmlUintElem(mkvIDPixelHeight, sp.pixelH))
		}
		if sp.displayW > 0 {
			vid.Write(ebmlUintElem(mkvIDDisplayWidth, sp.displayW))
		}
		if sp.displayH > 0 {
			vid.Write(ebmlUintElem(mkvIDDisplayHeight, sp.displayH))
		}
		if sp.transferChar > 0 {
			vid.Write(ebmlElem(mkvIDColour, ebmlUintElem(mkvIDTransferChar, sp.transferChar)))
		}
		body.Write(ebmlElem(mkvIDVideo, vid.Bytes()))
	}
	if sp.blockAddType > 0 || sp.blockAddName != "" {
		var bam bytes.Buffer
		if sp.blockAddType > 0 {
			bam.Write(ebmlUintElem(mkvIDBlockAddIDType, sp.blockAddType))
		}
		if sp.blockAddName != "" {
			bam.Write(ebmlStrElem(mkvIDBlockAddIDName, sp.blockAddName))
		}
		body.Write(ebmlElem(mkvIDBlockAdditionMapping, bam.Bytes()))
	}
	return ebmlElem(mkvIDTrackEntry, body.Bytes())
}

func buildSynthMKVHeader() []byte {
	// DocType = "matroska" (0x4282)
	return ebmlElem(ebmlIDHeader, ebmlStrElem(0x4282, "matroska"))
}

func TestPureGoMKVParserCodecsHDRDoViSeekHeadAndUnknownSize(t *testing.T) {
	ctx := context.Background()

	t.Run("hevc_4k_dovi_and_cover_art_skip", func(t *testing.T) {
		var tracksPayload bytes.Buffer
		// Secondary cover-art MJPEG video track must be skipped in favor of real HEVC video track.
		tracksPayload.Write(buildSynthMKVTrackEntry(synthMKVTrackSpec{
			trackType: 1,
			codecID:   "V_MJPEG",
			pixelW:    600,
			pixelH:    800,
		}))
		tracksPayload.Write(buildSynthMKVTrackEntry(synthMKVTrackSpec{
			trackType:    1,
			codecID:      "V_MPEGH/ISO/HEVC",
			pixelW:       3840,
			pixelH:       2160,
			transferChar: 16, // PQ HDR10
			blockAddType: mkvBlockAddTypeDoViDvcC,
		}))
		tracksPayload.Write(buildSynthMKVTrackEntry(synthMKVTrackSpec{
			trackType: 2,
			codecID:   "A_EAC3",
		}))

		var file bytes.Buffer
		file.Write(buildSynthMKVHeader())
		file.Write(ebmlElem(mkvIDSegment, ebmlElem(mkvIDTracks, tracksPayload.Bytes())))

		src := newCountingRangeReader(file.Bytes())
		got, err := ProbeContainerHeader(ctx, src, "sample.mkv")
		if err != nil {
			t.Fatalf("ProbeContainerHeader: %v", err)
		}
		if got.Container != "mkv" || got.Width != 3840 || got.Height != 2160 || got.VideoCodec != "hevc" || got.AudioCodec != "eac3" || !got.HasHDR || !got.HasDoVi {
			t.Fatalf("unexpected MKV metadata: %+v", got)
		}
		if len(src.readOffsets) != 1 {
			t.Fatalf("expected 1 Range read when Tracks is in initial 256 KiB, got %d", len(src.readOffsets))
		}
	})

	t.Run("av1_hlg_hdr_unknown_size_segment_and_display_fallback", func(t *testing.T) {
		tracksElem := ebmlElem(mkvIDTracks, buildSynthMKVTrackEntry(synthMKVTrackSpec{
			trackType:    1,
			codecID:      "V_AV1",
			displayW:     1920,
			displayH:     1080,
			transferChar: 18, // HLG
		}))

		var file bytes.Buffer
		file.Write(buildSynthMKVHeader())
		// Segment with 8-byte unknown-size EBML VINT sentinel: 0x01 FF FF FF FF FF FF FF
		file.Write(ebmlEncodeID(mkvIDSegment))
		file.Write([]byte{0x01, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF})
		file.Write(tracksElem)

		src := newCountingRangeReader(file.Bytes())
		got, err := ProbeContainerHeader(ctx, src, "live.webm")
		if err != nil {
			t.Fatalf("ProbeContainerHeader unknown-size Segment: %v", err)
		}
		if got.Width != 1920 || got.Height != 1080 || got.VideoCodec != "av1" || !got.HasHDR || got.HasDoVi {
			t.Fatalf("unexpected AV1 HLG unknown-size Segment result: %+v", got)
		}
	})

	t.Run("vfw_fourcc_and_h264_sdr", func(t *testing.T) {
		bmi := make([]byte, 40)
		copy(bmi[16:20], "H264")
		tracksElem := ebmlElem(mkvIDTracks, buildSynthMKVTrackEntry(synthMKVTrackSpec{
			trackType:    1,
			codecID:      "V_MS/VFW/FOURCC",
			codecPrivate: bmi,
			pixelW:       1280,
			pixelH:       720,
		}))
		var file bytes.Buffer
		file.Write(buildSynthMKVHeader())
		file.Write(ebmlElem(mkvIDSegment, tracksElem))

		got, err := ProbeContainerHeader(ctx, newCountingRangeReader(file.Bytes()), "vfw.mkv")
		if err != nil {
			t.Fatalf("ProbeContainerHeader VFW: %v", err)
		}
		if got.Width != 1280 || got.Height != 720 || got.VideoCodec != "h264" || got.HasHDR || got.HasDoVi {
			t.Fatalf("unexpected VFW result: %+v", got)
		}
	})

	t.Run("tracks_after_512k_attachments_located_via_seekhead_in_2_reads", func(t *testing.T) {
		// Place a 520 KiB Void/Attachments block before Tracks so Tracks is outside initial 256 KiB,
		// and advertise Tracks's relative Segment offset in SeekHead!
		largePaddingElem := ebmlElem(0x1941A469, make([]byte, 520*1024)) // Attachments (520 KiB)
		tracksElem := ebmlElem(mkvIDTracks, buildSynthMKVTrackEntry(synthMKVTrackSpec{
			trackType: 1,
			codecID:   "V_MPEG4/ISO/AVC",
			pixelW:    1920,
			pixelH:    1080,
		}))

		// Build SeekHead twice so SeekPosition accurately accounts for SeekHead's own encoded byte length.
		buildSeekHead := func(relPos uint64) []byte {
			var seekEntry bytes.Buffer
			seekEntry.Write(ebmlElem(mkvIDSeekID, ebmlEncodeID(mkvIDTracks)))
			seekEntry.Write(ebmlUintElem(mkvIDSeekPosition, relPos))
			return ebmlElem(mkvIDSeekHead, ebmlElem(mkvIDSeek, seekEntry.Bytes()))
		}
		dummySH := buildSeekHead(600000)
		exactRelPos := uint64(len(dummySH) + len(largePaddingElem))
		finalSH := buildSeekHead(exactRelPos)
		if len(finalSH) != len(dummySH) {
			exactRelPos = uint64(len(finalSH) + len(largePaddingElem))
			finalSH = buildSeekHead(exactRelPos)
		}

		var segBody bytes.Buffer
		segBody.Write(finalSH)
		segBody.Write(largePaddingElem)
		segBody.Write(tracksElem)

		var file bytes.Buffer
		file.Write(buildSynthMKVHeader())
		file.Write(ebmlElem(mkvIDSegment, segBody.Bytes()))

		src := newCountingRangeReader(file.Bytes())
		got, err := ProbeContainerHeader(ctx, src, "font_heavy.mkv")
		if err != nil {
			t.Fatalf("ProbeContainerHeader SeekHead follow-up: %v", err)
		}
		if got.Width != 1920 || got.Height != 1080 || got.VideoCodec != "h264" {
			t.Fatalf("unexpected SeekHead MKV result: %+v", got)
		}
		if len(src.readOffsets) != 2 {
			t.Fatalf("expected exactly 2 Range reads via SeekHead, got %d (offsets=%v)", len(src.readOffsets), src.readOffsets)
		}
	})

	t.Run("tracks_after_512k_attachments_without_seekhead_jumps_in_2_reads", func(t *testing.T) {
		largePaddingElem := ebmlElem(0x1941A469, make([]byte, 520*1024))
		tracksElem := ebmlElem(mkvIDTracks, buildSynthMKVTrackEntry(synthMKVTrackSpec{
			trackType: 1,
			codecID:   "V_MPEGH/ISO/HEVC",
			pixelW:    1920,
			pixelH:    1080,
		}))

		var segBody bytes.Buffer
		segBody.Write(largePaddingElem)
		segBody.Write(tracksElem)

		var file bytes.Buffer
		file.Write(buildSynthMKVHeader())
		file.Write(ebmlElem(mkvIDSegment, segBody.Bytes()))

		src := newCountingRangeReader(file.Bytes())
		got, err := ProbeContainerHeader(ctx, src, "no_seekhead_fonts.mkv")
		if err != nil {
			t.Fatalf("ProbeContainerHeader no-SeekHead jump: %v", err)
		}
		if got.Width != 1920 || got.Height != 1080 || got.VideoCodec != "hevc" {
			t.Fatalf("unexpected no-SeekHead MKV result: %+v", got)
		}
		if len(src.readOffsets) != 2 {
			t.Fatalf("expected exactly 2 Range reads jumping past Attachments, got %d", len(src.readOffsets))
		}
	})

	t.Run("corrupted_and_truncated_ebml_never_panics", func(t *testing.T) {
		corruptSamples := [][]byte{
			{},
			{0x1A, 0x45},
			{0x1A, 0x45, 0xDF, 0xA3, 0x00, 0x00, 0x00, 0x00},                     // zero VINT size
			{0x1A, 0x45, 0xDF, 0xA3, 0x84, 'm', 'k', 'v', '!', 0x18, 0x53, 0x80}, // truncated Segment ID
			{0x1A, 0x45, 0xDF, 0xA3, 0x82, 'a', 'b', 0x18, 0x53, 0x80, 0x67, 0x88, 0xAE, 0xFF, 0x00},
		}
		for i, sample := range corruptSamples {
			_, err := ProbeContainerHeader(ctx, newCountingRangeReader(sample), "broken.mkv")
			if err == nil {
				t.Fatalf("sample %d: expected clean error on corrupt EBML", i)
			}
		}
	})
}

// --- ISO BMFF / MP4 binary builders for unit tests ---

func mp4Box(boxType string, payload []byte) []byte {
	total := 8 + len(payload)
	out := make([]byte, total)
	binary.BigEndian.PutUint32(out[0:4], uint32(total))
	copy(out[4:8], boxType)
	copy(out[8:], payload)
	return out
}

func mp4LargeBox(boxType string, payload []byte) []byte {
	total := uint64(16 + len(payload))
	out := make([]byte, total)
	binary.BigEndian.PutUint32(out[0:4], 1) // largesize indicator
	copy(out[4:8], boxType)
	binary.BigEndian.PutUint64(out[8:16], total)
	copy(out[16:], payload)
	return out
}

func buildSynthFtypBox() []byte {
	return mp4Box("ftyp", []byte("isom\x00\x00\x02\x00isomiso2mp41"))
}

func buildSynthTkhdBox(version byte, width, height uint16) []byte {
	var size int
	var wOff, hOff int
	if version == 1 {
		size, wOff, hOff = 96, 88, 92
	} else {
		size, wOff, hOff = 84, 76, 80
	}
	p := make([]byte, size)
	p[0] = version
	binary.BigEndian.PutUint32(p[wOff:wOff+4], uint32(width)<<16)
	binary.BigEndian.PutUint32(p[hOff:hOff+4], uint32(height)<<16)
	return mp4Box("tkhd", p)
}

func buildSynthHdlrBox(handlerType string) []byte {
	p := make([]byte, 24)
	copy(p[8:12], handlerType)
	return mp4Box("hdlr", p)
}

func buildSynthVisualStsd(fourCC string, width, height uint16, extraChildBoxes ...[]byte) []byte {
	var entry bytes.Buffer
	fixed := make([]byte, 78)
	binary.BigEndian.PutUint16(fixed[6:8], 1) // data_reference_index
	binary.BigEndian.PutUint16(fixed[24:26], width)
	binary.BigEndian.PutUint16(fixed[26:28], height)
	entry.Write(fixed)
	for _, cb := range extraChildBoxes {
		entry.Write(cb)
	}
	sampleEntry := mp4Box(fourCC, entry.Bytes())

	stsdPayload := make([]byte, 8+len(sampleEntry))
	binary.BigEndian.PutUint32(stsdPayload[4:8], 1) // entry_count = 1
	copy(stsdPayload[8:], sampleEntry)
	return mp4Box("stsd", stsdPayload)
}

func buildSynthAudioStsd(fourCC string) []byte {
	sampleEntry := mp4Box(fourCC, make([]byte, 28))
	stsdPayload := make([]byte, 8+len(sampleEntry))
	binary.BigEndian.PutUint32(stsdPayload[4:8], 1)
	copy(stsdPayload[8:], sampleEntry)
	return mp4Box("stsd", stsdPayload)
}

func buildSynthNclxColrBox(transferChar uint16) []byte {
	p := make([]byte, 11)
	copy(p[0:4], "nclx")
	binary.BigEndian.PutUint16(p[4:6], 9) // BT.2020
	binary.BigEndian.PutUint16(p[6:8], transferChar)
	binary.BigEndian.PutUint16(p[8:10], 9)
	return mp4Box("colr", p)
}

func TestPureGoMP4ParserFaststartTailMoovLargeSizeOversizedMoovAndDoViHDR(t *testing.T) {
	ctx := context.Background()

	t.Run("faststart_moov_hvc1_dvcC_dovi_single_read", func(t *testing.T) {
		stsd := buildSynthVisualStsd("hvc1", 3840, 2160, mp4Box("dvcC", make([]byte, 24)))
		stbl := mp4Box("stbl", stsd)
		minf := mp4Box("minf", stbl)
		mdia := mp4Box("mdia", append(buildSynthHdlrBox("vide"), minf...))
		trak := mp4Box("trak", append(buildSynthTkhdBox(0, 3840, 2160), mdia...))
		moov := mp4Box("moov", append(mp4Box("mvhd", make([]byte, 100)), trak...))

		var file bytes.Buffer
		file.Write(buildSynthFtypBox())
		file.Write(moov)
		file.Write(mp4Box("mdat", make([]byte, 1024)))

		src := newCountingRangeReader(file.Bytes())
		got, err := ProbeContainerHeader(ctx, src, "faststart.mp4")
		if err != nil {
			t.Fatalf("ProbeContainerHeader faststart: %v", err)
		}
		if got.Container != "mp4" || got.Width != 3840 || got.Height != 2160 || got.VideoCodec != "hevc" || !got.HasDoVi || !got.HasHDR {
			t.Fatalf("unexpected faststart MP4 result: %+v", got)
		}
		if len(src.readOffsets) != 1 {
			t.Fatalf("expected 1 Range read for faststart MP4, got %d", len(src.readOffsets))
		}
	})

	t.Run("mdat_first_64bit_largesize_moov_at_tail_and_colr_hdr", func(t *testing.T) {
		// 600 KiB 64-bit largesize mdat BEFORE moov (non-faststart MP4)!
		stsd := buildSynthVisualStsd("av01", 1920, 1080, buildSynthNclxColrBox(16))
		mdia := mp4Box("mdia", append(buildSynthHdlrBox("vide"), mp4Box("minf", mp4Box("stbl", stsd))...))
		vTrak := mp4Box("trak", append(buildSynthTkhdBox(0, 1920, 1080), mdia...))

		aMdia := mp4Box("mdia", append(buildSynthHdlrBox("soun"), mp4Box("minf", mp4Box("stbl", buildSynthAudioStsd("ec-3")))...))
		aTrak := mp4Box("trak", aMdia)

		moov := mp4LargeBox("moov", append(aTrak, vTrak...))

		var file bytes.Buffer
		file.Write(buildSynthFtypBox())
		file.Write(mp4LargeBox("mdat", make([]byte, 600*1024)))
		file.Write(moov)

		src := newCountingRangeReader(file.Bytes())
		got, err := ProbeContainerHeader(ctx, src, "tail_moov.mp4")
		if err != nil {
			t.Fatalf("ProbeContainerHeader tail moov: %v", err)
		}
		if got.Width != 1920 || got.Height != 1080 || got.VideoCodec != "av1" || got.AudioCodec != "eac3" || !got.HasHDR || got.HasDoVi {
			t.Fatalf("unexpected tail-moov MP4 result: %+v", got)
		}
		if len(src.readOffsets) != 2 {
			t.Fatalf("expected direct jump across 64-bit mdat in 2 Range reads, got %d (offsets=%v)", len(src.readOffsets), src.readOffsets)
		}
	})

	t.Run("unbounded_size0_mdat_uses_tail_search_fallback_and_dvh1_tkhd_v1_fallback", func(t *testing.T) {
		// Build mdat with size32 == 0 (broken muxer header) followed by moov near EOF,
		// and VisualSampleEntry width/height = 0 so tkhd v1 16.16 fixed-point fallback is tested!
		stsd := buildSynthVisualStsd("dvh1", 0, 0)
		mdia := mp4Box("mdia", append(buildSynthHdlrBox("vide"), mp4Box("minf", mp4Box("stbl", stsd))...))
		trak := mp4Box("trak", append(buildSynthTkhdBox(1, 3840, 2160), mdia...))
		moov := mp4Box("moov", append(mp4Box("mvhd", make([]byte, 96)), trak...))

		var file bytes.Buffer
		file.Write(buildSynthFtypBox())
		// Unbounded mdat header (size32 == 0) + 400 KiB media bytes + tail moov
		unboundedMdatHdr := []byte{0, 0, 0, 0, 'm', 'd', 'a', 't'}
		file.Write(unboundedMdatHdr)
		file.Write(make([]byte, 400*1024))
		file.Write(moov)

		src := newCountingRangeReader(file.Bytes())
		got, err := ProbeContainerHeader(ctx, src, "unbounded_mdat.mov")
		if err != nil {
			t.Fatalf("ProbeContainerHeader tail fallback: %v", err)
		}
		if got.Width != 3840 || got.Height != 2160 || got.VideoCodec != "hevc" || !got.HasDoVi || !got.HasHDR {
			t.Fatalf("unexpected dvh1 + tkhd v1 fallback result: %+v", got)
		}
	})

	t.Run("oversized_2mb_moov_skips_giant_sample_tables_cleanly", func(t *testing.T) {
		// Audio trak has a 900 KiB stsz table; video trak follows with a 900 KiB stsz table
		// placed BEFORE stsd inside stbl! Windowed stepping must skip both 900 KiB tables cleanly.
		giantStsz := mp4Box("stsz", make([]byte, 900*1024))

		aStbl := mp4Box("stbl", append(giantStsz, buildSynthAudioStsd("mp4a")...))
		aTrak := mp4Box("trak", mp4Box("mdia", append(buildSynthHdlrBox("soun"), mp4Box("minf", aStbl)...)))

		vStbl := mp4Box("stbl", append(giantStsz, buildSynthVisualStsd("avc1", 1920, 1080)...))
		vTrak := mp4Box("trak", append(buildSynthTkhdBox(0, 1920, 1080), mp4Box("mdia", append(buildSynthHdlrBox("vide"), mp4Box("minf", vStbl)...))...))

		moov := mp4Box("moov", append(aTrak, vTrak...))

		var file bytes.Buffer
		file.Write(buildSynthFtypBox())
		file.Write(moov)

		src := newCountingRangeReader(file.Bytes())
		got, err := ProbeContainerHeader(ctx, src, "long_movie.mp4")
		if err != nil {
			t.Fatalf("ProbeContainerHeader oversized moov: %v", err)
		}
		if got.Width != 1920 || got.Height != 1080 || got.VideoCodec != "h264" || got.AudioCodec != "aac" {
			t.Fatalf("unexpected oversized moov result: %+v", got)
		}
		if len(src.readOffsets) > 4 {
			t.Fatalf("expected oversized 2MB moov to step over stsz tables in <=4 reads, got %d", len(src.readOffsets))
		}
	})

	t.Run("corrupted_and_truncated_mp4_never_panics", func(t *testing.T) {
		corruptSamples := [][]byte{
			{},
			{'f', 't', 'y', 'p'},
			{0, 0, 0, 3, 'f', 't', 'y', 'p', 0, 0},                                                  // invalid boxSize < 8
			{0, 0, 0, 1, 'm', 'o', 'o', 'v', 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFE, 0, 0}, // > MaxInt64 overflow guard
			append(buildSynthFtypBox(), []byte{0, 0, 0, 24, 'm', 'o', 'o', 'v', 0, 0, 0, 4, 't', 'r', 'a', 'k'}...),
			[]byte("NOT_A_MEDIA_CONTAINER_FILE_AT_ALL_1234567890"),
		}
		for i, sample := range corruptSamples {
			_, err := ProbeContainerHeader(ctx, newCountingRangeReader(sample), "corrupt.mp4")
			if err == nil {
				t.Fatalf("sample %d: expected clean error on corrupt MP4", i)
			}
			if !errors.Is(err, ErrUnsupportedContainer) && !errors.Is(err, ErrNoVideoTrackFound) {
				t.Fatalf("sample %d: unexpected error type: %v", i, err)
			}
		}
	})

	t.Run("multi_subtitle_oversized_5mb_moov_short_circuits_and_preserves_video_on_budget_cap", func(t *testing.T) {
		vStsd := buildSynthVisualStsd("hvc1", 3840, 2160)
		vTrak := mp4Box("trak", append(buildSynthTkhdBox(0, 3840, 2160), mp4Box("mdia", append(buildSynthHdlrBox("vide"), mp4Box("minf", mp4Box("stbl", vStsd))...))...))
		aTrak := mp4Box("trak", mp4Box("mdia", append(buildSynthHdlrBox("soun"), mp4Box("minf", mp4Box("stbl", buildSynthAudioStsd("ec-3")))...)))

		// Build 25 subtitle tracks each carrying a 220 KiB stsz box (> 5.5 MiB total moov across >20 windows).
		subStsz := mp4Box("stsz", make([]byte, 220*1024))
		subTrak := mp4Box("trak", mp4Box("mdia", append(buildSynthHdlrBox("sbtl"), mp4Box("minf", mp4Box("stbl", subStsz))...)))

		var moovBody bytes.Buffer
		moovBody.Write(mp4Box("mvhd", make([]byte, 100)))
		moovBody.Write(vTrak)
		moovBody.Write(aTrak)
		for i := 0; i < 25; i++ {
			moovBody.Write(subTrak)
		}

		var file bytes.Buffer
		file.Write(buildSynthFtypBox())
		file.Write(mp4Box("moov", moovBody.Bytes()))
		file.Write(mp4Box("mdat", make([]byte, 1024)))

		src := newCountingRangeReader(file.Bytes())
		got, err := ProbeContainerHeader(ctx, src, "multi_sub_webdl.mp4")
		if err != nil {
			t.Fatalf("ProbeContainerHeader multi-subtitle moov: %v", err)
		}
		if got.Width != 3840 || got.Height != 2160 || got.VideoCodec != "hevc" || got.AudioCodec != "eac3" {
			t.Fatalf("unexpected multi-subtitle MP4 result: %+v", got)
		}
		if len(src.readOffsets) > 4 {
			t.Fatalf("expected <=4 Range reads for multi-subtitle 5.5 MiB moov, got %d", len(src.readOffsets))
		}

		// Video-only (no audio track) + 25 huge subtitle tracks hits mp4MaxRangeReads:
		// must STILL return bestVideo cleanly instead of failing with ErrNoVideoTrackFound.
		var silentMoovBody bytes.Buffer
		silentMoovBody.Write(mp4Box("mvhd", make([]byte, 100)))
		silentMoovBody.Write(vTrak)
		for i := 0; i < 25; i++ {
			silentMoovBody.Write(subTrak)
		}
		var silentFile bytes.Buffer
		silentFile.Write(buildSynthFtypBox())
		silentFile.Write(mp4Box("moov", silentMoovBody.Bytes()))

		gotSilent, err := ProbeContainerHeader(ctx, newCountingRangeReader(silentFile.Bytes()), "silent_multi_sub.mp4")
		if err != nil {
			t.Fatalf("ProbeContainerHeader silent multi-subtitle moov: %v", err)
		}
		if gotSilent.Width != 3840 || gotSilent.Height != 2160 || gotSilent.VideoCodec != "hevc" {
			t.Fatalf("unexpected silent multi-subtitle MP4 result: %+v", gotSilent)
		}
	})

	t.Run("quicktime_0xa9_metadata_atoms_in_moov_and_visual_sample_entry", func(t *testing.T) {
		qtTooAtom := mp4Box("\xa9too", []byte("Lavf60.16.100"))
		qtXyzAtom := mp4Box("\xa9xyz", []byte("+35.6895+139.6917/"))
		qtNamAtom := mp4Box("\xa9nam", []byte("QuickTimeHDR"))

		// Insert ©nam BEFORE colr inside VisualSampleEntry, and ©xyz / ©too BEFORE trak inside moov!
		stsd := buildSynthVisualStsd("hvc1", 3840, 2160, qtNamAtom, buildSynthNclxColrBox(16))
		mdia := mp4Box("mdia", append(buildSynthHdlrBox("vide"), mp4Box("minf", mp4Box("stbl", stsd))...))
		trak := mp4Box("trak", append(buildSynthTkhdBox(0, 3840, 2160), mdia...))

		var moovBody bytes.Buffer
		moovBody.Write(mp4Box("mvhd", make([]byte, 100)))
		moovBody.Write(qtXyzAtom)
		moovBody.Write(qtTooAtom)
		moovBody.Write(trak)

		var file bytes.Buffer
		file.Write(buildSynthFtypBox())
		file.Write(mp4Box("moov", moovBody.Bytes()))

		got, err := ProbeContainerHeader(ctx, newCountingRangeReader(file.Bytes()), "apple_qt.mov")
		if err != nil {
			t.Fatalf("ProbeContainerHeader QuickTime 0xA9 atoms: %v", err)
		}
		if got.Width != 3840 || got.Height != 2160 || got.VideoCodec != "hevc" || !got.HasHDR {
			t.Fatalf("expected 3840x2160 hevc HDR despite 0xA9 atoms, got %+v", got)
		}
	})
}
