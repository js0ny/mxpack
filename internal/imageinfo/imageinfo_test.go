package imageinfo

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"
)

func TestInspectStandardFormats(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 64, 32))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})

	t.Run("png", func(t *testing.T) {
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatalf("encode png: %v", err)
		}
		info, err := InspectBytes(buf.Bytes())
		if err != nil {
			t.Fatalf("InspectBytes(png): %v", err)
		}
		if info.MIMEType != "image/png" || info.Width != 64 || info.Height != 32 || info.Size != int64(buf.Len()) {
			t.Fatalf("unexpected png info: %+v", info)
		}
	})

	t.Run("gif", func(t *testing.T) {
		var buf bytes.Buffer
		if err := gif.Encode(&buf, img, nil); err != nil {
			t.Fatalf("encode gif: %v", err)
		}
		info, err := InspectBytes(buf.Bytes())
		if err != nil {
			t.Fatalf("InspectBytes(gif): %v", err)
		}
		if info.MIMEType != "image/gif" || info.Width != 64 || info.Height != 32 {
			t.Fatalf("unexpected gif info: %+v", info)
		}
	})

	t.Run("jpeg", func(t *testing.T) {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, nil); err != nil {
			t.Fatalf("encode jpeg: %v", err)
		}
		info, err := InspectBytes(buf.Bytes())
		if err != nil {
			t.Fatalf("InspectBytes(jpeg): %v", err)
		}
		if info.MIMEType != "image/jpeg" || info.Width != 64 || info.Height != 32 {
			t.Fatalf("unexpected jpeg info: %+v", info)
		}
	})
}

func makeRIFFWebP(chunkType string, payload []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(4+8+len(payload)))
	buf.WriteString("WEBP")
	buf.WriteString(chunkType)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(payload)))
	buf.Write(payload)
	return buf.Bytes()
}

func TestInspectWebPVariants(t *testing.T) {
	t.Run("VP8 lossy", func(t *testing.T) {
		payload := make([]byte, 10)
		payload[0] = 0x10 // key frame (bit 0 = 0)
		payload[3], payload[4], payload[5] = 0x9d, 0x01, 0x2a
		binary.LittleEndian.PutUint16(payload[6:8], 512)
		binary.LittleEndian.PutUint16(payload[8:10], 256)

		data := makeRIFFWebP("VP8 ", payload)
		info, err := InspectBytes(data)
		if err != nil {
			t.Fatalf("InspectBytes(VP8): %v", err)
		}
		if info.MIMEType != "image/webp" || info.Width != 512 || info.Height != 256 {
			t.Fatalf("unexpected VP8 info: %+v", info)
		}
	})

	t.Run("VP8L lossless", func(t *testing.T) {
		payload := make([]byte, 5)
		payload[0] = 0x2f
		bits := uint32(511) | (uint32(127) << 14) // 512 x 128
		binary.LittleEndian.PutUint32(payload[1:5], bits)

		data := makeRIFFWebP("VP8L", payload)
		info, err := InspectBytes(data)
		if err != nil {
			t.Fatalf("InspectBytes(VP8L): %v", err)
		}
		if info.MIMEType != "image/webp" || info.Width != 512 || info.Height != 128 {
			t.Fatalf("unexpected VP8L info: %+v", info)
		}
	})

	t.Run("VP8X extended animated", func(t *testing.T) {
		payload := make([]byte, 10)
		payload[0] = 0x02 // animation flag set
		// width-1 = 511 (0x0001FF), height-1 = 511 (0x0001FF)
		w := 511
		h := 383
		payload[4], payload[5], payload[6] = byte(w), byte(w>>8), byte(w>>16)
		payload[7], payload[8], payload[9] = byte(h), byte(h>>8), byte(h>>16)

		data := makeRIFFWebP("VP8X", payload)
		info, err := InspectBytes(data)
		if err != nil {
			t.Fatalf("InspectBytes(VP8X): %v", err)
		}
		if info.MIMEType != "image/webp" || info.Width != 512 || info.Height != 384 {
			t.Fatalf("unexpected VP8X info: %+v", info)
		}
	})

	t.Run("corrupt bytes", func(t *testing.T) {
		if _, err := InspectBytes([]byte("not an image")); err == nil {
			t.Fatal("expected error for corrupt bytes")
		}
	})
}

func TestExtensionHelpers(t *testing.T) {
	if !ExtensionMatchesMIME("cat.JPG", "image/jpeg") {
		t.Fatal("expected .JPG to match image/jpeg")
	}
	if ExtensionMatchesMIME("cat.png", "image/webp") {
		t.Fatal("expected .png not to match image/webp")
	}
	if got := ExtensionForMIME("image/webp; charset=binary"); got != ".webp" {
		t.Fatalf("ExtensionForMIME got %q, want .webp", got)
	}
}
