package crypto

import "testing"

func TestSealAndOpenBox(t *testing.T) {
	pass := "super-secret-passphrase"
	secret := "sk-dashscope-1234567890abcdef"
	sealed, err := SealBox(pass, secret)
	if err != nil {
		t.Fatalf("SealBox failed: %v", err)
	}
	if sealed == secret || sealed == "" {
		t.Fatalf("expected encrypted ciphertext, got %q", sealed)
	}
	opened, err := OpenBox(pass, sealed)
	if err != nil {
		t.Fatalf("OpenBox failed: %v", err)
	}
	if opened != secret {
		t.Fatalf("expected %q, got %q", secret, opened)
	}
	if _, err := OpenBox("wrong-passphrase", sealed); err == nil {
		t.Fatal("expected decryption failure with wrong passphrase")
	}
}

func TestPKCES256(t *testing.T) {
	verifier, err := RandomToken(32)
	if err != nil {
		t.Fatalf("RandomToken failed: %v", err)
	}
	challenge := PKCES256Challenge(verifier)
	if !VerifyPKCES256(verifier, challenge) {
		t.Fatal("expected valid PKCE S256 match")
	}
	if VerifyPKCES256(verifier+"x", challenge) {
		t.Fatal("expected mismatch for altered verifier")
	}
}
