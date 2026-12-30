package coverstudio

import (
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

type loadedFont struct {
	Record FontRecord
	Parsed *opentype.Font
}

// FontManager discovers system fonts (Alpine / Linux / macOS) and user-uploaded
// fonts, parses TTF/OTF/TTC via pure-Go opentype, and renders CJK+Latin text
// cleanly without tofu boxes.
type FontManager struct {
	mu                sync.RWMutex
	userDir           string
	disableSystemScan bool
	systemFonts       []*loadedFont
	userFonts         map[string]*loadedFont
	cjkSans           *loadedFont
	cjkSerif          *loadedFont
	latinSans         *loadedFont
	latinBold         *loadedFont
	latinSerif        *loadedFont
	presetFonts       map[string]*loadedFont
}

// NewFontManager creates a FontManager and performs initial system + custom font discovery.
func NewFontManager(userDir string) *FontManager {
	fm := &FontManager{
		userDir:   strings.TrimSpace(userDir),
		userFonts: make(map[string]*loadedFont),
	}
	fm.Discover()
	return fm
}

// newFontManagerWithoutSystemFonts constructs a FontManager that skips OS system
// font directories and only scans userDir (used for deterministic no-system-CJK tests).
func newFontManagerWithoutSystemFonts(userDir string) *FontManager {
	fm := &FontManager{
		userDir:           strings.TrimSpace(userDir),
		disableSystemScan: true,
		userFonts:         make(map[string]*loadedFont),
	}
	fm.Discover()
	return fm
}

// ValidateFontBytes checks SFNT/TTC magic bytes and parses the font via pure Go opentype.
func ValidateFontBytes(data []byte) (format string, hasCJK bool, parsed *opentype.Font, err error) {
	if len(data) < 12 {
		return "", false, nil, fmt.Errorf("%w: font file too small", ErrUnsupportedMedia)
	}
	if len(data) > MaxFontUploadBytes {
		return "", false, nil, ErrPayloadTooLarge
	}
	head := string(data[:4])
	switch {
	case data[0] == 0x00 && data[1] == 0x01 && data[2] == 0x00 && data[3] == 0x00, head == "true":
		format = "ttf"
		parsed, err = parseSFNTWithAlignmentFallback(data)
	case head == "OTTO":
		format = "otf"
		parsed, err = parseSFNTWithAlignmentFallback(data)
	case head == "ttcf":
		format = "ttc"
		parsed, err = parseBestFromCollection(data)
	default:
		return "", false, nil, fmt.Errorf("%w: invalid SFNT/TTC font header", ErrUnsupportedMedia)
	}
	if err != nil || parsed == nil {
		return "", false, nil, fmt.Errorf("%w: parse font failed: %v", ErrUnsupportedMedia, err)
	}
	return format, fontHasCJK(parsed), parsed, nil
}

func parseSFNTWithAlignmentFallback(data []byte) (*opentype.Font, error) {
	f, err := opentype.Parse(data)
	if err == nil && f != nil {
		return f, nil
	}
	repacked, ok := repackSFNTAtOffset(data, 0)
	if !ok {
		return nil, err
	}
	f2, err2 := opentype.Parse(repacked)
	if err2 == nil && f2 != nil {
		return f2, nil
	}
	return nil, err
}

func parseBestFromCollection(data []byte) (*opentype.Font, error) {
	col, err := opentype.ParseCollection(data)
	var first *opentype.Font
	hadParseErr := err != nil || col == nil
	if err == nil && col != nil {
		n := col.NumFonts()
		for i := 0; i < n; i++ {
			f, fErr := col.Font(i)
			if fErr != nil || f == nil {
				hadParseErr = true
				continue
			}
			if first == nil {
				first = f
			}
			if fontHasCJK(f) {
				return f, nil
			}
		}
	}
	// Fallback: some real-world TrueType Collections (notably Alpine's
	// font-wqy-zenhei / wqy-zenhei.ttc) store table offsets that are not
	// 4-byte aligned, which golang.org/x/image/font/sfnt rejects with
	// "sfnt: invalid table offset". Repacking each subfont into a clean
	// 4-byte-aligned standalone SFNT buffer allows pure-Go opentype.Parse
	// to load full CJK outlines cleanly with zero CGO.
	if hadParseErr || first == nil {
		if offsets := readTTCSubfontOffsets(data); len(offsets) > 0 {
			for _, off := range offsets {
				repacked, ok := repackSFNTAtOffset(data, off)
				if !ok {
					continue
				}
				f, fErr := opentype.Parse(repacked)
				if fErr != nil || f == nil {
					continue
				}
				if first == nil {
					first = f
				}
				if fontHasCJK(f) {
					return f, nil
				}
			}
		}
	}
	if first == nil {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("no valid subfont in collection")
	}
	return first, nil
}

const maxTTCRepackOffsets = 32

func readTTCSubfontOffsets(data []byte) []int {
	if len(data) < 16 || string(data[:4]) != "ttcf" {
		return nil
	}
	n := int(binary.BigEndian.Uint32(data[8:12]))
	if n <= 0 || n > 128 {
		return nil
	}
	if 12+n*4 > len(data) {
		return nil
	}
	offsets := make([]int, 0, min(n, maxTTCRepackOffsets))
	seen := make(map[int]bool, n)
	for i := 0; i < n && len(offsets) < maxTTCRepackOffsets; i++ {
		off := int(binary.BigEndian.Uint32(data[12+i*4 : 16+i*4]))
		if off >= 12 && off+12 <= len(data) && !seen[off] {
			seen[off] = true
			offsets = append(offsets, off)
		}
	}
	return offsets
}

// repackSFNTAtOffset extracts a single SFNT font starting at baseOffset in data
// (either offset 0 for standalone TTF/OTF or a subfont offset inside a TTC) and
// re-emits it with every table copied to a strict 4-byte aligned offset.
func repackSFNTAtOffset(data []byte, baseOffset int) ([]byte, bool) {
	if baseOffset < 0 || baseOffset+12 > len(data) {
		return nil, false
	}
	sfntVer := data[baseOffset : baseOffset+4]
	head := string(sfntVer)
	validVer := (sfntVer[0] == 0x00 && sfntVer[1] == 0x01 && sfntVer[2] == 0x00 && sfntVer[3] == 0x00) ||
		head == "true" || head == "OTTO"
	if !validVer {
		return nil, false
	}
	numTables := int(binary.BigEndian.Uint16(data[baseOffset+4 : baseOffset+6]))
	if numTables <= 0 || numTables > 256 {
		return nil, false
	}
	dirEnd := baseOffset + 12 + numTables*16
	if dirEnd > len(data) {
		return nil, false
	}

	type tblRec struct {
		tag      [4]byte
		checksum uint32
		srcOff   int
		length   int
	}
	tables := make([]tblRec, 0, numTables)
	seenTags := make(map[[4]byte]bool, numTables)
	maxAllowed := min(len(data)+numTables*4, 64<<20)
	totalPayload := 0
	for i := 0; i < numTables; i++ {
		recOff := baseOffset + 12 + i*16
		var tag [4]byte
		copy(tag[:], data[recOff:recOff+4])
		if seenTags[tag] {
			return nil, false
		}
		seenTags[tag] = true
		csum := binary.BigEndian.Uint32(data[recOff+4 : recOff+8])
		tOff := int(binary.BigEndian.Uint32(data[recOff+8 : recOff+12]))
		tLen := int(binary.BigEndian.Uint32(data[recOff+12 : recOff+16]))
		if tLen <= 0 || tOff < 0 || tOff > len(data) || tLen > len(data)-tOff {
			return nil, false
		}
		padded := (tLen + 3) &^ 3
		if padded < tLen || padded > maxAllowed-totalPayload {
			return nil, false
		}
		totalPayload += padded
		tables = append(tables, tblRec{
			tag:      tag,
			checksum: csum,
			srcOff:   tOff,
			length:   tLen,
		})
	}
	if len(tables) == 0 || totalPayload <= 0 || totalPayload > maxAllowed {
		return nil, false
	}

	sort.Slice(tables, func(i, j int) bool {
		return string(tables[i].tag[:]) < string(tables[j].tag[:])
	})

	n := len(tables)
	entrySelector := uint16(0)
	maxPow2 := 1
	for maxPow2*2 <= n {
		maxPow2 *= 2
		entrySelector++
	}
	searchRange := uint16(maxPow2 * 16)
	rangeShift := uint16(n*16) - searchRange

	headerSize := 12 + n*16
	out := make([]byte, headerSize+totalPayload)
	copy(out[0:4], sfntVer)
	binary.BigEndian.PutUint16(out[4:6], uint16(n))
	binary.BigEndian.PutUint16(out[6:8], searchRange)
	binary.BigEndian.PutUint16(out[8:10], entrySelector)
	binary.BigEndian.PutUint16(out[10:12], rangeShift)

	cursor := headerSize
	for i, tbl := range tables {
		recOff := 12 + i*16
		copy(out[recOff:recOff+4], tbl.tag[:])
		binary.BigEndian.PutUint32(out[recOff+4:recOff+8], tbl.checksum)
		binary.BigEndian.PutUint32(out[recOff+8:recOff+12], uint32(cursor))
		binary.BigEndian.PutUint32(out[recOff+12:recOff+16], uint32(tbl.length))
		copy(out[cursor:cursor+tbl.length], data[tbl.srcOff:tbl.srcOff+tbl.length])
		cursor += (tbl.length + 3) &^ 3
	}
	return out, true
}

func fontHasCJK(f *opentype.Font) bool {
	if f == nil {
		return false
	}
	var buf sfnt.Buffer
	probes := []rune{'影', '剧', '中', '文', '封', '面'}
	hits := 0
	for _, r := range probes {
		idx, err := f.GlyphIndex(&buf, r)
		if err == nil && idx != 0 {
			hits++
		}
	}
	return hits >= 4
}

func fontHasRune(f *opentype.Font, r rune) bool {
	if f == nil {
		return false
	}
	var buf sfnt.Buffer
	idx, err := f.GlyphIndex(&buf, r)
	return err == nil && idx != 0
}

var (
	systemFontsCacheOnce sync.Once
	systemFontsCached    []*loadedFont
)

// Discover scans standard Alpine/Debian/Ubuntu/macOS directories and user font storage.
func (fm *FontManager) Discover() {
	candidates := []string{
		// Alpine 3.21 & Linux CJK + DejaVu fonts
		"/usr/share/fonts/wqy-zenhei/wqy-zenhei.ttc",
		"/usr/share/fonts/noto/NotoSansCJK-Bold.ttc",
		"/usr/share/fonts/noto/NotoSansCJK-Regular.ttc",
		"/usr/share/fonts/noto/NotoSerifCJK-Bold.ttc",
		"/usr/share/fonts/noto/NotoSerifCJK-Regular.ttc",
		"/usr/share/fonts/noto-cjk/NotoSansCJK-Bold.ttc",
		"/usr/share/fonts/noto-cjk/NotoSansCJK-Regular.ttc",
		"/usr/share/fonts/opentype/noto/NotoSansCJK-Bold.ttc",
		"/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc",
		"/usr/share/fonts/opentype/noto/NotoSerifCJK-Regular.ttc",
		"/usr/share/fonts/truetype/noto/NotoSansCJK-Regular.ttc",
		"/usr/share/fonts/truetype/wqy/wqy-zenhei.ttc",
		"/usr/share/fonts/truetype/wqy/wqy-microhei.ttc",
		"/usr/share/fonts/dejavu/DejaVuSans-Bold.ttf",
		"/usr/share/fonts/dejavu/DejaVuSans.ttf",
		"/usr/share/fonts/dejavu/DejaVuSerif-Bold.ttf",
		"/usr/share/fonts/dejavu/DejaVuSerif.ttf",
		"/usr/share/fonts/truetype/dejavu/DejaVuSans-Bold.ttf",
		"/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf",
		"/usr/share/fonts/truetype/dejavu/DejaVuSerif-Bold.ttf",
		"/usr/share/fonts/truetype/dejavu/DejaVuSerif.ttf",
		// macOS CJK & Latin fonts
		"/System/Library/Fonts/PingFang.ttc",
		"/System/Library/Fonts/STHeiti Medium.ttc",
		"/System/Library/Fonts/STHeiti Light.ttc",
		"/System/Library/Fonts/Hiragino Sans GB.ttc",
		"/System/Library/Fonts/Supplemental/Songti.ttc",
		"/System/Library/Fonts/Supplemental/Arial Unicode.ttf",
		"/System/Library/Fonts/Avenir Next.ttc",
		"/System/Library/Fonts/Supplemental/Arial Bold.ttf",
		"/System/Library/Fonts/Supplemental/Arial.ttf",
		"/System/Library/Fonts/Supplemental/Georgia Bold.ttf",
	}

	seen := make(map[string]bool)
	var discovered []*loadedFont
	var foundSystemCJK bool

	loadFontFile := func(p, source, idPrefix string) *loadedFont {
		p = filepath.Clean(p)
		if seen[p] {
			return nil
		}
		seen[p] = true
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() || fi.Size() <= 0 || fi.Size() > 48<<20 {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(p))
		var parsed *opentype.Font
		var format string
		switch ext {
		case ".ttf":
			format = "ttf"
			parsed, err = parseSFNTWithAlignmentFallback(raw)
		case ".otf":
			format = "otf"
			parsed, err = parseSFNTWithAlignmentFallback(raw)
		case ".ttc", ".otc":
			format = "ttc"
			parsed, err = parseBestFromCollection(raw)
		default:
			return nil
		}
		if err != nil || parsed == nil {
			return nil
		}
		base := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
		hasCJK := fontHasCJK(parsed)
		return &loadedFont{
			Record: FontRecord{
				ID:        idPrefix + strings.ToLower(strings.ReplaceAll(base, " ", "_")),
				Name:      base,
				Family:    base,
				Source:    source,
				Format:    format,
				HasCJK:    hasCJK,
				SizeBytes: fi.Size(),
				Path:      p,
			},
			Parsed: parsed,
		}
	}

	tryLoadSystem := func(p string) {
		if lf := loadFontFile(p, "system", "sys:"); lf != nil {
			discovered = append(discovered, lf)
			if lf.Record.HasCJK {
				foundSystemCJK = true
			}
		}
	}

	if !fm.disableSystemScan {
		systemFontsCacheOnce.Do(func() {
			for _, c := range candidates {
				tryLoadSystem(c)
			}
			// Additional bounded recursive scan of Debian/Ubuntu/Alpine font roots when
			// CJK coverage or minimum font set has not yet been discovered.
			if !foundSystemCJK || len(discovered) < 4 {
				for _, root := range []string{"/usr/share/fonts/opentype", "/usr/share/fonts/truetype", "/usr/share/fonts"} {
					if foundSystemCJK && len(discovered) >= 8 {
						break
					}
					_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
						if err != nil || d.IsDir() {
							return nil
						}
						ext := strings.ToLower(filepath.Ext(path))
						if ext == ".ttf" || ext == ".otf" || ext == ".ttc" || ext == ".otc" {
							tryLoadSystem(path)
							if (foundSystemCJK && len(discovered) >= 16) || len(discovered) >= 32 {
								return fs.SkipAll
							}
						}
						return nil
					})
				}
			}
			systemFontsCached = discovered
		})
		discovered = append([]*loadedFont(nil), systemFontsCached...)
	}

	var dirUserFonts []*loadedFont
	if fm.userDir != "" {
		entries, err := os.ReadDir(fm.userDir)
		if err == nil {
			for _, entry := range entries {
				if entry.IsDir() {
					continue
				}
				ext := strings.ToLower(filepath.Ext(entry.Name()))
				if ext != ".ttf" && ext != ".otf" && ext != ".ttc" && ext != ".otc" {
					continue
				}
				if lf := loadFontFile(filepath.Join(fm.userDir, entry.Name()), "upload", "user:"); lf != nil {
					dirUserFonts = append(dirUserFonts, lf)
				}
			}
		}
	}

	fm.mu.Lock()
	defer fm.mu.Unlock()
	fm.systemFonts = discovered
	for _, lf := range dirUserFonts {
		if _, exists := fm.userFonts[lf.Record.ID]; exists {
			continue
		}
		baseName := filepath.Base(lf.Record.Path)
		dup := false
		for _, existing := range fm.userFonts {
			if existing != nil && (strings.TrimSpace(existing.Record.Filename) == baseName || (existing.Record.Path != "" && filepath.Base(existing.Record.Path) == baseName)) {
				dup = true
				break
			}
		}
		if !dup {
			fm.userFonts[lf.Record.ID] = lf
		}
	}
	fm.rebuildFallbackChainLocked()
}

func (fm *FontManager) rebuildFallbackChainLocked() {
	fm.cjkSans = nil
	fm.cjkSerif = nil
	fm.latinSans = nil
	fm.latinBold = nil
	fm.latinSerif = nil
	fm.presetFonts = make(map[string]*loadedFont)

	normalizeFontStem := func(name string) string {
		s := strings.ToLower(strings.TrimSpace(name))
		s = strings.TrimSuffix(s, filepath.Ext(s))
		s = strings.ReplaceAll(s, " ", "")
		s = strings.ReplaceAll(s, "_", "")
		s = strings.ReplaceAll(s, "-", "")
		return s
	}

	knownStems := []string{
		"glowbold", "glowheavy", "glowcond", "serifblack", "notoblack", "chaohei",
		"smiley", "notolight", "notosanscjkscregular", "pangmen",
		"intersemi", "interbold", "interblack", "dmserif",
		"poppinsxb", "poppinssemi", "kronaone",
		"anton", "michroma", "caveatbrush", "emblemaone", "melete", "josefinsans", "lilitaone",
	}

	consider := func(lf *loadedFont) {
		if lf == nil || lf.Parsed == nil {
			return
		}
		lname := strings.ToLower(lf.Record.Name)
		stem := normalizeFontStem(lf.Record.Name)
		for _, k := range knownStems {
			if stem == k || strings.Contains(stem, k) {
				if _, exists := fm.presetFonts[k]; !exists {
					fm.presetFonts[k] = lf
				}
			}
		}
		if lf.Record.HasCJK {
			if strings.Contains(lname, "song") || strings.Contains(lname, "serif") || strings.Contains(lname, "kai") {
				if fm.cjkSerif == nil {
					fm.cjkSerif = lf
				}
			} else if fm.cjkSans == nil {
				fm.cjkSans = lf
			}
		} else {
			if strings.Contains(lname, "serif") || strings.Contains(lname, "georgia") {
				if fm.latinSerif == nil {
					fm.latinSerif = lf
				}
			} else if strings.Contains(lname, "bold") {
				if fm.latinBold == nil {
					fm.latinBold = lf
				}
			} else if fm.latinSans == nil {
				fm.latinSans = lf
			}
		}
	}

	for _, lf := range fm.systemFonts {
		consider(lf)
	}
	// Promote uploaded/custom fonts into fallback slots (deterministic order)
	// whenever the host OS lacks system CJK or Latin fonts.
	if len(fm.userFonts) > 0 {
		ids := make([]string, 0, len(fm.userFonts))
		for id := range fm.userFonts {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			consider(fm.userFonts[id])
		}
	}

	if fm.cjkSans == nil {
		fm.cjkSans = fm.cjkSerif
	}
	if fm.cjkSerif == nil {
		fm.cjkSerif = fm.cjkSans
	}
	if fm.latinBold == nil {
		fm.latinBold = fm.latinSans
	}
	if fm.latinSans == nil {
		fm.latinSans = fm.cjkSans
	}
	if fm.latinSerif == nil {
		fm.latinSerif = fm.cjkSerif
	}
}

// RegisterUserFont registers a parsed user-uploaded font by ID.
func (fm *FontManager) RegisterUserFont(rec FontRecord, parsed *opentype.Font) {
	if fm == nil || parsed == nil || rec.ID == "" {
		return
	}
	fm.mu.Lock()
	if fname := strings.TrimSpace(rec.Filename); fname != "" {
		for id, uf := range fm.userFonts {
			if strings.HasPrefix(id, "user:") && uf != nil && filepath.Base(uf.Record.Path) == fname {
				delete(fm.userFonts, id)
			}
		}
	}
	fm.userFonts[rec.ID] = &loadedFont{Record: rec, Parsed: parsed}
	fm.rebuildFallbackChainLocked()
	fm.mu.Unlock()
}

// RemoveUserFont removes an uploaded font from the runtime cache.
func (fm *FontManager) RemoveUserFont(id string) {
	fm.RemoveUserFontByFilename(id, "")
}

// RemoveUserFontByFilename removes an uploaded font by ID and purges any
// pre-scanned "user:*" entry matching filename, then rebuilds the fallback chain.
func (fm *FontManager) RemoveUserFontByFilename(id, filename string) {
	if fm == nil {
		return
	}
	fm.mu.Lock()
	fname := strings.TrimSpace(filename)
	if existing, ok := fm.userFonts[id]; ok {
		if fname == "" && existing != nil {
			if existing.Record.Filename != "" {
				fname = strings.TrimSpace(existing.Record.Filename)
			} else if existing.Record.Path != "" {
				fname = filepath.Base(existing.Record.Path)
			}
		}
		delete(fm.userFonts, id)
	}
	if fname != "" {
		for k, uf := range fm.userFonts {
			if uf == nil {
				continue
			}
			if (strings.HasPrefix(k, "user:") && filepath.Base(uf.Record.Path) == fname) || strings.TrimSpace(uf.Record.Filename) == fname {
				delete(fm.userFonts, k)
			}
		}
	}
	fm.rebuildFallbackChainLocked()
	fm.mu.Unlock()
}

const maxLocalRegisteredFonts = 32

// RegisterLocalFontPath safely loads a local font file (.ttf/.otf/.ttc) into memory
// and returns a stable key usable in DrawText/MeasureTextWidth. Returns "" if invalid.
func (fm *FontManager) RegisterLocalFontPath(rawPath string) string {
	if fm == nil {
		return ""
	}
	p := strings.TrimSpace(rawPath)
	if p == "" || strings.HasPrefix(strings.ToLower(p), "http://") || strings.HasPrefix(strings.ToLower(p), "https://") {
		return ""
	}
	if err := validateCustomFontPath(p); err != nil {
		return ""
	}
	clean := filepath.Clean(p)
	ext := strings.ToLower(filepath.Ext(clean))
	key := "local:" + clean
	fm.mu.RLock()
	if _, exists := fm.userFonts[key]; exists {
		fm.mu.RUnlock()
		return key
	}
	localCount := 0
	for k := range fm.userFonts {
		if strings.HasPrefix(k, "local:") {
			localCount++
		}
	}
	fm.mu.RUnlock()
	if localCount >= maxLocalRegisteredFonts {
		return ""
	}
	fi, err := os.Lstat(clean)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || fi.IsDir() || fi.Size() <= 0 || fi.Size() > MaxFontUploadBytes {
		return ""
	}
	raw, err := os.ReadFile(clean)
	if err != nil {
		return ""
	}
	format, hasCJK, parsed, err := ValidateFontBytes(raw)
	if err != nil || parsed == nil {
		return ""
	}
	fm.mu.Lock()
	if _, exists := fm.userFonts[key]; exists {
		fm.mu.Unlock()
		return key
	}
	localCount = 0
	for k := range fm.userFonts {
		if strings.HasPrefix(k, "local:") {
			localCount++
		}
	}
	if localCount >= maxLocalRegisteredFonts {
		fm.mu.Unlock()
		return ""
	}
	fm.userFonts[key] = &loadedFont{
		Record: FontRecord{
			ID:        key,
			Name:      filepath.Base(clean),
			Family:    strings.TrimSuffix(filepath.Base(clean), ext),
			Source:    "local",
			Format:    format,
			HasCJK:    hasCJK,
			SizeBytes: fi.Size(),
			Path:      clean,
		},
		Parsed: parsed,
	}
	fm.mu.Unlock()
	return key
}

// ClearUserFonts removes all user-uploaded fonts from memory and rebuilds the fallback chain.
// System fonts are never modified or deleted.
func (fm *FontManager) ClearUserFonts() {
	if fm == nil {
		return
	}
	fm.mu.Lock()
	clear(fm.userFonts)
	fm.rebuildFallbackChainLocked()
	fm.mu.Unlock()
}

// SystemFonts returns metadata for all discovered system fonts.
func (fm *FontManager) SystemFonts() []FontRecord {
	fm.mu.RLock()
	defer fm.mu.RUnlock()
	out := make([]FontRecord, 0, len(fm.systemFonts))
	for _, lf := range fm.systemFonts {
		out = append(out, lf.Record)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// HasCJKFont reports whether at least one CJK-capable font is available.
func (fm *FontManager) HasCJKFont() bool {
	fm.mu.RLock()
	defer fm.mu.RUnlock()
	if fm.cjkSans != nil || fm.cjkSerif != nil {
		return true
	}
	for _, uf := range fm.userFonts {
		if uf.Record.HasCJK {
			return true
		}
	}
	return false
}

// resolveFontChain returns (primary, cjkFallback, latinFallback, presetSpec).
func (fm *FontManager) resolveFontChain(fontKey string) (*opentype.Font, *opentype.Font, *opentype.Font, FontPresetSpec) {
	fm.mu.RLock()
	defer fm.mu.RUnlock()

	key := strings.TrimSpace(fontKey)
	lkey := strings.ToLower(key)
	preset := LookupFontPreset(key)

	var cjkFB *opentype.Font
	if fm.cjkSans != nil {
		cjkFB = fm.cjkSans.Parsed
	}
	var latinFB *opentype.Font
	if fm.latinSans != nil {
		latinFB = fm.latinSans.Parsed
	}

	if uf, ok := fm.userFonts[key]; ok && uf.Parsed != nil {
		return uf.Parsed, cjkFB, latinFB, preset
	}

	pickPreset := func(keys ...string) *opentype.Font {
		for _, k := range keys {
			if lf, ok := fm.presetFonts[k]; ok && lf != nil && lf.Parsed != nil {
				return lf.Parsed
			}
		}
		return nil
	}

	var primary *opentype.Font
	// Direct match against all 23 MP font keys (glowbold, serifblack, intersemi, CaveatBrush, etc.).
	switch lkey {
	case "glowbold":
		primary = pickPreset("glowbold")
	case "glowheavy":
		primary = pickPreset("glowheavy", "chaohei", "glowbold")
		preset.StyleHint = "bold"
	case "glowcond":
		primary = pickPreset("glowcond", "chaohei")
		preset.StyleHint = "condensed"
	case "serifblack":
		primary = pickPreset("serifblack")
		preset.StyleHint = "serif"
	case "notoblack":
		primary = pickPreset("notoblack", "glowheavy")
		preset.StyleHint = "bold"
	case "notolight":
		primary = pickPreset("notolight", "notosanscjkscregular")
		preset.StyleHint = "wide"
	case "smiley":
		primary = pickPreset("smiley")
		preset.StyleHint = "italic"
	case "pangmen":
		primary = pickPreset("pangmen")
		preset.StyleHint = "brush"
	case "interbold":
		primary = pickPreset("interbold", "intersemi")
		if primary != nil {
			latinFB = primary
		}
		preset.StyleHint = "bold"
	case "interblack":
		primary = pickPreset("interblack", "interbold")
		if primary != nil {
			latinFB = primary
		}
		preset.StyleHint = "bold"
	case "intersemi":
		primary = pickPreset("intersemi", "interbold")
		if primary != nil {
			latinFB = primary
		}
	case "anton":
		primary = pickPreset("anton", "interblack")
		if primary != nil {
			latinFB = primary
		}
		preset.StyleHint = "condensed"
	case "dmserif":
		primary = pickPreset("dmserif")
		if primary != nil {
			latinFB = primary
		}
		preset.StyleHint = "serif"
	case "poppinsxb", "poppinssemi", "kronaone", "michroma", "caveatbrush", "emblemaone", "melete", "josefinsans", "lilitaone":
		primary = pickPreset(lkey)
		if primary != nil {
			latinFB = primary
		}
		if lkey == "michroma" || lkey == "kronaone" || lkey == "melete" {
			preset.StyleHint = "wide"
		} else if lkey == "caveatbrush" || lkey == "emblemaone" || lkey == "lilitaone" {
			preset.StyleHint = "brush"
		} else if lkey == "josefinsans" {
			preset.StyleHint = "ink"
		}
	}

	if primary == nil {
		switch preset.ID {
		case "stream", "auto":
			primary = pickPreset("glowbold")
			if lf := pickPreset("intersemi", "interbold"); lf != nil {
				latinFB = lf
			}
		case "cinema":
			primary = pickPreset("serifblack")
			if lf := pickPreset("dmserif"); lf != nil {
				latinFB = lf
			}
		case "poster":
			primary = pickPreset("glowcond", "chaohei")
			if lf := pickPreset("anton", "interblack"); lf != nil {
				latinFB = lf
			}
		case "heavy":
			primary = pickPreset("glowheavy", "chaohei", "glowcond")
			if lf := pickPreset("interblack", "interbold"); lf != nil {
				latinFB = lf
			}
		case "smiley":
			primary = pickPreset("smiley")
			if lf := pickPreset("intersemi", "interbold"); lf != nil {
				latinFB = lf
			}
		case "wide":
			primary = pickPreset("notolight", "notosanscjkscregular")
			if lf := pickPreset("michroma", "intersemi"); lf != nil {
				latinFB = lf
			}
		case "brush":
			primary = pickPreset("pangmen")
			if lf := pickPreset("caveatbrush", "dmserif"); lf != nil {
				latinFB = lf
			}
		case "ink":
			primary = pickPreset("pangmen")
			if lf := pickPreset("josefinsans", "intersemi"); lf != nil {
				latinFB = lf
			}
		}
	}

	if primary == nil {
		switch preset.StyleHint {
		case "serif", "ink":
			if fm.cjkSerif != nil {
				primary = fm.cjkSerif.Parsed
				cjkFB = fm.cjkSerif.Parsed
			} else if fm.latinSerif != nil {
				primary = fm.latinSerif.Parsed
			}
		case "bold", "condensed", "brush":
			if fm.cjkSans != nil {
				primary = fm.cjkSans.Parsed
			}
			if fm.latinBold != nil {
				latinFB = fm.latinBold.Parsed
			}
		default:
			if fm.cjkSans != nil {
				primary = fm.cjkSans.Parsed
			} else if fm.latinSans != nil {
				primary = fm.latinSans.Parsed
			}
		}
	}
	if primary == nil {
		primary = cjkFB
	}
	if primary == nil {
		primary = latinFB
	}
	return primary, cjkFB, latinFB, preset
}

type textDrawOptions struct {
	FontKey       string
	Size          float64
	Color         color.NRGBA
	Weight        int
	LetterSpacing float64
	ShadowAlpha   float64
	StrokeColor   color.NRGBA
	StrokeWidth   float64
	Align         string // left, center, right
	MaxWidth      float64
}

func (fm *FontManager) openFace(f *opentype.Font, size float64) font.Face {
	if f == nil {
		return basicfont.Face7x13
	}
	if size < 8 {
		size = 8
	}
	face, err := opentype.NewFace(f, &opentype.FaceOptions{
		Size:    size,
		DPI:     72,
		Hinting: font.HintingFull,
	})
	if err != nil {
		return basicfont.Face7x13
	}
	return face
}

// MeasureTextWidth returns the rendered pixel width of text with preset spacing.
func (fm *FontManager) MeasureTextWidth(text string, opts textDrawOptions) float64 {
	if text == "" {
		return 0
	}
	primary, cjkFB, latinFB, preset := fm.resolveFontChain(opts.FontKey)
	size := opts.Size
	if size <= 0 {
		size = 48
	}
	spacing := opts.LetterSpacing
	if spacing == 0 {
		spacing = preset.LetterSpacing
	}
	pFace := fm.openFace(primary, size)
	defer closeIfCloser(pFace)
	var cFace, lFace font.Face
	if cjkFB != nil && cjkFB != primary {
		cFace = fm.openFace(cjkFB, size)
		defer closeIfCloser(cFace)
	}
	if latinFB != nil && latinFB != primary && latinFB != cjkFB {
		lFace = fm.openFace(latinFB, size)
		defer closeIfCloser(lFace)
	}

	var width float64
	runes := []rune(text)
	for i, r := range runes {
		f := pickFaceForRune(r, primary, cjkFB, latinFB, pFace, cFace, lFace)
		adv, ok := f.GlyphAdvance(r)
		if !ok {
			adv = fixed.I(int(size * 0.6))
		}
		width += float64(adv) / 64.0
		if i < len(runes)-1 {
			width += spacing
		}
	}
	return width
}

// DrawText renders rich CJK+Latin text onto dst with auto font fallback, synthetic
// weight thickening, letter spacing, drop shadow, and optional outline stroke.
func (fm *FontManager) DrawText(dst *image.RGBA, text string, x, y float64, opts textDrawOptions) {
	if dst == nil || strings.TrimSpace(text) == "" {
		return
	}
	primary, cjkFB, latinFB, preset := fm.resolveFontChain(opts.FontKey)
	size := opts.Size
	if size <= 0 {
		size = 48
	}
	weight := opts.Weight
	if weight <= 0 {
		weight = preset.Weight
	}
	spacing := opts.LetterSpacing
	if spacing == 0 {
		spacing = preset.LetterSpacing
	}

	// Shrink font slightly if MaxWidth is enforced and text overflows.
	if opts.MaxWidth > 40 {
		w := fm.MeasureTextWidth(text, opts)
		if w > opts.MaxWidth && w > 0 {
			scale := opts.MaxWidth / w
			if scale < 0.45 {
				scale = 0.45
			}
			size *= scale
			spacing *= scale
		}
	}

	pFace := fm.openFace(primary, size)
	defer closeIfCloser(pFace)
	var cFace, lFace font.Face
	if cjkFB != nil && cjkFB != primary {
		cFace = fm.openFace(cjkFB, size)
		defer closeIfCloser(cFace)
	}
	if latinFB != nil && latinFB != primary && latinFB != cjkFB {
		lFace = fm.openFace(latinFB, size)
		defer closeIfCloser(lFace)
	}

	runes := []rune(text)
	totalW := 0.0
	advances := make([]float64, len(runes))
	faces := make([]font.Face, len(runes))
	for i, r := range runes {
		f := pickFaceForRune(r, primary, cjkFB, latinFB, pFace, cFace, lFace)
		faces[i] = f
		adv, ok := f.GlyphAdvance(r)
		if !ok {
			adv = fixed.I(int(size * 0.6))
		}
		advances[i] = float64(adv) / 64.0
		totalW += advances[i]
		if i < len(runes)-1 {
			totalW += spacing
		}
	}

	startX := x
	switch strings.ToLower(strings.TrimSpace(opts.Align)) {
	case "center":
		startX = x - totalW/2
	case "right":
		startX = x - totalW
	}

	renderPass := func(dx, dy float64, col color.NRGBA) {
		if col.A == 0 {
			return
		}
		src := image.NewUniform(col)
		curX := startX + dx
		for i, r := range runes {
			d := &font.Drawer{
				Dst:  dst,
				Src:  src,
				Face: faces[i],
				Dot:  fixed.Point26_6{X: fixed.Int26_6(math.Round(curX * 64)), Y: fixed.Int26_6(math.Round((y + dy) * 64))},
			}
			d.DrawString(string(r))
			curX += advances[i] + spacing
		}
	}

	// 1. Soft multi-offset drop shadow.
	if opts.ShadowAlpha > 0 {
		sAlpha := uint8(clampFloat(opts.ShadowAlpha, 0, 1) * 185)
		sCol := color.NRGBA{R: 0, G: 0, B: 0, A: sAlpha}
		off := math.Max(2, size*0.04)
		renderPass(off, off*1.1, sCol)
		renderPass(off*0.5, off*0.6, color.NRGBA{R: 0, G: 0, B: 0, A: sAlpha / 2})
	}

	// 2. Optional outline stroke.
	if opts.StrokeWidth > 0 && opts.StrokeColor.A > 0 {
		sw := opts.StrokeWidth
		for angle := 0.0; angle < 2*math.Pi; angle += math.Pi / 4 {
			renderPass(math.Cos(angle)*sw, math.Sin(angle)*sw, opts.StrokeColor)
		}
	}

	// 3. Main fill + synthetic faux-bold passes for heavy weights (>= 700).
	renderPass(0, 0, opts.Color)
	if weight >= 700 {
		delta := math.Max(1.0, size*0.015)
		renderPass(delta, 0, opts.Color)
		if weight >= 800 {
			renderPass(0, delta*0.8, opts.Color)
			renderPass(delta, delta*0.8, opts.Color)
		}
		if weight >= 900 {
			renderPass(-delta*0.6, 0, opts.Color)
		}
	}
}

func pickFaceForRune(
	r rune,
	primary, cjkFB, latinFB *opentype.Font,
	pFace, cFace, lFace font.Face,
) font.Face {
	if primary != nil && fontHasRune(primary, r) {
		return pFace
	}
	if cjkFB != nil && cFace != nil && fontHasRune(cjkFB, r) {
		return cFace
	}
	if latinFB != nil && lFace != nil && fontHasRune(latinFB, r) {
		return lFace
	}
	return pFace
}

func closeIfCloser(f font.Face) {
	if f == nil || f == basicfont.Face7x13 {
		return
	}
	_ = f.Close()
}

// DrawTextMask draws white glyphs onto a transparent alpha mask (used by FBZ 404 cutout).
func (fm *FontManager) DrawTextMask(width, height int, text string, x, y float64, opts textDrawOptions) *image.RGBA {
	mask := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(mask, mask.Bounds(), image.Transparent, image.Point{}, draw.Src)
	opts.Color = color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	opts.ShadowAlpha = 0
	fm.DrawText(mask, text, x, y, opts)
	return mask
}
