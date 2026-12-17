package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/gif"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/google/uuid"
	_ "golang.org/x/image/webp" // register WebP decoder

	"inventory/internal/auth"
	"inventory/internal/models"
)

const (
	maxUploadSize    = 30 << 20 // 30 MB hard cap on incoming photo upload
	maxStoredSize    = 5 << 20  // 5 MB; above this we re-compress
	compressedMaxDim = 1280     // longest edge in px
	jpegQuality      = 75
)

// PhotoUploadResponse is the JSON response from the photo upload endpoint.
type PhotoUploadResponse struct {
	PhotoID             int64  `json:"photo_id"`
	StoragePath         string `json:"storage_path"`
	OriginalSizeBytes   int64  `json:"original_size_bytes"`
	CompressedSizeBytes int64  `json:"compressed_size_bytes"`
	MimeType            string `json:"mime_type"`
}

// HandlePhotoUpload accepts a multipart upload, verifies it's an image,
// optionally re-compresses it if too large, saves it, and returns JSON.
func (a *App) HandlePhotoUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadSize)

	if err := r.ParseMultipartForm(maxUploadSize); err != nil {
		jsonError(w, "File too large (max 30 MB)", http.StatusBadRequest)
		return
	}

	file, header, err := r.FormFile("photo")
	if err != nil {
		jsonError(w, "No file provided", http.StatusBadRequest)
		return
	}
	defer file.Close()

	originalSize := header.Size

	data, err := io.ReadAll(io.LimitReader(file, maxUploadSize))
	if err != nil {
		jsonError(w, "Failed to read file", http.StatusInternalServerError)
		return
	}

	// Verify it's a decodable image
	_, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		jsonError(w, "Not a valid image file", http.StatusBadRequest)
		return
	}

	mimeType := "image/webp"
	storedData := data

	// If the image came in as WebP and is within size limits, store as-is.
	// Otherwise re-compress as JPEG.
	if format != "webp" || int64(len(data)) > maxStoredSize {
		img, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			jsonError(w, "Failed to decode image", http.StatusBadRequest)
			return
		}

		img = resizeImage(img, compressedMaxDim)

		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: jpegQuality}); err != nil {
			jsonError(w, "Failed to compress image", http.StatusInternalServerError)
			return
		}
		storedData = buf.Bytes()
		mimeType = "image/jpeg"
	}

	ext := ".webp"
	if mimeType == "image/jpeg" {
		ext = ".jpg"
	}
	filename := uuid.New().String() + ext
	filePath := filepath.Join(a.PhotosDir, filename)

	if err := os.WriteFile(filePath, storedData, 0644); err != nil {
		jsonError(w, "Failed to save file", http.StatusInternalServerError)
		return
	}

	sess := auth.SessionFromContext(r.Context())
	var uploadedBy *int64
	if sess != nil {
		uid := sess.UserID
		uploadedBy = &uid
	}

	photo := &models.Photo{
		StoragePath:         filename,
		OriginalSizeBytes:   originalSize,
		CompressedSizeBytes: int64(len(storedData)),
		MimeType:            mimeType,
		UploadedBy:          uploadedBy,
	}
	photoID, err := a.Store.InsertPhoto(r.Context(), photo)
	if err != nil {
		jsonError(w, "Failed to record photo", http.StatusInternalServerError)
		return
	}

	jsonOK(w, PhotoUploadResponse{
		PhotoID:             photoID,
		StoragePath:         filename,
		OriginalSizeBytes:   originalSize,
		CompressedSizeBytes: int64(len(storedData)),
		MimeType:            mimeType,
	})
}

// resizeImage resizes an image so the longest edge is ≤ maxDim.
func resizeImage(img image.Image, maxDim int) image.Image {
	bounds := img.Bounds()
	w := bounds.Dx()
	h := bounds.Dy()
	if w <= maxDim && h <= maxDim {
		return img
	}

	var newW, newH int
	if w > h {
		newW = maxDim
		newH = h * maxDim / w
	} else {
		newH = maxDim
		newW = w * maxDim / h
	}

	dst := image.NewRGBA(image.Rect(0, 0, newW, newH))
	for y := 0; y < newH; y++ {
		srcY := y * h / newH
		for x := 0; x < newW; x++ {
			srcX := x * w / newW
			dst.Set(x, y, img.At(srcX+bounds.Min.X, srcY+bounds.Min.Y))
		}
	}
	return dst
}

// photoDetailsJSON marshals a PhotoUploadResponse to JSON string.
func photoDetailsJSON(resp PhotoUploadResponse) string {
	b, _ := json.Marshal(resp)
	return string(b)
}

// formatBytesLocal formats a byte count as a human-readable string.
func formatBytesLocal(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	if n < 1024*1024 {
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
}
