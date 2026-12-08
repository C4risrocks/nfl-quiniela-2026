package handlers

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"nfl-quiniela-2026/db"
)

func intPtr(v int) *int { return &v }

func TestPickLiveTiebreakerDiff(t *testing.T) {
	game := &db.Game{Status: "in_progress", HomeScore: intPtr(14), AwayScore: intPtr(10)}
	pick := &db.Pick{PredictedHomeScore: intPtr(20), PredictedAwayScore: intPtr(17)}
	if got := pick.LiveTiebreakerDiff(game); got != 13 {
		t.Fatalf("expected diff 13, got %d", got)
	}
	under := &db.Pick{PredictedHomeScore: intPtr(10), PredictedAwayScore: intPtr(3)}
	if got := under.LiveTiebreakerDiff(game); got != 11 {
		t.Fatalf("expected diff 11 when the current total is above the prediction, got %d", got)
	}
	if got := (&db.Pick{}).LiveTiebreakerDiff(game); got != -1 {
		t.Fatalf("expected -1 without predicted scores, got %d", got)
	}
	final := &db.Game{Status: "final", HomeScore: intPtr(14), AwayScore: intPtr(10)}
	if got := pick.LiveTiebreakerDiff(final); got != -1 {
		t.Fatalf("expected -1 for a game that is not in progress, got %d", got)
	}
	var nilPick *db.Pick
	if got := nilPick.LiveTiebreakerDiff(game); got != -1 {
		t.Fatalf("expected -1 for a nil pick, got %d", got)
	}
}

// While the MNF tiebreaker is in progress, the weekly leaderboard shows each player's live
// tiebreaker (leading team + distance to the current combined score), like the live points.
func TestLeaderboardTable_ShowsLiveTiebreaker(t *testing.T) {
	repo, _, _, calculator, cleanup := setupTestApp(t)
	defer cleanup()

	season, _ := repo.GetActiveSeason(2026)
	week, _ := repo.GetWeekByNumber(season.ID, 4)
	kc, _ := repo.GetTeamByCode("KC")
	bal, _ := repo.GetTeamByCode("BAL")
	game, err := repo.CreateManualGame(&db.Game{WeekID: week.ID, HomeTeamID: kc.ID, AwayTeamID: bal.ID,
		KickoffTime: time.Now().Add(-1 * time.Hour), Status: "scheduled", IsTiebreaker: true})
	if err != nil {
		t.Fatalf("CreateManualGame: %v", err)
	}

	mkUser := func(name string) *db.User {
		u, err := repo.CreateUser(name, name+"@test.com", "hash", "player")
		if err != nil {
			t.Fatalf("CreateUser %s: %v", name, err)
		}
		_ = repo.SetUserEmailVerified(u.ID, true)
		return u
	}
	leader := mkUser("tb_leader")
	trailer := mkUser("tb_trailer")
	_ = mkUser("tb_nopick")

	if _, err := repo.SavePick(leader.ID, game.ID, &kc.ID, intPtr(20), intPtr(17)); err != nil {
		t.Fatalf("SavePick leader: %v", err)
	}
	if _, err := repo.SavePick(trailer.ID, game.ID, &bal.ID, intPtr(10), intPtr(24)); err != nil {
		t.Fatalf("SavePick trailer: %v", err)
	}
	if err := repo.UpdateGameScoreAndStatus(game.ID, intPtr(14), intPtr(10), "in_progress", "Q3 05:00"); err != nil {
		t.Fatalf("UpdateGameScoreAndStatus: %v", err)
	}
	if err := calculator.CalculateWeekScores(week.ID); err != nil {
		t.Fatalf("CalculateWeekScores: %v", err)
	}

	subTemplatesFS, _ := fs.Sub(os.DirFS(".."), "templates")
	h := NewLeaderboardHandler(repo, NewRenderer(subTemplatesFS), 2026)
	req := httptest.NewRequest(http.MethodGet, "/leaderboard/table?mode=weekly&week=4", nil)
	rr := httptest.NewRecorder()
	h.LeaderboardTable(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	body := rr.Body.String()

	// Current total 24: leader predicted 37 (±13, KC leading), trailer predicted 34 (±10, BAL trailing).
	for _, want := range []string{"Desempate en vivo", "±13 en vivo", "±10 en vivo", "✓ Ganando", "✗ Perdiendo", "sin pronóstico MNF"} {
		if !strings.Contains(body, want) {
			t.Errorf("leaderboard missing %q", want)
		}
	}
	// Only the leader (KC leading → +10 live pts) is marked, once in the mobile card and once in the table.
	if n := strings.Count(body, "👑 Ganando en vivo"); n != 2 {
		t.Errorf("expected the live leader badge exactly twice (mobile + desktop), got %d", n)
	}
}

func TestMarkLiveLeaders(t *testing.T) {
	entry := func(id int64, name string, livePts, correct int) *db.LeaderboardEntry {
		return &db.LeaderboardEntry{UserID: id, Username: name, LiveProjectedPoints: livePts, CorrectPicks: correct,
			TiebreakerError: 999, HasLiveTiebreaker: true}
	}

	t.Run("live tiebreaker breaks a points tie", func(t *testing.T) {
		a := entry(1, "a", 30, 3)
		a.LiveTiebreakerHasPick, a.LiveTiebreakerState, a.LiveTiebreakerError = true, "winning", 12
		b := entry(2, "b", 30, 3)
		b.LiveTiebreakerHasPick, b.LiveTiebreakerState, b.LiveTiebreakerError = true, "winning", 4
		c := entry(3, "c", 30, 3)
		c.LiveTiebreakerHasPick, c.LiveTiebreakerState, c.LiveTiebreakerError = true, "losing", 0
		markLiveLeaders([]*db.LeaderboardEntry{a, b, c}, nil)
		if a.IsLiveLeader || !b.IsLiveLeader || c.IsLiveLeader {
			t.Fatalf("expected only b (winning side, closest total) to lead: a=%v b=%v c=%v", a.IsLiveLeader, b.IsLiveLeader, c.IsLiveLeader)
		}
	})

	t.Run("more live points beat a better tiebreaker", func(t *testing.T) {
		a := entry(1, "a", 40, 4)
		b := entry(2, "b", 30, 3)
		b.LiveTiebreakerHasPick, b.LiveTiebreakerState, b.LiveTiebreakerError = true, "winning", 0
		markLiveLeaders([]*db.LeaderboardEntry{a, b}, nil)
		if !a.IsLiveLeader || b.IsLiveLeader {
			t.Fatalf("points must rank before the tiebreaker")
		}
	})

	t.Run("live correct picks rank before the tiebreaker", func(t *testing.T) {
		a := entry(1, "a", 30, 2)
		b := entry(2, "b", 30, 3)
		b.LiveTiebreakerHasPick, b.LiveTiebreakerState, b.LiveTiebreakerError = true, "losing", 20
		a.LiveTiebreakerHasPick, a.LiveTiebreakerState, a.LiveTiebreakerError = true, "winning", 0
		markLiveLeaders([]*db.LeaderboardEntry{a, b}, map[int64]int{1: 2})
		if !a.IsLiveLeader || b.IsLiveLeader {
			t.Fatalf("expected a (2 final + 2 live correct) ahead of b (3 correct)")
		}
	})

	t.Run("bot never leads and exact ties share the lead", func(t *testing.T) {
		bot := entry(9, "ia_quiniela", 90, 9)
		bot.IsBot = true
		a := entry(1, "a", 20, 2)
		b := entry(2, "b", 20, 2)
		markLiveLeaders([]*db.LeaderboardEntry{bot, a, b}, nil)
		if bot.IsLiveLeader || !a.IsLiveLeader || !b.IsLiveLeader {
			t.Fatalf("expected a and b to share the lead without the bot: bot=%v a=%v b=%v", bot.IsLiveLeader, a.IsLiveLeader, b.IsLiveLeader)
		}
	})

	t.Run("no leader while nobody has points", func(t *testing.T) {
		a := entry(1, "a", 0, 0)
		markLiveLeaders([]*db.LeaderboardEntry{a}, nil)
		if a.IsLiveLeader {
			t.Fatalf("no leader expected with zero points")
		}
	})
}
