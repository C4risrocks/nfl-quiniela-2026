package db

import (
	"path/filepath"
	"testing"
	"time"
)

func newReconcileRepo(t *testing.T) *Repository {
	t.Helper()
	database, err := InitDB("sqlite", filepath.Join(t.TempDir(), "reconcile.db"))
	if err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	repo := NewRepository(database)
	if err := SeedDatabase(repo, "admin", "admin@test.com", "pass12345", 2026); err != nil {
		t.Fatalf("SeedDatabase failed: %v", err)
	}
	return repo
}

// A past week left unfinished (pending reconciliation) must not hold the visible
// round back once the next week has upcoming games.
func TestGetActiveWeek_StalePendingWeekDoesNotPinRound(t *testing.T) {
	repo := newReconcileRepo(t)
	season, _ := repo.GetActiveSeason(2026)
	kc, _ := repo.GetTeamByCode("KC")
	bal, _ := repo.GetTeamByCode("BAL")

	for n := 1; n <= 9; n++ {
		w, _ := repo.GetWeekByNumber(season.ID, n)
		_ = repo.UpdateWeekStatus(w.ID, "completed")
	}
	w10, _ := repo.GetWeekByNumber(season.ID, 10)
	w11, _ := repo.GetWeekByNumber(season.ID, 11)
	_ = repo.UpdateWeekStatus(w10.ID, "scheduled")

	now := time.Now()
	if err := repo.UpsertGameByESPNID(&Game{WeekID: w10.ID, ESPNGameID: "s-10", HomeTeamID: kc.ID, AwayTeamID: bal.ID,
		KickoffTime: now.Add(-6 * 24 * time.Hour), Status: "scheduled"}); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpsertGameByESPNID(&Game{WeekID: w11.ID, ESPNGameID: "s-11", HomeTeamID: bal.ID, AwayTeamID: kc.ID,
		KickoffTime: now.Add(4 * 24 * time.Hour), Status: "scheduled"}); err != nil {
		t.Fatal(err)
	}

	got, err := repo.GetActiveWeek(season.ID)
	if err != nil {
		t.Fatalf("GetActiveWeek: %v", err)
	}
	if got.WeekNumber != 11 {
		t.Fatalf("expected week 11 (upcoming), got week %d", got.WeekNumber)
	}
}

// When ESPN moves an event to another week after picks exist, the game keeps its
// competition week so those picks are not dragged into a different round.
func TestUpsertGameByESPNID_PreservesWeekWhenPicksExist(t *testing.T) {
	repo := newReconcileRepo(t)
	season, _ := repo.GetActiveSeason(2026)
	kc, _ := repo.GetTeamByCode("KC")
	bal, _ := repo.GetTeamByCode("BAL")
	w3, _ := repo.GetWeekByNumber(season.ID, 3)
	w4, _ := repo.GetWeekByNumber(season.ID, 4)

	withPicks := &Game{WeekID: w3.ID, ESPNGameID: "mv-1", HomeTeamID: kc.ID, AwayTeamID: bal.ID, KickoffTime: time.Now(), Status: "scheduled"}
	noPicks := &Game{WeekID: w3.ID, ESPNGameID: "mv-2", HomeTeamID: bal.ID, AwayTeamID: kc.ID, KickoffTime: time.Now(), Status: "scheduled"}
	if err := repo.UpsertGameByESPNID(withPicks); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpsertGameByESPNID(noPicks); err != nil {
		t.Fatal(err)
	}
	u, _ := repo.CreateUser("mover", "mover@test.com", "h", "player")
	if _, err := repo.SavePick(u.ID, withPicks.ID, &kc.ID, nil, nil); err != nil {
		t.Fatalf("SavePick: %v", err)
	}

	moved1 := &Game{WeekID: w4.ID, ESPNGameID: "mv-1", HomeTeamID: kc.ID, AwayTeamID: bal.ID, KickoffTime: time.Now(), Status: "scheduled"}
	moved2 := &Game{WeekID: w4.ID, ESPNGameID: "mv-2", HomeTeamID: bal.ID, AwayTeamID: kc.ID, KickoffTime: time.Now(), Status: "scheduled"}
	if err := repo.UpsertGameByESPNID(moved1); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpsertGameByESPNID(moved2); err != nil {
		t.Fatal(err)
	}
	if moved1.WeekID != w3.ID {
		t.Fatalf("game with picks must keep its original week %d, got %d", w3.ID, moved1.WeekID)
	}
	if moved2.WeekID != w4.ID {
		t.Fatalf("game without picks should follow ESPN to week %d, got %d", w4.ID, moved2.WeekID)
	}
}
