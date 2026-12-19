package auth

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

const (
	// MinPasswordLength is the minimum accepted local password length.
	MinPasswordLength = 12
	// MaxPasswordLength protects bcrypt's 72-byte input limit from silent
	// truncation.
	MaxPasswordLength = 72
)

// ErrWeakPassword is returned when a password fails the policy.
var ErrWeakPassword = errors.New("password must be at least 12 characters and at most 72 bytes")

// ValidatePassword enforces the local password policy.
func ValidatePassword(password string) error {
	if utf8.RuneCountInString(password) < MinPasswordLength || len(password) > MaxPasswordLength {
		return ErrWeakPassword
	}
	if strings.TrimSpace(password) == "" {
		return ErrWeakPassword
	}
	return nil
}

// HashPassword returns a bcrypt hash. The plaintext is never stored.
func HashPassword(password string) (string, error) {
	if err := ValidatePassword(password); err != nil {
		return "", err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("hash password: %w", err)
	}
	return string(hash), nil
}

// CheckPassword verifies password against a bcrypt hash. It returns false for
// malformed hashes instead of panicking.
func CheckPassword(hash, password string) bool {
	if hash == "" || password == "" {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// dummyHash is a valid bcrypt hash used to keep the timing of a login for a
// missing user close to the timing of a wrong password, so the endpoint does
// not reveal which usernames exist. It corresponds to a random throwaway
// password that is not stored anywhere.
const dummyHash = "$2a$10$UcSBTy/W9JXeKtFwUIqQAepwzH9Vzd1DWrgsVY7BKh49r3/s9naDi"
