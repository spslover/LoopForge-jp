package repo

import (
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestAPITokenHashOnlyLifecycle(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	if s.DB.Migrator().HasColumn(&apiTokenRow{}, "sealed_token") {
		t.Fatal("api_tokens still has a sealed_token column")
	}

	now := time.Now().UTC()
	if err := s.PutAPIToken(domain.APIToken{
		ID: "tok-1", UserID: 7, Name: "CLI", Prefix: "afp_secret_", TokenHash: "hash-1", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutAPIToken(domain.APIToken{ID: "tok-2", UserID: 7, Name: "no hash"}); err == nil {
		t.Fatal("PutAPIToken accepted a token without a hash")
	}

	got, ok := s.ActiveAPITokenByHash("hash-1", now)
	if !ok || got.ID != "tok-1" || got.LastUsedAt == nil {
		t.Fatalf("ActiveAPITokenByHash = %+v, %v", got, ok)
	}
	if list := s.APITokens(7); len(list) != 1 || list[0].TokenHash != "hash-1" {
		t.Fatalf("APITokens = %+v", list)
	}
	if s.RevokeAPIToken("tok-1", 8, now) {
		t.Fatal("another user revoked the token")
	}
	if !s.RevokeAPIToken("tok-1", 7, now) {
		t.Fatal("RevokeAPIToken returned false")
	}
	if _, ok := s.ActiveAPITokenByHash("hash-1", now); ok {
		t.Fatal("revoked token still validates")
	}
	if list := s.APITokens(7); len(list) != 1 || list[0].RevokedAt == nil {
		t.Fatalf("revoked token missing from the audit list: %+v", list)
	}
}
