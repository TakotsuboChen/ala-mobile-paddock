package common

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	argonMemory  uint32 = 19456
	argonTime    uint32 = 2
	argonThreads uint8  = 1
	argonKeyLen  uint32 = 32
	argonSaltLen        = 16

	tokenAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	// Unambiguous uppercase alphanumeric characters (excludes I, L, O, 0, 1).
	codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
)

var (
	ErrInvalidHashFormat = errors.New("invalid password hash format")
)

// HashPassword generates a PHC-formatted Argon2id hash matching Rust argon2 crate defaults.
func HashPassword(password string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	hash := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	b64Salt := base64.RawStdEncoding.EncodeToString(salt)
	b64Hash := base64.RawStdEncoding.EncodeToString(hash)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads, b64Salt, b64Hash), nil
}

// VerifyPassword verifies a plaintext password against a PHC Argon2id string.
func VerifyPassword(password, encodedHash string) (bool, error) {
	parts := strings.Split(encodedHash, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, ErrInvalidHashFormat
	}

	var version int
	if !strings.HasPrefix(parts[2], "v=") {
		return false, ErrInvalidHashFormat
	}
	v, err := strconv.Atoi(strings.TrimPrefix(parts[2], "v="))
	if err != nil {
		return false, ErrInvalidHashFormat
	}
	version = v
	if version != argon2.Version {
		return false, fmt.Errorf("unsupported argon2 version %d: %w", version, ErrInvalidHashFormat)
	}

	var mem uint64
	var t uint64
	var p uint64
	for _, param := range strings.Split(parts[3], ",") {
		k, val, ok := strings.Cut(param, "=")
		if !ok {
			return false, ErrInvalidHashFormat
		}
		parsed, err := strconv.ParseUint(val, 10, 32)
		if err != nil {
			return false, ErrInvalidHashFormat
		}
		switch k {
		case "m":
			mem = parsed
		case "t":
			t = parsed
		case "p":
			p = parsed
		default:
			return false, ErrInvalidHashFormat
		}
	}
	if mem == 0 || t == 0 || p == 0 || p > 255 {
		return false, ErrInvalidHashFormat
	}

	salt, err := decodeB64Auto(parts[4])
	if err != nil {
		return false, ErrInvalidHashFormat
	}
	expectedHash, err := decodeB64Auto(parts[5])
	if err != nil || len(expectedHash) == 0 {
		return false, ErrInvalidHashFormat
	}

	derived := argon2.IDKey([]byte(password), salt, uint32(t), uint32(mem), uint8(p), uint32(len(expectedHash)))
	return subtle.ConstantTimeCompare(derived, expectedHash) == 1, nil
}

func decodeB64Auto(s string) ([]byte, error) {
	s = strings.TrimRight(s, "=")
	return base64.RawStdEncoding.DecodeString(s)
}

// SHA256Hex returns lowercase hex SHA-256 digest of input.
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// SHA256HexString returns lowercase hex SHA-256 digest of a string.
func SHA256HexString(s string) string {
	return SHA256Hex([]byte(s))
}

// HMACSHA256 returns raw HMAC-SHA256 bytes.
func HMACSHA256(key, msg []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(msg)
	return mac.Sum(nil)
}

// ConstantTimeEqual compares two strings in constant time.
func ConstantTimeEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// GenerateToken produces an n-character cryptographically random alphanumeric token.
func GenerateToken(n int) (string, error) {
	return randomFromAlphabet(n, tokenAlphabet)
}

// GenerateCode produces an n-character unambiguous registration/reset code.
func GenerateCode(n int) (string, error) {
	return randomFromAlphabet(n, codeAlphabet)
}

// GenerateHexKey returns n random bytes hex-encoded (length 2*n).
func GenerateHexKey(byteLen int) (string, error) {
	buf := make([]byte, byteLen)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func randomFromAlphabet(n int, alphabet string) (string, error) {
	var b strings.Builder
	b.Grow(n)
	maxIdx := big.NewInt(int64(len(alphabet)))
	for range n {
		idx, err := rand.Int(rand.Reader, maxIdx)
		if err != nil {
			return "", err
		}
		b.WriteByte(alphabet[idx.Int64()])
	}
	return b.String(), nil
}
