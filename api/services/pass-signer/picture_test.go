package main

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"hash/crc32"
	"image"
	"strings"
	"testing"
	"time"
)

// announcingPNG is a file of about 70 bytes that claims to be w by h pixels.
func announcingPNG(w, h uint32) []byte {
	var out bytes.Buffer
	out.WriteString("\x89PNG\r\n\x1a\n")
	chunk := func(kind string, data []byte) {
		_ = binary.Write(&out, binary.BigEndian, uint32(len(data)))
		body := append([]byte(kind), data...)
		out.Write(body)
		_ = binary.Write(&out, binary.BigEndian, crc32.ChecksumIEEE(body))
	}
	hdr := make([]byte, 13)
	binary.BigEndian.PutUint32(hdr[0:], w)
	binary.BigEndian.PutUint32(hdr[4:], h)
	hdr[8] = 8 // 8 bits, grayscale
	chunk("IHDR", hdr)
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	_, _ = zw.Write([]byte{0})
	_ = zw.Close()
	chunk("IDAT", z.Bytes())
	chunk("IEND", nil)
	return out.Bytes()
}

// The size is refused before the decoder reserves memory for it, in every
// function that decodes. Without the check the last size ends the process.
func TestAnnouncedPictureSize(t *testing.T) {
	c := &card{Name: "Ada"}
	canvas := image.NewNRGBA(image.Rect(0, 0, 10, 10))
	for _, side := range []uint32{20_000, 14_000_000} {
		b := announcingPNG(side, side)
		allocated := testing.Benchmark(func(tb *testing.B) {
			for range tb.N {
				if _, err := reencodeJPEG(b, 512, 70); err == nil {
					t.Error("reencodeJPEG accepted it")
				}
				if _, err := fitToCanvas(b, 10, 10); err == nil {
					t.Error("fitToCanvas accepted it")
				}
				if _, err := fitLogoToTile(b, 10, 10, c); err == nil {
					t.Error("fitLogoToTile accepted it")
				}
				drawLogoFit(canvas, b, 0, 0, 10, 10)
				drawCircularPhoto(canvas, b, 0, 0, 10)
				coverDrawPhoto(canvas, b, 0, 0, 10, 10)
			}
		}).AllocedBytesPerOp()
		if allocated > 10<<20 {
			t.Errorf("%d by %d pixels: %d MiB reserved", side, side, allocated>>20)
		}
	}
}

func TestLongNameIsDrawnQuickly(t *testing.T) {
	long := strings.Repeat("Ünal ", 80_000)
	start := time.Now()
	if _, err := renderHeroStrip(&card{Name: long, Title: long, Company: long}, nil, nil, 1125, 432); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("%v for one strip", took)
	}
}
