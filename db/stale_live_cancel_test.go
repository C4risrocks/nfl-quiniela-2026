package db

import (
	"testing"
	"time"
)

func prepareWeeks9Completed(t *testing.T, repo *Repository, seasonID int64) {
	t.Helper()
	for n := 1; n <= 9; n++ {
		w, _ := repo.GetWeekByNumber(seasonID, n)
		_ = repo.UpdateWeekStatus(w.ID, "completed")
	}
}

// An in_progress game whose kickoff is days old (ESPN stopped listing it) must not pin the
// visible round, neither through the "active" week branch nor the "in progress" branch.
func TestGetActiveWeek_StaleInProgressDoesNotPinRound(t *testing.T) {
	for _, weekStatus := range []string{"active", "scheduled"} {
		t.Run(weekStatus, func(t *testing.T) {
			repo := newReconcileRepo(t)
			season, _ := repo.GetActiveSeason(2026)
			kc, _ := repo.GetTeamByCode("KC")
			bal, _ := repo.GetTeamByCode("BAL")
			prepareWeeks9Completed(t, repo, season.ID)
			w10, _ := repo.GetWeekByNumber(season.ID, 10)
			w11, _ := repo.GetWeekByNumber(season.ID, 11)
			_ = repo.UpdateWeekStatus(w10.ID, weekStatus)

			now := time.Now()
			if err := repo.UpsertGameByESPNID(&Game{WeekID: w10.ID, ESPNGameID: "stale-10", HomeTeamID: kc.ID, AwayTeamID: bal.ID,
				KickoffTime: now.Add(-5 * 24 * time.Hour), Status: "in_progress"}); err != nil {
				t.Fatal(err)
			}
			if err := repo.UpsertGameByESPNID(&Game{WeekID: w11.ID, ESPNGameID: "live-11", HomeTeamID: bal.ID, AwayTeamID: kc.ID,
				KickoffTime: now.Add(-1 * time.Hour), Status: "in_progress"}); err != nil {
				t.Fatal(err)
			}

			got, err := repo.GetActiveWeek(season.ID)
			if err != nil {
				t.Fatalf("GetActiveWeek: %v", err)
			}
			if got.WeekNumber != 11 {
				t.Fatalf("expected week 11 (fresh live game), got week %d", got.WeekNumber)
			}
		})
	}
}

// An admin cancellation survives ESPN re-listing the event as scheduled; only a real ESPN final replaces it.
func TestUpsertGameByESPNID_PreservesAdminCancellation(t *testing.T) {
	repo := newReconcileRepo(t)
	season, _ := repo.GetActiveSeason(2026)
	kc, _ := repo.GetTeamByCode("KC")
	bal, _ := repo.GetTeamByCode("BAL")
	w5, _ := repo.GetWeekByNumber(season.ID, 5)

	g := &Game{WeekID: w5.ID, ESPNGameID: "cx-1", HomeTeamID: kc.ID, AwayTeamID: bal.ID, KickoffTime: time.Now(), Status: "scheduled"}
	if err := repo.UpsertGameByESPNID(g); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateGameScoreAndStatus(g.ID, nil, nil, GameStatusCancelled, "Cancelado"); err != nil {
		t.Fatal(err)
	}

	again := &Game{WeekID: w5.ID, ESPNGameID: "cx-1", HomeTeamID: kc.ID, AwayTeamID: bal.ID, KickoffTime: time.Now(), Status: "scheduled"}
	if err := repo.UpsertGameByESPNID(again); err != nil {
		t.Fatal(err)
	}
	stored, _ := repo.GetGameByID(g.ID)
	if stored.Status != GameStatusCancelled || again.Status != GameStatusCancelled {
		t.Fatalf("expected cancellation preserved (stored=%s, returned=%s)", stored.Status, again.Status)
	}

	hs, as := 21, 14
	final := &Game{WeekID: w5.ID, ESPNGameID: "cx-1", HomeTeamID: kc.ID, AwayTeamID: bal.ID, KickoffTime: time.Now(), Status: "final", HomeScore: &hs, AwayScore: &as}
	if err := repo.UpsertGameByESPNID(final); err != nil {
		t.Fatal(err)
	}
	stored, _ = repo.GetGameByID(g.ID)
	if stored.Status != GameStatusFinal {
		t.Fatalf("expected ESPN final to replace cancellation, got %s", stored.Status)
	}
}
