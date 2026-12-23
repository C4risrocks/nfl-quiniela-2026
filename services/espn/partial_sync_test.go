package espn

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"nfl-quiniela-2026/db"
)

func espnEventJSON(id, away, home string, completed bool) string {
	state := "pre"
	if completed {
		state = "post"
	}
	return fmt.Sprintf(`{"id":%q,"date":"2026-09-13T17:00Z","shortName":"%s @ %s",
	"status":{"type":{"state":%q,"completed":%t}},
	"competitions":[{"id":%q,"competitors":[
		{"homeAway":"home","score":"24","team":{"abbreviation":%q}},
		{"homeAway":"away","score":"17","team":{"abbreviation":%q}}]}]}`,
		id, away, home, state, completed, id, home, away)
}

// A week whose saved games are all final must stay open when another ESPN event
// for that week could not be mapped/saved, and SyncWeek must report the failure.
func TestSyncWeek_PartialSyncDoesNotCompleteWeek(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	payload := `{"week":{"number":5},"events":[` +
		espnEventJSON("990001", "BAL", "KC", true) + "," +
		espnEventJSON("990002", "XXX", "PHI", true) + `]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(payload))
	}))
	defer srv.Close()

	client := NewClient()
	client.baseURL = srv.URL
	syncer := NewSyncer(client, repo, nil, nil, 2026)

	count, err := syncer.SyncWeek(5)
	if err == nil {
		t.Fatalf("expected partial sync error, got nil (count=%d)", count)
	}
	if count != 1 {
		t.Errorf("expected 1 saved game, got %d", count)
	}

	season, _ := repo.GetActiveSeason(2026)
	week, _ := repo.GetWeekByNumber(season.ID, 5)
	if week.Status == "completed" {
		t.Errorf("week must not be completed while an ESPN event failed to sync")
	}

	// Once the full schedule syncs and every game is final, the week closes.
	payload = `{"week":{"number":5},"events":[` +
		espnEventJSON("990001", "BAL", "KC", true) + "," +
		espnEventJSON("990002", "DAL", "PHI", true) + `]}`
	if _, err := syncer.SyncWeek(5); err != nil {
		t.Fatalf("unexpected error on full sync: %v", err)
	}
	week, _ = repo.GetWeekByNumber(season.ID, 5)
	if week.Status != "completed" {
		t.Errorf("expected week to be completed after full final sync, got %s", week.Status)
	}
}

func newPayloadServer(t *testing.T, payload *string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(*payload))
	}))
}

// A game already stored for the week that ESPN omits from the payload must keep
// the week open while it is still pending; once it is final, the week can close.
func TestSyncWeek_OmittedPendingGameBlocksClosure(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	season, _ := repo.GetActiveSeason(2026)
	week, _ := repo.GetWeekByNumber(season.ID, 6)
	dal, _ := repo.GetTeamByCode("DAL")
	phi, _ := repo.GetTeamByCode("PHI")
	orphan := &db.Game{WeekID: week.ID, ESPNGameID: "880099", HomeTeamID: phi.ID, AwayTeamID: dal.ID,
		KickoffTime: time.Now().Add(-72 * time.Hour), Status: "scheduled"}
	if err := repo.UpsertGameByESPNID(orphan); err != nil {
		t.Fatalf("seed orphan game: %v", err)
	}

	payload := `{"week":{"number":6},"events":[` + espnEventJSON("880001", "BAL", "KC", true) + `]}`
	srv := newPayloadServer(t, &payload)
	defer srv.Close()
	client := NewClient()
	client.baseURL = srv.URL
	syncer := NewSyncer(client, repo, nil, nil, 2026)

	if _, err := syncer.SyncWeek(6); err == nil {
		t.Fatalf("expected error for pending game missing from ESPN payload")
	}
	week, _ = repo.GetWeekByNumber(season.ID, 6)
	if week.Status == "completed" {
		t.Fatalf("week must stay open while a stored game is pending and missing from ESPN")
	}

	// Admin resolves the missing game (e.g. final result entered manually).
	hs, as := 20, 10
	orphan.Status, orphan.HomeScore, orphan.AwayScore = "final", &hs, &as
	if err := repo.UpsertGameByESPNID(orphan); err != nil {
		t.Fatalf("resolve orphan: %v", err)
	}
	if _, err := syncer.SyncWeek(6); err != nil {
		t.Fatalf("unexpected error after resolving: %v", err)
	}
	week, _ = repo.GetWeekByNumber(season.ID, 6)
	if week.Status != "completed" {
		t.Fatalf("expected completed once every stored game is final, got %s", week.Status)
	}
}

type failingCalculator struct{ calls int }

func (f *failingCalculator) CalculateWeekScores(weekID int64) error {
	f.calls++
	return errors.New("simulated scoring failure")
}

// If scoring fails, the week must not be closed (it would leave the retry loop)
// and SyncWeek must report the error.
func TestSyncWeek_ScoringFailureKeepsWeekOpen(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	payload := `{"week":{"number":7},"events":[` + espnEventJSON("770001", "BAL", "KC", true) + `]}`
	srv := newPayloadServer(t, &payload)
	defer srv.Close()
	client := NewClient()
	client.baseURL = srv.URL
	calc := &failingCalculator{}
	syncer := NewSyncer(client, repo, calc, nil, 2026)

	if _, err := syncer.SyncWeek(7); err == nil {
		t.Fatalf("expected scoring error to be propagated")
	}
	if calc.calls == 0 {
		t.Fatalf("expected calculator to be invoked")
	}
	season, _ := repo.GetActiveSeason(2026)
	week, _ := repo.GetWeekByNumber(season.ID, 7)
	if week.Status == "completed" {
		t.Fatalf("week must not be completed when scoring failed")
	}
}

// An unfinished week whose kickoff window has passed must not keep itself "active"
// (GetActiveWeek prefers active weeks, which pinned Picks/Live to an old round).
func TestSyncWeek_StaleActiveWeekIsReleased(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	season, _ := repo.GetActiveSeason(2026)
	week, _ := repo.GetWeekByNumber(season.ID, 8)
	_ = repo.UpdateWeekStatus(week.ID, "active")

	past := time.Now().Add(-5 * 24 * time.Hour).UTC().Format("2006-01-02T15:04Z")
	ev := strings.Replace(espnEventJSON("660001", "BAL", "KC", false), "2026-09-13T17:00Z", past, 1)
	payload := `{"week":{"number":8},"events":[` + ev + `]}`
	srv := newPayloadServer(t, &payload)
	defer srv.Close()
	client := NewClient()
	client.baseURL = srv.URL
	syncer := NewSyncer(client, repo, nil, nil, 2026)

	_, _ = syncer.SyncWeek(8)
	week, _ = repo.GetWeekByNumber(season.ID, 8)
	if week.Status == "active" {
		t.Fatalf("stale unfinished week must not stay active after its kickoff window")
	}
	if week.Status == "completed" {
		t.Fatalf("unfinished week must not be completed")
	}
}

// A stored game that ESPN dropped and the admin cancelled is terminal: the week can close.
func TestSyncWeek_CancelledMissingGameAllowsClosure(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	season, _ := repo.GetActiveSeason(2026)
	week, _ := repo.GetWeekByNumber(season.ID, 9)
	dal, _ := repo.GetTeamByCode("DAL")
	phi, _ := repo.GetTeamByCode("PHI")
	orphan := &db.Game{WeekID: week.ID, ESPNGameID: "550099", HomeTeamID: phi.ID, AwayTeamID: dal.ID,
		KickoffTime: time.Now().Add(-72 * time.Hour), Status: "scheduled"}
	if err := repo.UpsertGameByESPNID(orphan); err != nil {
		t.Fatalf("seed orphan: %v", err)
	}

	payload := `{"week":{"number":9},"events":[` + espnEventJSON("550001", "BAL", "KC", true) + `]}`
	srv := newPayloadServer(t, &payload)
	defer srv.Close()
	client := NewClient()
	client.baseURL = srv.URL
	syncer := NewSyncer(client, repo, nil, nil, 2026)

	if _, err := syncer.SyncWeek(9); err == nil {
		t.Fatalf("expected error while the missing game is still pending")
	}
	if err := repo.UpdateGameScoreAndStatus(orphan.ID, nil, nil, db.GameStatusCancelled, "Cancelado"); err != nil {
		t.Fatalf("cancel orphan: %v", err)
	}
	if _, err := syncer.SyncWeek(9); err != nil {
		t.Fatalf("unexpected error after cancellation: %v", err)
	}
	week, _ = repo.GetWeekByNumber(season.ID, 9)
	if week.Status != "completed" {
		t.Fatalf("expected completed once the missing game is cancelled, got %s", week.Status)
	}
}

// A stored in_progress game with a kickoff days ago (ESPN no longer lists it) must not keep
// re-activating its week.
func TestSyncWeek_StaleInProgressGameDoesNotReactivateWeek(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	season, _ := repo.GetActiveSeason(2026)
	week, _ := repo.GetWeekByNumber(season.ID, 10)
	dal, _ := repo.GetTeamByCode("DAL")
	phi, _ := repo.GetTeamByCode("PHI")
	stale := &db.Game{WeekID: week.ID, ESPNGameID: "440099", HomeTeamID: phi.ID, AwayTeamID: dal.ID,
		KickoffTime: time.Now().Add(-5 * 24 * time.Hour), Status: "in_progress"}
	if err := repo.UpsertGameByESPNID(stale); err != nil {
		t.Fatalf("seed stale game: %v", err)
	}

	past := time.Now().Add(-5 * 24 * time.Hour).UTC().Format("2006-01-02T15:04Z")
	ev := strings.Replace(espnEventJSON("440001", "BAL", "KC", true), "2026-09-13T17:00Z", past, 1)
	payload := `{"week":{"number":10},"events":[` + ev + `]}`
	srv := newPayloadServer(t, &payload)
	defer srv.Close()
	client := NewClient()
	client.baseURL = srv.URL
	syncer := NewSyncer(client, repo, nil, nil, 2026)

	_, _ = syncer.SyncWeek(10)
	week, _ = repo.GetWeekByNumber(season.ID, 10)
	if week.Status == "active" {
		t.Fatalf("a stale in_progress game must not re-activate its week")
	}
	if week.Status == "completed" {
		t.Fatalf("week with an unresolved game must not complete")
	}
}

// Once the admin clears the week's only tiebreaker, the sync must not designate it again.
func TestSyncWeek_AdminClearedTiebreakerIsNotReassigned(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	payload := `{"week":{"number":11},"events":[` + espnEventJSON("330001", "BAL", "KC", false) + `]}`
	srv := newPayloadServer(t, &payload)
	defer srv.Close()
	client := NewClient()
	client.baseURL = srv.URL
	syncer := NewSyncer(client, repo, nil, nil, 2026)

	if _, err := syncer.SyncWeek(11); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	season, _ := repo.GetActiveSeason(2026)
	week, _ := repo.GetWeekByNumber(season.ID, 11)
	games, _ := repo.ListGamesByWeek(week.ID)
	if len(games) != 1 || !games[0].IsTiebreaker {
		t.Fatalf("expected the only game auto-designated as tiebreaker")
	}

	// Admin removes it (what ToggleTiebreaker persists).
	_ = repo.SetGameTiebreaker(games[0].ID, false)
	_ = repo.SetSetting(db.TiebreakerConfiguredKey(week.ID), "true")

	if _, err := syncer.SyncWeek(11); err != nil {
		t.Fatalf("second sync: %v", err)
	}
	g, _ := repo.GetGameByID(games[0].ID)
	if g.IsTiebreaker {
		t.Fatalf("sync re-designated a tiebreaker the admin removed")
	}
}
