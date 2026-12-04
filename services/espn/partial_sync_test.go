package espn

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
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
