package handlers

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"nfl-quiniela-2026/db"
)

func TestSaveAllValidationAndPersistence(t *testing.T) {
	repo, _, renderer, _, cleanup := setupTestApp(t)
	defer cleanup()
	h := NewPicksHandler(repo, renderer, nil, 2026)
	user, err := repo.GetUserByUsername("admin")
	if err != nil {
		t.Fatal(err)
	}
	season, _ := repo.GetActiveSeason(2026)
	week, _ := repo.GetWeekByNumber(season.ID, 2)
	kc, _ := repo.GetTeamByCode("KC")
	bal, _ := repo.GetTeamByCode("BAL")
	create := func() *db.Game {
		game, err := repo.CreateManualGame(&db.Game{WeekID: week.ID, HomeTeamID: kc.ID, AwayTeamID: bal.ID, KickoffTime: time.Now().Add(24 * time.Hour), Status: "scheduled"})
		if err != nil {
			t.Fatal(err)
		}
		return game
	}
	first, second := create(), create()
	home := fmt.Sprintf("home_score_%d", first.ID)
	away := fmt.Sprintf("away_score_%d", first.ID)
	other := fmt.Sprintf("home_score_%d", second.ID)
	post := func(values url.Values, status int) string {
		t.Helper()
		values.Set("week_id", strconvFormat(week.ID))
		req := httptest.NewRequest("POST", "/picks/save-all", strings.NewReader(values.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-Picks-Form", "1")
		rr := httptest.NewRecorder()
		h.SaveAll(rr, req.WithContext(injectUser(req.Context(), user)))
		if rr.Code != status || (status == 204) != strings.Contains(rr.Header().Get("Location"), "saved=1") {
			t.Fatalf("status %d, want %d: %s %s", rr.Code, status, rr.Header().Get("Location"), rr.Body.String())
		}
		return rr.Body.String()
	}
	post(url.Values{home: {"99"}, away: {"0"}}, http.StatusNoContent)
	for _, bad := range []string{"100", "-1", "3.5", "abc"} {
		post(url.Values{home: {"10"}, other: {bad}}, http.StatusBadRequest)
	}
	pick, err := repo.GetUserPickForGame(user.ID, first.ID)
	if err != nil || pick == nil || pick.PredictedHomeScore == nil || *pick.PredictedHomeScore != 99 {
		t.Fatal("invalid batch changed a valid score")
	}
	post(url.Values{home: {""}}, http.StatusNoContent)
	pick, err = repo.GetUserPickForGame(user.ID, first.ID)
	if err != nil || pick == nil || pick.PredictedHomeScore != nil || pick.PredictedAwayScore == nil || *pick.PredictedAwayScore != 0 {
		t.Fatal("blank must clear only the submitted score")
	}
	if err := repo.ToggleGameLock(first.ID, true); err != nil {
		t.Fatal(err)
	}
	post(url.Values{home: {"31"}}, http.StatusConflict)
	if err := repo.ToggleGameLock(first.ID, false); err != nil {
		t.Fatal(err)
	}
	_, err = repo.GetDB().Exec(fmt.Sprintf("CREATE TRIGGER fail_pick BEFORE INSERT ON picks WHEN NEW.game_id=%d BEGIN SELECT RAISE(ABORT,'test'); END;", first.ID))
	if err != nil {
		t.Fatal(err)
	}
	post(url.Values{home: {"31"}}, http.StatusInternalServerError)
	msg := post(url.Values{home: {"31"}, other: {"17"}}, http.StatusInternalServerError)
	if !strings.Contains(msg, "Partidos guardados: 1") {
		t.Fatal(msg)
	}
	pick, err = repo.GetUserPickForGame(user.ID, second.ID)
	if err != nil || pick == nil || pick.PredictedHomeScore == nil || *pick.PredictedHomeScore != 17 {
		t.Fatal("successful row missing")
	}
}
