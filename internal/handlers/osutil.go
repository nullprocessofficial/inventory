package handlers

import (
	"os"

	"github.com/skip2/go-qrcode"
	"bytes"
	"image/png"
)

// mkdirAll creates a directory and all its parents.
func mkdirAll(path string) error {
	return os.MkdirAll(path, 0755)
}

// writeFileBytes writes data to a file, creating or truncating it.
func writeFileBytes(path string, data []byte) error {
	return os.WriteFile(path, data, 0644)
}

// authGenerateQRPNG generates a QR code PNG using skip2/go-qrcode.
// This is the canonical implementation used by both the TOTP setup and the asset QR endpoint.
func authGenerateQRPNG(content string, size int) ([]byte, error) {
	qr, err := qrcode.New(content, qrcode.Medium)
	if err != nil {
		return nil, err
	}
	img := qr.Image(size)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
