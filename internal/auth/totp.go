package auth

import (
	"crypto/rand"
	"encoding/base32"
	"fmt"
	"strings"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

// TOTPIssuer is the fallback label shown in authenticator apps when no brand issuer is specified.
const TOTPIssuer = "AssetFlow"

// GenerateTOTPSecret generates a new TOTP secret using the default issuer.
func GenerateTOTPSecret(email string) (secret string, otpauthURL string, err error) {
	return GenerateTOTPSecretWithIssuer(TOTPIssuer, email)
}

// GenerateTOTPSecretWithIssuer generates a new TOTP secret with a custom company/app issuer label.
func GenerateTOTPSecretWithIssuer(issuer, email string) (secret string, otpauthURL string, err error) {
	if strings.TrimSpace(issuer) == "" {
		issuer = TOTPIssuer
	}
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      issuer,
		AccountName: email,
		SecretSize:  20,
		Algorithm:   otp.AlgorithmSHA1,
		Digits:      otp.DigitsSix,
		Period:      30,
	})
	if err != nil {
		return "", "", fmt.Errorf("generate totp key: %w", err)
	}
	return key.Secret(), key.URL(), nil
}

// ValidateTOTP checks a 6-digit TOTP code against a stored base32 secret.
// It uses a ±1 period window to tolerate minor clock skew.
func ValidateTOTP(secret, code string) bool {
	return totp.Validate(code, secret)
}

// GenerateBackupCode generates a random one-time backup code (for emergency access).
// Not wired into the full flow yet but useful to have.
func GenerateBackupCode() (string, error) {
	b := make([]byte, 5)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)
	code := strings.ToUpper(enc[:8])
	return code[:4] + "-" + code[4:], nil
}

// TOTPSetupData holds the information needed to display the TOTP setup screen.
type TOTPSetupData struct {
	Secret      string
	OtpauthURL  string
	QRCodeDataURL string // base64 PNG data URL for the QR code image
}

// GenerateTOTPSetup returns the setup data including a QR code data URL.
func GenerateTOTPSetup(email string) (*TOTPSetupData, error) {
	secret, otpauthURL, err := GenerateTOTPSecret(email)
	if err != nil {
		return nil, err
	}

	// Generate QR code PNG and base64-encode it for inline display
	qrPNG, err := generateQRPNG(otpauthURL, 256)
	if err != nil {
		return nil, fmt.Errorf("qr code: %w", err)
	}

	return &TOTPSetupData{
		Secret:        secret,
		OtpauthURL:    otpauthURL,
		QRCodeDataURL: "data:image/png;base64," + encodeBase64(qrPNG),
	}, nil
}

// ValidateTOTPWithTime is like ValidateTOTP but uses a specific time (for testing).
func ValidateTOTPWithTime(secret, code string, at time.Time) bool {
	valid, _ := totp.ValidateCustom(code, secret, at, totp.ValidateOpts{
		Period:    30,
		Skew:      1,
		Digits:    otp.DigitsSix,
		Algorithm: otp.AlgorithmSHA1,
	})
	return valid
}
