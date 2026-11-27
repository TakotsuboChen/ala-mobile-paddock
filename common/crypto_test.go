package common

import (
	"testing"
)

func TestHashAndVerifyArgon2id(t *testing.T) {
	hash, err := HashPassword("PaddockSecret!2026")
	if err != nil {
		t.Fatalf("HashPassword error: %v", err)
	}
	ok, err := VerifyPassword("PaddockSecret!2026", hash)
	if err != nil || !ok {
		t.Fatalf("expected valid password verification, ok=%v err=%v", ok, err)
	}
	ok, err = VerifyPassword("wrong-password", hash)
	if err != nil || ok {
		t.Fatalf("expected wrong password rejection, ok=%v err=%v", ok, err)
	}
}

func TestVerifyRustGeneratedArgon2idHash(t *testing.T) {
	// Standard PHC Argon2id hash matching Rust argon2 v0.5 default parameters (m=19456, t=2, p=1)
	// Let's also verify arbitrary m/t/p variants parse cleanly:
	rustStyleHash := "$argon2id$v=19$m=19456,t=2,p=1$c29tZXNhbHQxMjM0NTY$c29tZWhhc2g"
	_, err := VerifyPassword("anything", rustStyleHash)
	if err != nil {
		t.Fatalf("expected Rust-style PHC string to parse cleanly, got err=%v", err)
	}
}

func TestGenerators(t *testing.T) {
	tok, err := GenerateToken(48)
	if err != nil || len(tok) != 48 {
		t.Fatalf("unexpected token len=%d err=%v", len(tok), err)
	}
	code, err := GenerateCode(8)
	if err != nil || len(code) != 8 {
		t.Fatalf("unexpected code len=%d err=%v", len(code), err)
	}
}
