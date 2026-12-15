package handlers

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"nfl-quiniela-2026/db"
)

func TestCommunityVisibilityAcrossViews(t *testing.T) {
	repo, _, renderer, _, cleanup := setupTestApp(t)
	defer cleanup()
	season, _ := repo.GetActiveSeason(2026)
	week, _ := repo.GetWeekByNumber(season.ID, 3)
	home, _ := repo.GetTeamByCode("KC")
	away, _ := repo.GetTeamByCode("BAL")
	viewer, err := repo.CreateUser("viewer", "viewer@example.org", "hash", "player")
	if err != nil {
		t.Fatal(err)
	}
	rival, err := repo.CreateUser("rival_qa", "rival@example.org", "hash", "player")
	if err != nil {
		t.Fatal(err)
	}
	create := func(offset time.Duration) *db.Game {
		g, err := repo.CreateManualGame(&db.Game{WeekID: week.ID, HomeTeamID: home.ID, AwayTeamID: away.ID, KickoffTime: time.Now().Add(offset), Status: "scheduled"})
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	create(-time.Hour)
	g := create(24 * time.Hour)
	if _, err = repo.SavePick(rival.ID, g.ID, &away.ID, nil, nil); err != nil {
		t.Fatal(err)
	}
	h := NewPicksHandler(repo, renderer, nil, 2026)
	router := chi.NewRouter()
	router.Get("/picks/community/{gameId}", h.CommunityPicks)
	check := func(visible bool) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/picks/community/"+strconv.FormatInt(g.ID, 10), nil)
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req.WithContext(injectUser(req.Context(), viewer)))
		body := rr.Body.String()
		if rr.Code != 200 || !strings.Contains(rr.Header().Get("Cache-Control"), "no-store") ||
			strings.Contains(body, rival.Username) != visible || strings.Contains(body, "data-reveal-at") == visible {
			t.Fatalf("community visible=%v status=%d body=%s", visible, rr.Code, body)
		}
		matrix, err := repo.GetPicksMatrixForWeek(week.ID, viewer.ID)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, row := range matrix.Rows {
			if row.User.ID != rival.ID {
				continue
			}
			for _, cell := range row.Cells {
				if cell.GameID != g.ID {
					continue
				}
				found = true
				if cell.IsRevealed != visible {
					t.Fatalf("matrix visible=%v", cell.IsRevealed)
				}
			}
		}
		if !found {
			t.Fatal("missing rival cell")
		}
		duel, err := repo.GetHeadToHeadComparison(week.ID, viewer.ID, rival.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range duel.Matchups {
			if m.Game.ID == g.ID {
				if m.IsMaskedForFairPlay == visible {
					t.Fatalf("duel masked=%v", m.IsMaskedForFairPlay)
				}
				return
			}
		}
		t.Fatal("missing duel game")
	}
	check(false)
	if err := repo.SetSetting("lock_mode", "full_week"); err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := repo.SetSetting("lock_mode", "per_game"); err != nil {
		t.Fatal(err)
	}
	if err := repo.ToggleGameLock(g.ID, true); err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := repo.ToggleGameLock(g.ID, false); err != nil {
		t.Fatal(err)
	}
	check(false)
	for _, status := range []string{"in_progress", "final"} {
		if _, err := repo.GetDB().Exec("UPDATE games SET status=?,home_score=7,away_score=14 WHERE id=?", status, g.ID); err != nil {
			t.Fatal(err)
		}
		check(true)
	}
	if _, err := repo.UpdatePickFields(rival.ID, g.ID, nil, nil, nil, db.PickFields{Team: true, Home: true, Away: true}); err != nil {
		t.Fatal(err)
	}
	stats, err := repo.GetWeekCommunityStats(week.ID)
	if err != nil || stats[g.ID] == nil || stats[g.ID].TotalPicks != 0 {
		t.Fatalf("empty pick counted: %v %v", stats[g.ID], err)
	}
}
