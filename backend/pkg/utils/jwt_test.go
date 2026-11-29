package utils

import (
	"strings"
	"testing"
	"time"
)

func TestCredentialStamp(t *testing.T) {
	const hash = "$2a$10$stored-password-hash"
	stamp := CredentialStamp("secret", hash)
	if stamp == "" || stamp == CredentialStamp("other-secret", hash) || stamp == CredentialStamp("secret", "changed-hash") {
		t.Fatal("credential stamp must bind both secret and stored password hash")
	}
	token, err := GenerateJWT("secret", "user", "email", hash, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := ParseJWT("secret", token)
	if err != nil || claims.CredentialStamp != stamp {
		t.Fatalf("stamp missing from token: %v", err)
	}
	if strings.Contains(claims.CredentialStamp, hash) {
		t.Fatal("stamp exposed the stored password hash")
	}
}
