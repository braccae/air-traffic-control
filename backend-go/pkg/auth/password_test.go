package auth

import (
	"strings"
	"testing"
)

func TestValidatePassword(t *testing.T) {
	if err := ValidatePassword("short"); err == nil {
		t.Fatal("short password must be rejected")
	}
	if err := ValidatePassword(strings.Repeat("a", 73)); err == nil {
		t.Fatal("password over bcrypt's limit must be rejected")
	}
	if err := ValidatePassword("   "); err == nil {
		t.Fatal("blank password must be rejected")
	}
	if err := ValidatePassword("correct horse battery"); err != nil {
		t.Fatalf("valid password rejected: %v", err)
	}
}

func TestHashAndCheckPassword(t *testing.T) {
	hash, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if strings.Contains(hash, "correct horse") {
		t.Fatal("hash must not contain the plaintext")
	}
	if !CheckPassword(hash, "correct horse battery") {
		t.Fatal("correct password rejected")
	}
	if CheckPassword(hash, "wrong password") {
		t.Fatal("wrong password accepted")
	}
	if CheckPassword("not-a-hash", "correct horse battery") {
		t.Fatal("malformed hash must fail closed")
	}
	if CheckPassword("", "correct horse battery") {
		t.Fatal("empty hash must fail closed")
	}
}
