package main

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"slices"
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
				passAssets(c, b, b)
				drawCircularPhoto(canvas, b, 0, 0, 10)
				coverDrawPhoto(canvas, b, 0, 0, 10, 10)
			}
		}).AllocedBytesPerOp()
		if allocated > 20<<20 {
			t.Errorf("%d by %d pixels: %d MiB reserved", side, side, allocated>>20)
		}
	}
}

// scannedJPEG is a gray square that says so again and again. In a progressive
// one (frame 0xC2) every scan but the first has 12 bytes: nothing changes. In
// a baseline one (0xC0) every scan has two bits for a block of 64 pixels.
func scannedJPEG(frame byte, side, colours, scans int) []byte {
	var out bytes.Buffer
	segment := func(marker byte, data ...byte) {
		out.Write([]byte{0xFF, marker})
		_ = binary.Write(&out, binary.BigEndian, uint16(len(data)+2))
		out.Write(data)
	}
	table := func(id, value byte) { // with a single code, of one bit
		segment(0xC4, append(append([]byte{id, 1}, make([]byte, 15)...), value)...)
	}
	all := []byte{byte(colours)}
	head := []byte{8, byte(side >> 8), byte(side), byte(side >> 8), byte(side), byte(colours)}
	for c := range colours {
		all = append(all, byte(c+1), 0)
		head = append(head, byte(c+1), 0x11, 0)
	}
	blocks := (side + 7) / 8 * ((side + 7) / 8) * colours
	out.Write([]byte{0xFF, 0xD8})
	segment(0xDB, append([]byte{0}, bytes.Repeat([]byte{1}, 64)...)...)
	segment(frame, head...)
	table(0x00, 0)
	if frame == 0xC2 {
		table(0x10, 0xE0)
		segment(0xDA, append(all, 0, 0, 0)...)
		out.Write(make([]byte, blocks/8+1))
		for i := range scans - 1 {
			segment(0xDA, 1, byte(i%colours+1), 0, 1, 63, 0x10)
			out.Write([]byte{0x7F, 0xFB})
		}
	} else {
		table(0x10, 0)
		for range scans {
			segment(0xDA, append(all, 0, 63, 0)...)
			out.Write(make([]byte, blocks/4+1))
		}
	}
	out.Write([]byte{0xFF, 0xD9})
	return out.Bytes()
}

// LinkedIn's largest and the app's pass, a larger one does not, nor one with a
// side that is longer than any picture of a person or a logo.
func TestPixelLimit(t *testing.T) {
	for size, want := range map[[2]uint32]bool{
		{512, 512}: true, {800, 800}: true, {2000, 320}: true, {320, 2000}: true,
		{801, 801}: false, {1448, 1448}: false, {2001, 1}: false, {17, 37_647}: false,
	} {
		_, err := decodeImage(announcingPNG(size[0], size[1]))
		if refused := strings.Contains(fmt.Sprint(err), "refusing"); refused == want {
			t.Errorf("%v: %v", size, err)
		}
	}
}

func TestCostlyJPEG(t *testing.T) {
	progressive := scannedJPEG(0xC2, 800, 1, 40_000) // less than 500 KB
	// The decoder skips a second 0xFF. Whoever takes it for a marker finds its
	// "length", 0xC000, and there a frame that the decoder never sees.
	hidden := scannedJPEG(0xC0, 80, 3, 5)
	at := bytes.Index(hidden, []byte{0xFF, 0xC0})
	hidden = slices.Insert(hidden, at, 0xFF)
	hidden = append(hidden, make([]byte, at+2+0xC000-len(hidden))...)
	hidden = append(hidden, 0xFF, 0xC2, 0, 0)
	for name, c := range map[string]struct {
		file []byte
		want bool
	}{
		"baseline":                  {scannedJPEG(0xC0, 800, 3, 1), true},
		"baseline, a scan for each": {scannedJPEG(0xC0, 800, 3, 3), true},
		"baseline, five scans":      {scannedJPEG(0xC0, 80, 3, 5), false},
		"progressive":               {scannedJPEG(0xC2, 800, 3, 10), true},
		"progressive, twenty scans": {scannedJPEG(0xC2, 800, 3, 20), true},
		"progressive, 21 scans":     {scannedJPEG(0xC2, 800, 3, 21), false},
		"progressive, 40,000 scans": {progressive, false},
		"four colours":              {scannedJPEG(0xC0, 80, 4, 1), false},
		"baseline disguised":        {hidden, false},
	} {
		img, err := decodeImage(c.file)
		if (err == nil) != c.want || (img != nil) != c.want || !c.want && !strings.Contains(err.Error(), "refusing") {
			t.Errorf("%s: %v", name, err)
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
