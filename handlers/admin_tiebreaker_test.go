package handlers

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"nfl-quiniela-2026/db"
	"nfl-quiniela-2026/services/espn"
	"nfl-quiniela-2026/services/events"
	"nfl-quiniela-2026/services/notifications"
)

// Sending the desired tiebreaker state makes retries idempotent.
func TestToggleTiebreaker_DesiredStateIsIdempotent(t *testing.T) {
	repo, _, _, calculator, cleanup := setupTestApp(t)
	defer cleanup()

	subTemplatesFS, _ := fs.Sub(os.DirFS(".."), "templates")
	renderer := NewRenderer(subTemplatesFS)
	broker := events.NewBroker()
	sender := notifications.NewEmailSender("", 587, "", "", "test@test.com", "http://localhost:8080")
	syncer := espn.NewSyncer(espn.NewClient(), repo, calculator, broker, 2026)
	adminHandler := NewAdminHandler(repo, renderer, syncer, calculator, broker, notifications.NewReminderWorker(repo, sender, 2026), 2026)

	season, _ := repo.GetActiveSeason(2026)
	week, _ := repo.GetWeekByNumber(season.ID, 4)
	kc, _ := repo.GetTeamByCode("KC")
	bal, _ := repo.GetTeamByCode("BAL")
	game, err := repo.CreateManualGame(&db.Game{WeekID: week.ID, HomeTeamID: kc.ID, AwayTeamID: bal.ID, KickoffTime: time.Now().Add(24 * time.Hour), Status: "scheduled"})
	if err != nil {
		t.Fatalf("CreateManualGame: %v", err)
	}

	post := func(desired string) int {
		form := url.Values{"game_id": {strconv.FormatInt(game.ID, 10)}}
		if desired != "" {
			form.Set("is_tiebreaker", desired)
		}
		req := httptest.NewRequest(http.MethodPost, "/admin/games/toggle-tiebreaker", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rr := httptest.NewRecorder()
		adminHandler.ToggleTiebreaker(rr, req)
		return rr.Code
	}

	for i := 0; i < 2; i++ {
		if code := post("true"); code != http.StatusOK {
			t.Fatalf("attempt %d: expected 200, got %d", i+1, code)
		}
		g, _ := repo.GetGameByID(game.ID)
		if !g.IsTiebreaker {
			t.Fatalf("attempt %d: expected tiebreaker to stay true on retry", i+1)
		}
	}
	if code := post("maybe"); code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid is_tiebreaker, got %d", code)
	}
}

// ToggleTiebreaker must record that the admin configured the week's tiebreaker,
// so the ESPN sync stops auto-designating it.
func TestToggleTiebreaker_MarksWeekAsAdminConfigured(t *testing.T) {
	repo, _, _, calculator, cleanup := setupTestApp(t)
	defer cleanup()

	subTemplatesFS, _ := fs.Sub(os.DirFS(".."), "templates")
	renderer := NewRenderer(subTemplatesFS)
	broker := events.NewBroker()
	sender := notifications.NewEmailSender("", 587, "", "", "test@test.com", "http://localhost:8080")
	syncer := espn.NewSyncer(espn.NewClient(), repo, calculator, broker, 2026)
	adminHandler := NewAdminHandler(repo, renderer, syncer, calculator, broker, notifications.NewReminderWorker(repo, sender, 2026), 2026)

	season, _ := repo.GetActiveSeason(2026)
	week, _ := repo.GetWeekByNumber(season.ID, 6)
	kc, _ := repo.GetTeamByCode("KC")
	bal, _ := repo.GetTeamByCode("BAL")
	game, err := repo.CreateManualGame(&db.Game{WeekID: week.ID, HomeTeamID: kc.ID, AwayTeamID: bal.ID, KickoffTime: time.Now().Add(24 * time.Hour), Status: "scheduled", IsTiebreaker: true})
	if err != nil {
		t.Fatalf("CreateManualGame: %v", err)
	}

	form := url.Values{"game_id": {strconv.FormatInt(game.ID, 10)}, "is_tiebreaker": {"false"}}
	req := httptest.NewRequest(http.MethodPost, "/admin/games/toggle-tiebreaker", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()
	adminHandler.ToggleTiebreaker(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if v, _ := repo.GetSetting(db.TiebreakerConfiguredKey(week.ID), ""); v != "true" {
		t.Fatalf("expected week tiebreaker marked as admin-configured, got %q", v)
	}
}
