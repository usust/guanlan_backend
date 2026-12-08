package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/trustelem/zxcvbn"
	"golang.org/x/crypto/argon2"
)

const (
	minPasswordBytes = 8
	maxPasswordBytes = 128
)

var ErrPasswordLength = errors.New("密码须为 8–128 字节")
var ErrPasswordTooShort = errors.New("密码至少需要 8 位")
var ErrPasswordTooLong = errors.New("密码过长，请缩短")
var ErrPasswordComposition = errors.New("密码须包含数字、英文小写字母和大写字母")
var ErrWeakPassword = errors.New("密码容易被猜到，请使用随机密码或多个无关词组成的长密码")

var (
	passwordDigit = regexp.MustCompile(`[0-9]`)
	passwordLower = regexp.MustCompile(`[a-z]`)
	passwordUpper = regexp.MustCompile(`[A-Z]`)
)

func checkRegistrationPassword(password string, personalInfo []string) error {
	if len(password) > maxPasswordBytes {
		return ErrPasswordTooLong
	}
	if utf8.RuneCountInString(password) < 8 {
		return ErrPasswordTooShort
	}
	if !passwordDigit.MatchString(password) || !passwordLower.MatchString(password) || !passwordUpper.MatchString(password) {
		return ErrPasswordComposition
	}
	// Estimate only the part someone who knows the account details would need to guess.
	candidate := strings.TrimSpace(password)
	for _, term := range personalInfo {
		if term != "" {
			candidate = regexp.MustCompile(`(?i)`+regexp.QuoteMeta(term)).ReplaceAllString(candidate, "")
		}
	}
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return ErrWeakPassword
	}
	// A repeated phrase is guessable as a single unit, including when it uses multibyte characters.
	if period := strings.Index((candidate + candidate)[1:], candidate) + 1; period < len(candidate) {
		candidate = candidate[:period]
	}
	const minGuesses = 1e8
	if zxcvbn.PasswordStrength(candidate, personalInfo).Guesses < minGuesses {
		return ErrWeakPassword
	}
	return nil
}

func RandomToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
func TokenHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}
func HashPassword(password string) (string, error) {
	if len(password) < minPasswordBytes || len(password) > maxPasswordBytes {
		return "", ErrPasswordLength
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, 2, 64*1024, 2, 32)
	return "$argon2id$v=19$m=65536,t=2,p=2$" + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(key), nil
}
func VerifyPassword(encoded, password string) bool {
	if len(password) > maxPasswordBytes {
		return false
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" || parts[2] != "v=19" || parts[3] != "m=65536,t=2,p=2" {
		return false
	}
	salt, e := base64.RawStdEncoding.DecodeString(parts[4])
	if e != nil || len(salt) != 16 {
		return false
	}
	expected, e := base64.RawStdEncoding.DecodeString(parts[5])
	if e != nil || len(expected) != 32 {
		return false
	}
	actual := argon2.IDKey([]byte(password), salt, 2, 64*1024, 2, 32)
	return subtle.ConstantTimeCompare(expected, actual) == 1
}
