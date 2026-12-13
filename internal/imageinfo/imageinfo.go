package imageinfo

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"strings"
)

// Info contains metadata extracted from an image file.
type Info struct {
	SHA256   string
	MIMEType string
	Width    int
	Height   int
	Size     int64
}

var extToMIME = map[string]string{
	".png":  "image/png",
	".webp": "image/webp",
	".gif":  "image/gif",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
}

var mimeToExt = map[string]string{
	"image/png":  ".png",
	"image/webp": ".webp",
	"image/gif":  ".gif",
	"image/jpeg": ".jpg",
}

// IsSupportedExt reports whether a file extension is a supported sticker/emote image format.
func IsSupportedExt(ext string) bool {
	_, ok := extToMIME[strings.ToLower(ext)]
	return ok
}

// ExpectedMIMEForExt returns the canonical MIME type for a file extension.
func ExpectedMIMEForExt(ext string) (string, bool) {
	m, ok := extToMIME[strings.ToLower(ext)]
	return m, ok
}

// ExtensionForMIME returns the preferred file extension for a MIME type (e.g. ".webp").
func ExtensionForMIME(mime string) string {
	// Strip parameters such as "; charset=..."
	if idx := strings.IndexByte(mime, ';'); idx >= 0 {
		mime = mime[:idx]
	}
	mime = strings.ToLower(strings.TrimSpace(mime))
	if ext, ok := mimeToExt[mime]; ok {
		return ext
	}
	return ".bin"
}

// InspectFile reads an image from disk and extracts its hash, size, MIME type, and dimensions.
func InspectFile(path string) (Info, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Info{}, fmt.Errorf("read image %s: %w", path, err)
	}
	return InspectBytes(data)
}

// InspectBytes inspects raw image bytes and extracts hash, size, MIME type, and dimensions.
func InspectBytes(data []byte) (Info, error) {
	if len(data) == 0 {
		return Info{}, errors.New("image file is empty")
	}

	sum := sha256.Sum256(data)
	hash := "sha256:" + hex.EncodeToString(sum[:])

	// Check WebP first since Go stdlib image.DecodeConfig does not decode WebP.
	if isWebP(data) {
		w, h, err := decodeWebPConfig(data)
		if err != nil {
			return Info{}, err
		}
		return Info{
			SHA256:   hash,
			MIMEType: "image/webp",
			Width:    w,
			Height:   h,
			Size:     int64(len(data)),
		}, nil
	}

	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return Info{}, fmt.Errorf("decode image header: %w", err)
	}

	var mimeType string
	switch format {
	case "png":
		mimeType = "image/png"
	case "gif":
		mimeType = "image/gif"
	case "jpeg":
		mimeType = "image/jpeg"
	default:
		return Info{}, fmt.Errorf("unsupported image format: %s", format)
	}

	if cfg.Width <= 0 || cfg.Height <= 0 {
		return Info{}, fmt.Errorf("invalid image dimensions %dx%d", cfg.Width, cfg.Height)
	}

	return Info{
		SHA256:   hash,
		MIMEType: mimeType,
		Width:    cfg.Width,
		Height:   cfg.Height,
		Size:     int64(len(data)),
	}, nil
}

// ExtensionMatchesMIME checks whether a path's extension matches the detected MIME type.
func ExtensionMatchesMIME(path, detectedMIME string) bool {
	expected, ok := ExpectedMIMEForExt(filepath.Ext(path))
	if !ok {
		return false
	}
	return expected == detectedMIME
}

func isWebP(data []byte) bool {
	return len(data) >= 12 &&
		string(data[0:4]) == "RIFF" &&
		string(data[8:12]) == "WEBP"
}

// decodeWebPConfig parses RIFF WebP headers per RFC 9649, supporting:
//   - "VP8 " (lossy key frame)
//   - "VP8L" (lossless)
//   - "VP8X" (extended format, including animated WebP)
func decodeWebPConfig(data []byte) (int, int, error) {
	if len(data) < 20 {
		return 0, 0, errors.New("webp header truncated")
	}

	chunkType := string(data[12:16])
	chunkSize := binary.LittleEndian.Uint32(data[16:20])
	payload := data[20:]
	if uint64(len(payload)) < uint64(chunkSize) {
		// Allow reading header bytes if enough payload exists, otherwise fail.
		if len(payload) < 10 {
			return 0, 0, errors.New("webp chunk truncated")
		}
	}

	switch chunkType {
	case "VP8 ":
		if len(payload) < 10 {
			return 0, 0, errors.New("webp VP8 header truncated")
		}
		// Bit 0 of frame tag must be 0 for key frame.
		if payload[0]&0x01 != 0 {
			return 0, 0, errors.New("webp VP8 frame is not a key frame")
		}
		if payload[3] != 0x9d || payload[4] != 0x01 || payload[5] != 0x2a {
			return 0, 0, errors.New("webp VP8 invalid start code")
		}
		w := int(binary.LittleEndian.Uint16(payload[6:8]) & 0x3FFF)
		h := int(binary.LittleEndian.Uint16(payload[8:10]) & 0x3FFF)
		if w <= 0 || h <= 0 {
			return 0, 0, fmt.Errorf("webp VP8 invalid dimensions %dx%d", w, h)
		}
		return w, h, nil

	case "VP8L":
		if len(payload) < 5 {
			return 0, 0, errors.New("webp VP8L header truncated")
		}
		if payload[0] != 0x2f {
			return 0, 0, errors.New("webp VP8L invalid signature")
		}
		bits := binary.LittleEndian.Uint32(payload[1:5])
		w := int(bits&0x3FFF) + 1
		h := int((bits>>14)&0x3FFF) + 1
		return w, h, nil

	case "VP8X":
		if len(payload) < 10 {
			return 0, 0, errors.New("webp VP8X header truncated")
		}
		w := (int(payload[4]) | int(payload[5])<<8 | int(payload[6])<<16) + 1
		h := (int(payload[7]) | int(payload[8])<<8 | int(payload[9])<<16) + 1
		return w, h, nil

	default:
		return 0, 0, fmt.Errorf("webp unsupported primary chunk %q", chunkType)
	}
}
