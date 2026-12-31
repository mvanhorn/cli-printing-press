package appsniff

import (
	"encoding/binary"
	"unicode/utf16"
)

// hermesMagic is the 8-byte little-endian Hermes HBC bytecode header magic.
const hermesMagic uint64 = 0x1f1903c103bc1fc6

// IsHermesBytecode returns true if data starts with the Hermes HBC magic header.
func IsHermesBytecode(data []byte) bool {
	return len(data) >= 64 && binary.LittleEndian.Uint64(data[0:8]) == hermesMagic
}

const (
	hermesHeaderSize          = 128
	hermesSmallFuncHeaderSize = 16
	// Versions whose header, section order, and string table entries match the
	// layout parsed below.
	hermesMinTableVersion = 76
	hermesMaxTableVersion = 96
	// Small string table entries with this length point into the overflow table.
	hermesOverflowLength = 0xff

	minHermesStringLength    = 4
	maxHermesStringLength    = 300
	maxHermesTotalStringSize = 32 * 1024 * 1024
)

// ExtractHermesStrings extracts strings from a React Native Hermes HBC bundle.
// It reads the HBC string table, which holds the only string boundaries (string
// storage packs strings together with no separator). Unsupported versions and
// inconsistent tables fall back to a bounded printable-run scan.
func ExtractHermesStrings(data []byte) []string {
	if !IsHermesBytecode(data) {
		return nil
	}
	if out, ok := parseHermesStringTable(data); ok {
		return out
	}

	seen := make(map[string]bool)
	var out []string
	add := func(s string) {
		if len(s) < minHermesStringLength || len(s) > maxHermesStringLength || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	for _, s := range extractPrintableStrings(data, 5, 256, 200000) {
		add(s)
	}
	if len(data) < 64*1024*1024 {
		for _, s := range extractUTF16HTTPStrings(data, 5000) {
			add(s)
		}
	}
	return out
}

// parseHermesStringTable decodes every string of a supported HBC file. It
// returns false when the version is unsupported or any section or entry falls
// outside the file, so a misread layout never yields partial garbage.
//
// Header fields (little-endian uint32):
//
//	8 version, 40 functionCount, 44 stringKindCount, 48 identifierCount,
//	52 stringCount, 56 overflowStringCount, 60 stringStorageSize
//
// Sections after the 128-byte header: function headers, string kinds,
// identifier hashes, small string table, overflow string table, string storage.
func parseHermesStringTable(data []byte) ([]string, bool) {
	if len(data) < hermesHeaderSize {
		return nil, false
	}
	u32 := func(off int64) int64 { return int64(binary.LittleEndian.Uint32(data[off:])) }
	if v := u32(8); v < hermesMinTableVersion || v > hermesMaxTableVersion {
		return nil, false
	}
	stringCount, overflowCount, storageSize := u32(52), u32(56), u32(60)
	smallOff := hermesHeaderSize + u32(40)*hermesSmallFuncHeaderSize + u32(44)*4 + u32(48)*4
	overflowOff := smallOff + stringCount*4
	storageOff := overflowOff + overflowCount*8
	if stringCount == 0 || storageOff+storageSize > int64(len(data)) {
		return nil, false
	}
	storage := data[storageOff : storageOff+storageSize]

	seen := make(map[string]bool)
	var out []string
	total := 0
	for i := range stringCount {
		// Bit 0 is isUTF16, bits 1-23 the offset, bits 24-31 the length.
		entry := u32(smallOff + i*4)
		isUTF16 := entry&1 != 0
		offset, length := (entry>>1)&0x7fffff, entry>>24
		if length == hermesOverflowLength {
			if offset >= overflowCount {
				return nil, false
			}
			offset, length = u32(overflowOff+offset*8), u32(overflowOff+offset*8+4)
		}
		size := length
		if isUTF16 {
			size *= 2
		}
		if offset+size > storageSize {
			return nil, false
		}
		if length < minHermesStringLength || length > maxHermesStringLength || total >= maxHermesTotalStringSize {
			continue
		}
		raw := storage[offset : offset+size]
		s := string(raw)
		if isUTF16 {
			units := make([]uint16, length)
			for u := range units {
				units[u] = binary.LittleEndian.Uint16(raw[u*2:])
			}
			s = string(utf16.Decode(units))
		}
		if !seen[s] {
			seen[s] = true
			total += len(s)
			out = append(out, s)
		}
	}
	return out, true
}

func extractPrintableStrings(data []byte, minLen, maxLen, maxCount int) []string {
	var out []string
	start := -1
	for i, b := range data {
		if b >= 0x20 && b <= 0x7e {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			n := i - start
			if n >= minLen && n <= maxLen {
				out = append(out, string(data[start:i]))
				if len(out) >= maxCount {
					return out
				}
			}
			start = -1
		}
	}
	if start >= 0 {
		n := len(data) - start
		if n >= minLen && n <= maxLen && len(out) < maxCount {
			out = append(out, string(data[start:]))
		}
	}
	return out
}

func extractUTF16HTTPStrings(data []byte, maxCount int) []string {
	// Match UTF-16LE "https://" prefix: 'h' 0 't' 0 't' 0 'p' 0 's' 0 ':' 0 '/' 0 '/' 0
	needle := []byte{'h', 0, 't', 0, 't', 0, 'p', 0, 's', 0, ':', 0, '/', 0, '/', 0}
	var out []string
	pos := 0
	for len(out) < maxCount && pos < len(data) {
		idx := indexBytesFrom(data, needle, pos)
		if idx < 0 {
			break
		}
		var u16 []uint16
		end := idx
		for end+1 < len(data) && len(u16) < 256 {
			c := binary.LittleEndian.Uint16(data[end : end+2])
			if c < 0x20 || c > 0x7e {
				break
			}
			u16 = append(u16, c)
			end += 2
		}
		if len(u16) >= 12 {
			out = append(out, string(utf16.Decode(u16)))
		}
		pos = end + 2
	}
	return out
}

func indexBytesFrom(haystack, needle []byte, from int) int {
	if from >= len(haystack) {
		return -1
	}
	for i := from; i+len(needle) <= len(haystack); i++ {
		match := true
		for j := range needle {
			if haystack[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}
