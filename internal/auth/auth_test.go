package auth_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/aitorHolzmann/listoElLava/internal/auth"
)

func TestGenerateInitialPassword(t *testing.T) {
	const allowed = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	const forbidden = "0O1Il"

	seen := make(map[string]struct{})
	for range 200 {
		code, err := auth.GenerateInitialPassword()
		if err != nil {
			t.Fatalf("GenerateInitialPassword() error = %v", err)
		}
		if len(code) != 6 {
			t.Fatalf("len(code) = %d, want 6 (code=%q)", len(code), code)
		}
		for _, ch := range code {
			if strings.ContainsRune(forbidden, ch) {
				t.Fatalf("code %q contains ambiguous character %q", code, ch)
			}
			if !strings.ContainsRune(allowed, ch) {
				t.Fatalf("code %q contains unexpected character %q", code, ch)
			}
		}
		seen[code] = struct{}{}
	}
	if len(seen) < 190 {
		t.Fatalf("expected high entropy across 200 codes, got only %d unique", len(seen))
	}
}

func TestHashAndVerifyPassword(t *testing.T) {
	hash, err := auth.HashPassword("S3cr3tPass!")
	if err != nil {
		t.Fatalf("HashPassword error = %v", err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Fatalf("unexpected PHC hash prefix: %q", hash)
	}
	if strings.Contains(hash, "S3cr3tPass!") {
		t.Fatalf("hash leaked plaintext password")
	}

	// Same password produces different hashes because of random salt.
	hash2, err := auth.HashPassword("S3cr3tPass!")
	if err != nil {
		t.Fatalf("HashPassword second call error = %v", err)
	}
	if hash == hash2 {
		t.Fatalf("expected distinct random salts across calls")
	}

	ok, err := auth.VerifyPassword("S3cr3tPass!", hash)
	if err != nil {
		t.Fatalf("VerifyPassword valid error = %v", err)
	}
	if !ok {
		t.Fatalf("VerifyPassword valid = false, want true")
	}

	ok, err = auth.VerifyPassword("wrong-password", hash)
	if err != nil {
		t.Fatalf("VerifyPassword wrong error = %v", err)
	}
	if ok {
		t.Fatalf("VerifyPassword wrong = true, want false")
	}

	ok, err = auth.VerifyPassword("", hash)
	if err != nil {
		t.Fatalf("VerifyPassword empty error = %v", err)
	}
	if ok {
		t.Fatalf("VerifyPassword empty = true, want false")
	}

	if _, err := auth.VerifyPassword("S3cr3tPass!", "not-a-valid-phc"); err == nil {
		t.Fatalf("VerifyPassword malformed hash expected error, got nil")
	}
}

func TestSessionTokenGenerationAndHashing(t *testing.T) {
	raw1, hash1, err := auth.GenerateSessionToken()
	if err != nil {
		t.Fatalf("GenerateSessionToken 1 error = %v", err)
	}
	raw2, hash2, err := auth.GenerateSessionToken()
	if err != nil {
		t.Fatalf("GenerateSessionToken 2 error = %v", err)
	}

	if raw1 == "" || raw1 == raw2 {
		t.Fatalf("expected unique non-empty raw tokens, got %q and %q", raw1, raw2)
	}
	if len(hash1) != 32 {
		t.Fatalf("len(hash1) = %d, want 32 (SHA-256)", len(hash1))
	}
	if bytes.Equal(hash1, hash2) {
		t.Fatalf("expected unique session hashes")
	}
	if !bytes.Equal(hash1, auth.HashSessionToken(raw1)) {
		t.Fatalf("HashSessionToken(raw1) does not match hash1")
	}
	if bytes.Equal(hash1, auth.HashSessionToken(raw2)) {
		t.Fatalf("HashSessionToken(raw2) unexpectedly matched hash1")
	}
}
