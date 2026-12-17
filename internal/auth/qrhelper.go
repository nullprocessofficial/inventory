package auth

import (
	"encoding/base64"

	"github.com/skip2/go-qrcode"
)

// GenerateQRPNG generates a QR code PNG for the given content at the given size.
func GenerateQRPNG(content string, size int) ([]byte, error) {
	return qrcode.Encode(content, qrcode.Medium, size)
}

func generateQRPNG(content string, size int) ([]byte, error) {
	return GenerateQRPNG(content, size)
}

func encodeBase64(b []byte) string {
	return base64.StdEncoding.EncodeToString(b)
}
