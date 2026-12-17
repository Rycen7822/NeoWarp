package importexport

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
)

// ErrInvalidPNG indicates the input bytes are not a valid PNG image.
var ErrInvalidPNG = errors.New("bots/importexport: invalid PNG image")

var (
	pngSignature = []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	pngSafeChunk = map[string]bool{
		"IHDR": true,
		"PLTE": true,
		"IDAT": true,
		"IEND": true,
		"tRNS": true,
		"gAMA": true,
		"sRGB": true,
		"pHYs": true,
	}
)

// StripPNGMetadata validates a PNG byte stream (signature, chunk bounds, CRC32,
// IHDR first, IEND last) and strips all ancillary metadata chunks (tEXt, iTXt,
// zTXt, eXIf, tIME, etc.), retaining only critical and safe rendering chunks.
func StripPNGMetadata(raw []byte) ([]byte, error) {
	if len(raw) < len(pngSignature) || !bytes.Equal(raw[:8], pngSignature) {
		return nil, ErrInvalidPNG
	}
	var out bytes.Buffer
	out.Write(pngSignature)

	offset := len(pngSignature)
	firstChunk := true
	sawIDAT := false
	for offset+12 <= len(raw) {
		length := binary.BigEndian.Uint32(raw[offset : offset+4])
		end64 := int64(offset) + 12 + int64(length)
		if end64 > int64(len(raw)) || end64 < int64(offset)+12 {
			return nil, ErrInvalidPNG
		}
		end := int(end64)
		chunkType := string(raw[offset+4 : offset+8])
		if firstChunk {
			if chunkType != "IHDR" || length != 13 {
				return nil, ErrInvalidPNG
			}
			firstChunk = false
		}
		storedCRC := binary.BigEndian.Uint32(raw[end-4 : end])
		calcCRC := crc32.ChecksumIEEE(raw[offset+4 : end-4])
		if storedCRC != calcCRC {
			return nil, ErrInvalidPNG
		}
		if chunkType == "IDAT" {
			sawIDAT = true
		}
		if pngSafeChunk[chunkType] {
			out.Write(raw[offset:end])
		}
		offset = end
		if chunkType == "IEND" {
			if length != 0 || !sawIDAT {
				return nil, ErrInvalidPNG
			}
			return out.Bytes(), nil
		}
	}
	return nil, ErrInvalidPNG
}
