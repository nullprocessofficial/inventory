package models

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	_ "golang.org/x/image/webp"
)

// BrandSettings represents persisted white-label company branding overrides.
// Empty fields fall back to environment defaults and then built-in defaults.
type BrandSettings struct {
	CompanyName    string
	Subtitle       string
	AppTitle       string
	AccentColor    string
	AssetTagPrefix string
	SupportNote    string
	LogoData       []byte
	LogoMimeType   string
	LogoHash       string
	LogoCleared    bool
	UpdatedAt      time.Time
}

// ResolvedBrand is the fully resolved branding configuration passed to templates and auth.
type ResolvedBrand struct {
	CompanyName    string
	Subtitle       string
	AppTitle       string
	AccentColor    string
	AccentHover    string
	AccentLight    string
	AccentRGB      string
	OnPrimary      string
	AssetTagPrefix string
	SupportNote    string
	HasLogo        bool
	LogoURL        string
	Initial        string
	IsCustomized   bool
}

// ColorPreset defines a quick-pick accent swatch shown on the Company Settings page.
type ColorPreset struct {
	Name string
	Hex  string
}

// BrandColorPresets lists curated accent colors that pair cleanly with the dark glass UI.
var BrandColorPresets = []ColorPreset{
	{Name: "Cobalt Blue", Hex: "#2563EB"},
	{Name: "Indigo", Hex: "#6366F1"},
	{Name: "Emerald", Hex: "#10B981"},
	{Name: "Crimson", Hex: "#B81D24"},
	{Name: "Violet", Hex: "#8B5CF6"},
	{Name: "Amber", Hex: "#D97706"},
	{Name: "Cyan", Hex: "#0891B2"},
	{Name: "Rose", Hex: "#E11D48"},
}

// Built-in fallback brand values when neither DB nor .env specifies them.
const (
	DefaultCompanyName    = "Apex Tech"
	DefaultSubtitle       = "IT ASSET MANAGEMENT"
	DefaultAppTitle       = "AssetFlow"
	DefaultAccentColor    = "#2563EB"
	DefaultAssetTagPrefix = "AST"
	DefaultSupportNote    = "Unauthorized access is prohibited and audited."
)

// NormalizeHexColor validates and normalizes a #RRGGBB hex string.
func NormalizeHexColor(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if len(s) == 6 && !strings.HasPrefix(s, "#") {
		s = "#" + s
	}
	if len(s) != 7 || s[0] != '#' {
		return "", false
	}
	for i := 1; i < 7; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return "", false
		}
	}
	return strings.ToUpper(s), true
}

// ComputeLogoHash returns a short deterministic hash for cache-busting logo URLs.
func ComputeLogoHash(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:6])
}

// ResolveBrand merges DB overrides over environment defaults and built-in defaults.
func ResolveBrand(envDefaults BrandSettings, override *BrandSettings) ResolvedBrand {
	out := BrandSettings{
		CompanyName:    firstNonEmpty(envDefaults.CompanyName, DefaultCompanyName),
		Subtitle:       firstNonEmpty(envDefaults.Subtitle, DefaultSubtitle),
		AppTitle:       firstNonEmpty(envDefaults.AppTitle, DefaultAppTitle),
		AccentColor:    firstNonEmpty(envDefaults.AccentColor, DefaultAccentColor),
		AssetTagPrefix: firstNonEmpty(envDefaults.AssetTagPrefix, DefaultAssetTagPrefix),
		SupportNote:    firstNonEmpty(envDefaults.SupportNote, DefaultSupportNote),
		LogoData:       envDefaults.LogoData,
		LogoMimeType:   envDefaults.LogoMimeType,
		LogoHash:       envDefaults.LogoHash,
	}

	customized := false
	if override != nil {
		if strings.TrimSpace(override.CompanyName) != "" {
			out.CompanyName = strings.TrimSpace(override.CompanyName)
			customized = true
		}
		if strings.TrimSpace(override.Subtitle) != "" {
			out.Subtitle = strings.TrimSpace(override.Subtitle)
			customized = true
		}
		if strings.TrimSpace(override.AppTitle) != "" {
			out.AppTitle = strings.TrimSpace(override.AppTitle)
			customized = true
		}
		if hex, ok := NormalizeHexColor(override.AccentColor); ok {
			out.AccentColor = hex
			customized = true
		}
		if strings.TrimSpace(override.AssetTagPrefix) != "" {
			out.AssetTagPrefix = strings.ToUpper(strings.TrimSpace(override.AssetTagPrefix))
			customized = true
		}
		if strings.TrimSpace(override.SupportNote) != "" {
			out.SupportNote = strings.TrimSpace(override.SupportNote)
			customized = true
		}
		if len(override.LogoData) > 0 && override.LogoMimeType != "" {
			out.LogoData = override.LogoData
			out.LogoMimeType = override.LogoMimeType
			out.LogoHash = firstNonEmpty(override.LogoHash, ComputeLogoHash(override.LogoData))
			customized = true
		} else if override.LogoCleared {
			out.LogoData = nil
			out.LogoMimeType = ""
			out.LogoHash = ""
			customized = true
		}
	}

	accentHex, ok := NormalizeHexColor(out.AccentColor)
	if !ok {
		accentHex = DefaultAccentColor
	}

	r, g, b := parseHexRGB(accentHex)
	hoverHex := blendWithWhite(r, g, b, 0.16)
	lightHex := blendWithWhite(r, g, b, 0.45)
	onPrimary := contrastTextHex(r, g, b)

	initial := "A"
	if out.CompanyName != "" {
		rn, _ := utf8.DecodeRuneInString(strings.TrimSpace(out.CompanyName))
		if rn != utf8.RuneError && rn != 0 {
			initial = strings.ToUpper(string(rn))
		}
	}

	hasLogo := len(out.LogoData) > 0 && out.LogoMimeType != ""
	logoURL := ""
	if hasLogo {
		hash := out.LogoHash
		if hash == "" {
			hash = ComputeLogoHash(out.LogoData)
		}
		logoURL = "/brand/logo?v=" + hash
	}

	return ResolvedBrand{
		CompanyName:    out.CompanyName,
		Subtitle:       out.Subtitle,
		AppTitle:       out.AppTitle,
		AccentColor:    accentHex,
		AccentHover:    hoverHex,
		AccentLight:    lightHex,
		AccentRGB:      fmt.Sprintf("%d, %d, %d", r, g, b),
		OnPrimary:      onPrimary,
		AssetTagPrefix: strings.ToUpper(out.AssetTagPrefix),
		SupportNote:    out.SupportNote,
		HasLogo:        hasLogo,
		LogoURL:        logoURL,
		Initial:        initial,
		IsCustomized:   customized,
	}
}

// PageTitle formats a browser tab title using the configured brand/app title.
func (b ResolvedBrand) PageTitle(page string) string {
	app := firstNonEmpty(b.AppTitle, b.CompanyName, DefaultAppTitle)
	if strings.TrimSpace(page) == "" {
		return app
	}
	return page + " — " + app
}

// TOTPIssuer returns the issuer label shown in authenticator apps.
func (b ResolvedBrand) TOTPIssuer() string {
	if b.CompanyName != "" && b.AppTitle != "" && !strings.EqualFold(b.CompanyName, b.AppTitle) {
		return b.CompanyName + " " + b.AppTitle
	}
	return firstNonEmpty(b.CompanyName, b.AppTitle, DefaultAppTitle)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func parseHexRGB(hexColor string) (int, int, int) {
	r, _ := strconv.ParseInt(hexColor[1:3], 16, 64)
	g, _ := strconv.ParseInt(hexColor[3:5], 16, 64)
	b, _ := strconv.ParseInt(hexColor[5:7], 16, 64)
	return int(r), int(g), int(b)
}

func blendWithWhite(r, g, b int, factor float64) string {
	nr := clampByte(float64(r) + (255.0-float64(r))*factor)
	ng := clampByte(float64(g) + (255.0-float64(g))*factor)
	nb := clampByte(float64(b) + (255.0-float64(b))*factor)
	return fmt.Sprintf("#%02X%02X%02X", nr, ng, nb)
}

func clampByte(v float64) int {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return int(v + 0.5)
}

// contrastTextHex picks dark or white foreground text based on perceived luminance.
func contrastTextHex(r, g, b int) string {
	luma := (0.299*float64(r) + 0.587*float64(g) + 0.114*float64(b)) / 255.0
	if luma > 0.62 {
		return "#0F172A"
	}
	return "#FFFFFF"
}

// ExtractDominantBrandColor analyzes a decoded PNG/JPEG/WebP/GIF logo and returns
// the dominant chromatic brand color as #RRGGBB. Returns ("", false) for pure
// grayscale/monochrome images so existing theme colors are preserved.
func ExtractDominantBrandColor(data []byte) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return "", false
	}

	bounds := img.Bounds()
	w := bounds.Dx()
	h := bounds.Dy()
	if w <= 0 || h <= 0 {
		return "", false
	}

	// Sample up to ~64x64 grid across the image for fast, consistent extraction.
	stepX := maxInt(1, w/64)
	stepY := maxInt(1, h/64)

	type colorBucket struct {
		weight float64
		sumR   float64
		sumG   float64
		sumB   float64
	}
	buckets := make(map[uint32]*colorBucket)

	for y := bounds.Min.Y; y < bounds.Max.Y; y += stepY {
		for x := bounds.Min.X; x < bounds.Max.X; x += stepX {
			r32, g32, b32, a32 := img.At(x, y).RGBA()
			a := float64(a32 >> 8)
			if a < 128 {
				continue
			}
			r := float64(r32 >> 8)
			g := float64(g32 >> 8)
			b := float64(b32 >> 8)

			maxC := maxFloat(r, g, b)
			minC := minFloat(r, g, b)
			delta := maxC - minC
			sat := 0.0
			if maxC > 0 {
				sat = delta / maxC
			}
			luma := (0.299*r + 0.587*g + 0.114*b) / 255.0

			// Skip background whites, deep blacks, and neutral grays.
			if luma > 0.90 || luma < 0.08 || sat < 0.18 || delta < 24 {
				continue
			}

			key := (uint32(int(r)>>4) << 8) | (uint32(int(g)>>4) << 4) | uint32(int(b)>>4)
			bk := buckets[key]
			if bk == nil {
				bk = &colorBucket{}
				buckets[key] = bk
			}
			weight := (a / 255.0) * (1.0 + sat*2.0)
			bk.weight += weight
			bk.sumR += r * weight
			bk.sumG += g * weight
			bk.sumB += b * weight
		}
	}

	if len(buckets) == 0 {
		return "", false
	}

	var best *colorBucket
	for _, bk := range buckets {
		if best == nil || bk.weight > best.weight {
			best = bk
		}
	}
	if best == nil || best.weight == 0 {
		return "", false
	}

	avgR := clampByte(best.sumR / best.weight)
	avgG := clampByte(best.sumG / best.weight)
	avgB := clampByte(best.sumB / best.weight)
	return fmt.Sprintf("#%02X%02X%02X", avgR, avgG, avgB), true
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func maxFloat(a, b, c float64) float64 {
	m := a
	if b > m {
		m = b
	}
	if c > m {
		m = c
	}
	return m
}

func minFloat(a, b, c float64) float64 {
	m := a
	if b < m {
		m = b
	}
	if c < m {
		m = c
	}
	return m
}
