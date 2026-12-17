package models

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestExtractDominantBrandColor(t *testing.T) {
	// 1. White + transparent background with vibrant orange brand emblem -> detects orange
	img := image.NewNRGBA(image.Rect(0, 0, 20, 20))
	for y := 0; y < 20; y++ {
		for x := 0; x < 20; x++ {
			if y < 5 {
				img.Set(x, y, color.NRGBA{R: 255, G: 255, B: 255, A: 255}) // white background
			} else if y < 10 {
				img.Set(x, y, color.NRGBA{R: 0, G: 0, B: 0, A: 0}) // transparent
			} else {
				img.Set(x, y, color.NRGBA{R: 234, G: 88, B: 12, A: 255}) // brand orange #EA580C
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	hex, ok := ExtractDominantBrandColor(buf.Bytes())
	if !ok || hex != "#EA580C" {
		t.Fatalf("expected #EA580C, got %q (ok=%v)", hex, ok)
	}

	// 2. Monochrome grayscale logo -> returns ok=false so existing accent color stays intact
	gray := image.NewNRGBA(image.Rect(0, 0, 10, 10))
	for y := 0; y < 10; y++ {
		for x := 0; x < 10; x++ {
			gray.Set(x, y, color.NRGBA{R: 80, G: 80, B: 80, A: 255})
		}
	}
	var grayBuf bytes.Buffer
	if err := png.Encode(&grayBuf, gray); err != nil {
		t.Fatalf("png.Encode gray: %v", err)
	}
	if hex, ok := ExtractDominantBrandColor(grayBuf.Bytes()); ok {
		t.Fatalf("expected ok=false for monochrome image, got %q", hex)
	}
}
