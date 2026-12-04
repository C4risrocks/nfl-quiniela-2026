package db

import (
	"path/filepath"
	"testing"
	"time"
)

func TestResetPasswordWithToken_SingleUseAndReplacement(t *testing.T) {
	database, err := InitDB("sqlite", filepath.Join(t.TempDir(), "reset.db"))
	if err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}
	defer database.Close()
	repo := NewRepository(database)

	u, err := repo.CreateUser("resetuser", "reset@test.com", "hash0", "player")
	if err != nil {
		t.Fatalf("CreateUser failed: %v", err)
	}
	exp := time.Now().Add(time.Hour)

	// 1. A token can only be consumed once.
	if _, err := repo.SetPasswordResetToken(u.Email, "tok-1", exp); err != nil {
		t.Fatalf("SetPasswordResetToken failed: %v", err)
	}
	if err := repo.ResetPasswordWithToken("tok-1", "hash1"); err != nil {
		t.Fatalf("first reset failed: %v", err)
	}
	if err := repo.ResetPasswordWithToken("tok-1", "hash2"); err == nil {
		t.Fatalf("second use of the same token must fail")
	}
	got, _ := repo.GetUserByID(u.ID)
	if got.PasswordHash != "hash1" {
		t.Fatalf("expected hash1 after single use, got %s", got.PasswordHash)
	}

	// 2. A token replaced by a newer one cannot be used, and the newer one survives.
	if _, err := repo.SetPasswordResetToken(u.Email, "tok-old", exp); err != nil {
		t.Fatalf("SetPasswordResetToken failed: %v", err)
	}
	if _, err := repo.SetPasswordResetToken(u.Email, "tok-new", exp); err != nil {
		t.Fatalf("SetPasswordResetToken failed: %v", err)
	}
	if err := repo.ResetPasswordWithToken("tok-old", "hash-old"); err == nil {
		t.Fatalf("replaced token must not be accepted")
	}
	if err := repo.ResetPasswordWithToken("tok-new", "hash-new"); err != nil {
		t.Fatalf("newest token should still work: %v", err)
	}

	// 3. Race: two requests validated the same token; only the first write may win.
	if _, err := repo.SetPasswordResetToken(u.Email, "tok-race", exp); err != nil {
		t.Fatalf("SetPasswordResetToken failed: %v", err)
	}
	validated, err := repo.GetUserByResetToken("tok-race")
	if err != nil {
		t.Fatalf("GetUserByResetToken failed: %v", err)
	}
	if err := repo.consumeResetToken(validated.ID, "tok-race", "hash-a"); err != nil {
		t.Fatalf("first concurrent write failed: %v", err)
	}
	if err := repo.consumeResetToken(validated.ID, "tok-race", "hash-b"); err == nil {
		t.Fatalf("second concurrent write with an already-consumed token must fail")
	}

	// 4. Race: token replaced after validation; the stale write must not clear the new token.
	if _, err := repo.SetPasswordResetToken(u.Email, "tok-stale", exp); err != nil {
		t.Fatalf("SetPasswordResetToken failed: %v", err)
	}
	validated, _ = repo.GetUserByResetToken("tok-stale")
	if _, err := repo.SetPasswordResetToken(u.Email, "tok-fresh", exp); err != nil {
		t.Fatalf("SetPasswordResetToken failed: %v", err)
	}
	if err := repo.consumeResetToken(validated.ID, "tok-stale", "hash-stale"); err == nil {
		t.Fatalf("write with a replaced token must fail")
	}
	if _, err := repo.GetUserByResetToken("tok-fresh"); err != nil {
		t.Fatalf("fresh token must survive a stale write: %v", err)
	}
	got, _ = repo.GetUserByID(u.ID)
	if got.PasswordHash != "hash-a" {
		t.Fatalf("expected hash-a, got %s", got.PasswordHash)
	}
}
