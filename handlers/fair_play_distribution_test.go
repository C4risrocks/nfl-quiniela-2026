package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"nfl-quiniela-2026/db"
)

func TestFairPlay_PickDistributionMaskedBeforeKickoff(t *testing.T) {
	repo, _, renderer, _, cleanup := setupTestApp(t)
	defer cleanup()

	p1, err := repo.CreateUser("player_reg", "p_reg@test.com", "hash1", "player")
	if err != nil {
		t.Fatalf("failed to create user: %v", err)
	}
	adminUser, err := repo.CreateUser("admin_fp_test", "admin_fp@test.com", "hash2", "admin")
	if err != nil {
		t.Fatalf("failed to create admin: %v", err)
	}

	season, _ := repo.GetActiveSeason(2026)
	week3, err := repo.GetWeekByNumber(season.ID, 3)
	if err != nil {
		t.Fatalf("failed to get week 3: %v", err)
	}

	kcTeam, _ := repo.GetTeamByCode("KC")
	balTeam, _ := repo.GetTeamByCode("BAL")
	homeScore := 28
	awayScore := 21

	futureTime := time.Now().Add(48 * time.Hour)
	game, err := repo.CreateManualGame(&db.Game{
		WeekID:       week3.ID,
		HomeTeamID:   kcTeam.ID,
		AwayTeamID:   balTeam.ID,
		KickoffTime:  futureTime,
		Status:       "scheduled",
		IsTiebreaker: false,
	})
	if err != nil {
		t.Fatalf("failed to create game: %v", err)
	}

	// Save picks to simulate community votes (e.g. 1 pick on BAL, 2 picks on KC)
	_, _ = repo.SavePick(p1.ID, game.ID, &kcTeam.ID, &homeScore, &awayScore)
	p2, _ := repo.CreateUser("p2", "p2@test.com", "h", "player")
	_, _ = repo.SavePick(p2.ID, game.ID, &kcTeam.ID, &homeScore, &awayScore)
	p3, _ := repo.CreateUser("p3", "p3@test.com", "h", "player")
	_, _ = repo.SavePick(p3.ID, game.ID, &balTeam.ID, &homeScore, &awayScore)

	// Fetch community stats and populate game
	cs, err := repo.GetGameCommunityStats(game.ID)
	if err != nil {
		t.Fatalf("failed to get community stats: %v", err)
	}
	game.TotalPicks = cs.TotalPicks
	game.HomePickCount = cs.HomePicksCount
	game.AwayPickCount = cs.AwayPicksCount
	game.HomeTeam = kcTeam
	game.AwayTeam = balTeam

	scoringCfg, _ := repo.GetScoringConfig()

	// 1. Render game_card.html for regular player BEFORE kickoff
	recPreKickoff := httptest.NewRecorder()
	renderer.RenderPartial(recPreKickoff, "game_card.html", map[string]interface{}{
		"Game":             game,
		"CurrentTime":      time.Now(),
		"FormattedKickoff": "Dom 12:00 PM",
		"LockMode":         scoringCfg.LockMode,
		"FirstKickoff":     &futureTime,
		"ScoringMode":      scoringCfg.ScoringMode,
		"ScoringConfig":    scoringCfg,
		"User":             p1,
	})
	htmlPreKickoff := recPreKickoff.Body.String()

	// Must contain the Fair Play shield for pick distribution
	if !strings.Contains(htmlPreKickoff, "Distribución de picks oculta hasta el kickoff") {
		t.Errorf("expected Fair Play shield message for distribution before kickoff")
	}

	// Must NOT contain visible percentages (e.g. "67%" or "33%") in the breakdown
	if strings.Contains(htmlPreKickoff, "votos comunidad") {
		t.Errorf("expected breakdown bar with 'votos comunidad' to be hidden before kickoff")
	}

	// Buttons must not expose data-is-community-fav="true" before kickoff
	if strings.Contains(htmlPreKickoff, `data-is-community-fav="true"`) {
		t.Errorf("data-is-community-fav should NOT be true before kickoff for regular user")
	}

	// 2. Render game_card.html for admin user BEFORE kickoff (admin auditing)
	recAdmin := httptest.NewRecorder()
	renderer.RenderPartial(recAdmin, "game_card.html", map[string]interface{}{
		"Game":             game,
		"CurrentTime":      time.Now(),
		"FormattedKickoff": "Dom 12:00 PM",
		"LockMode":         scoringCfg.LockMode,
		"FirstKickoff":     &futureTime,
		"ScoringMode":      scoringCfg.ScoringMode,
		"ScoringConfig":    scoringCfg,
		"User":             adminUser,
	})
	htmlAdmin := recAdmin.Body.String()

	// Admin CAN see the community votes breakdown
	if !strings.Contains(htmlAdmin, "votos comunidad") {
		t.Errorf("expected admin to see community distribution breakdown before kickoff")
	}
	if strings.Contains(htmlAdmin, "Distribución de picks oculta hasta el kickoff") {
		t.Errorf("expected admin to NOT see distribution Fair Play shield")
	}

	// 3. Now simulate game is LOCKED (past kickoff) for regular player
	pastTime := time.Now().Add(-1 * time.Hour)
	game.KickoffTime = pastTime
	game.Status = "in_progress"

	recLocked := httptest.NewRecorder()
	renderer.RenderPartial(recLocked, "game_card.html", map[string]interface{}{
		"Game":             game,
		"CurrentTime":      time.Now(),
		"FormattedKickoff": "Dom 12:00 PM",
		"LockMode":         scoringCfg.LockMode,
		"FirstKickoff":     &pastTime,
		"ScoringMode":      scoringCfg.ScoringMode,
		"ScoringConfig":    scoringCfg,
		"User":             p1,
	})
	htmlLocked := recLocked.Body.String()

	// Must reveal breakdown bar once locked
	if !strings.Contains(htmlLocked, "votos comunidad") {
		t.Errorf("expected locked game to reveal community breakdown bar")
	}
	if strings.Contains(htmlLocked, "Distribución de picks oculta hasta el kickoff") {
		t.Errorf("expected locked game to NOT show distribution Fair Play shield")
	}
	if !strings.Contains(htmlLocked, `data-is-community-fav="true"`) {
		t.Errorf("expected community favorite button attribute once locked")
	}
}

func TestLiveHandler_FairPlayMasksDistributionInWhatIfAndLive(t *testing.T) {
	repo, _, renderer, _, cleanup := setupTestApp(t)
	defer cleanup()

	p1, err := repo.CreateUser("live_player", "lp@test.com", "hash", "player")
	if err != nil {
		t.Fatalf("failed to create user: %v", err)
	}

	season, _ := repo.GetActiveSeason(2026)
	week3, err := repo.GetWeekByNumber(season.ID, 3)
	if err != nil {
		t.Fatalf("failed to get week 3: %v", err)
	}

	kcTeam, _ := repo.GetTeamByCode("KC")
	balTeam, _ := repo.GetTeamByCode("BAL")
	homeScore := 24
	awayScore := 17

	futureTime := time.Now().Add(24 * time.Hour)
	game, err := repo.CreateManualGame(&db.Game{
		WeekID:       week3.ID,
		HomeTeamID:   kcTeam.ID,
		AwayTeamID:   balTeam.ID,
		KickoffTime:  futureTime,
		Status:       "scheduled",
		IsTiebreaker: true,
	})
	if err != nil {
		t.Fatalf("failed to create game: %v", err)
	}

	_, _ = repo.SavePick(p1.ID, game.ID, &kcTeam.ID, &homeScore, &awayScore)

	liveHandler := NewLiveHandler(repo, renderer, nil, 2026)

	req := httptest.NewRequest(http.MethodGet, "/live?week=3", nil)
	req = req.WithContext(injectUser(req.Context(), p1))
	rr := httptest.NewRecorder()

	liveHandler.ShowLive(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rr.Code)
	}

	body := rr.Body.String()

	// In What-If JSON payload embedded in the page, unlocked games must have away_pick_pct:0 and home_pick_pct:0
	if strings.Contains(body, `"away_pick_pct":100`) || strings.Contains(body, `"home_pick_pct":100`) {
		t.Errorf("WhatIf JSON leaked 100%% pick percentages for unlocked game before kickoff")
	}

	// In the HTML for featured game picks tab before kickoff:
	// Should show Fair Play shield for distribution
	if !strings.Contains(body, "Distribución de picks oculta hasta el kickoff") {
		t.Errorf("expected live center featured game to show distribution Fair Play shield before kickoff")
	}
}
