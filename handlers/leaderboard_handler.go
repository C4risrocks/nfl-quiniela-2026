package handlers

import (
	"net/http"
	"strconv"

	"nfl-quiniela-2026/db"
	"nfl-quiniela-2026/services/auth"
)

type LeaderboardHandler struct {
	repo       *db.Repository
	renderer   *Renderer
	seasonYear int
}

func NewLeaderboardHandler(repo *db.Repository, renderer *Renderer, seasonYear int) *LeaderboardHandler {
	return &LeaderboardHandler{
		repo:       repo,
		renderer:   renderer,
		seasonYear: seasonYear,
	}
}

func (h *LeaderboardHandler) ShowLeaderboard(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	season, err := h.repo.GetActiveSeason(h.seasonYear)
	if err != nil {
		http.Error(w, "Season not found", http.StatusInternalServerError)
		return
	}

	weeks, _ := h.repo.ListWeeks(season.ID)
	activeWeek, _ := h.repo.GetActiveWeek(season.ID)
	if activeWeek == nil && len(weeks) > 0 {
		activeWeek = weeks[0]
	}

	viewMode := r.URL.Query().Get("mode")
	if viewMode != "season" {
		viewMode = "weekly"
	}

	selectedWeekNum := 1
	if activeWeek != nil {
		selectedWeekNum = activeWeek.WeekNumber
	}
	if wStr := r.URL.Query().Get("week"); wStr != "" {
		if wn, err := strconv.Atoi(wStr); err == nil && wn >= 1 && wn <= len(weeks) {
			selectedWeekNum = wn
		}
	}

	var selectedWeek *db.Week
	for _, wk := range weeks {
		if wk.WeekNumber == selectedWeekNum {
			selectedWeek = wk
			break
		}
	}
	if selectedWeek == nil {
		selectedWeek = activeWeek
	}

	var leaderboard []*db.LeaderboardEntry
	if viewMode == "weekly" && selectedWeek != nil {
		leaderboard, _ = h.repo.GetWeeklyLeaderboard(selectedWeek.ID)
		h.enrichWithLiveProjected(selectedWeek.ID, leaderboard)
	} else {
		leaderboard, _ = h.repo.GetSeasonLeaderboard(season.ID)
	}
	h.enrichWithAchievements(leaderboard)

	scoringCfg, _ := h.repo.GetScoringConfig()

	h.renderer.RenderPage(w, "leaderboard.html", map[string]interface{}{
		"ActiveNav":     "leaderboard",
		"User":          user,
		"Weeks":         weeks,
		"SelectedWeek":  selectedWeek,
		"ActiveWeek":    activeWeek,
		"ViewMode":      viewMode,
		"Leaderboard":   leaderboard,
		"ScoringConfig": scoringCfg,
	})
}

func (h *LeaderboardHandler) LeaderboardTable(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	season, err := h.repo.GetActiveSeason(h.seasonYear)
	if err != nil {
		http.Error(w, "Season not found", http.StatusInternalServerError)
		return
	}

	viewMode := r.URL.Query().Get("mode")
	if viewMode != "season" {
		viewMode = "weekly"
	}

	activeWeek, _ := h.repo.GetActiveWeek(season.ID)

	var selectedWeek *db.Week
	var leaderboard []*db.LeaderboardEntry
	if viewMode == "weekly" {
		weekNum := 1
		if activeWeek != nil {
			weekNum = activeWeek.WeekNumber
		}
		if wStr := r.URL.Query().Get("week"); wStr != "" {
			if wn, err := strconv.Atoi(wStr); err == nil {
				weekNum = wn
			}
		}
		selectedWeek, _ = h.repo.GetWeekByNumber(season.ID, weekNum)
		if selectedWeek != nil {
			leaderboard, _ = h.repo.GetWeeklyLeaderboard(selectedWeek.ID)
			h.enrichWithLiveProjected(selectedWeek.ID, leaderboard)
		}
	} else {
		leaderboard, _ = h.repo.GetSeasonLeaderboard(season.ID)
	}
	h.enrichWithAchievements(leaderboard)

	h.renderer.RenderPartial(w, "leaderboard_table.html", map[string]interface{}{
		"Leaderboard":  leaderboard,
		"CurrentUser":  user,
		"SelectedWeek": selectedWeek,
		"ActiveWeek":   activeWeek,
		"ViewMode":     viewMode,
	})
}

func (h *LeaderboardHandler) enrichWithAchievements(entries []*db.LeaderboardEntry) {
	if len(entries) == 0 {
		return
	}
	achMap, err := h.repo.GetAllUserAchievements()
	if err != nil || achMap == nil {
		return
	}
	for _, e := range entries {
		e.Achievements = achMap[e.UserID]
	}
}

func (h *LeaderboardHandler) enrichWithLiveProjected(weekID int64, entries []*db.LeaderboardEntry) {
	games, err := h.repo.ListGamesByWeek(weekID)
	if err != nil || len(games) == 0 {
		return
	}

	var liveGames []*db.Game
	var liveTiebreaker *db.Game
	for _, g := range games {
		if g.Status == "in_progress" {
			liveGames = append(liveGames, g)
			if g.IsTiebreaker && liveTiebreaker == nil {
				liveTiebreaker = g
			}
		}
	}
	if len(liveGames) == 0 {
		return
	}

	scoringCfg, _ := h.repo.GetScoringConfig()
	winnerPts := 10
	if scoringCfg != nil && scoringCfg.WinnerPoints > 0 {
		winnerPts = scoringCfg.WinnerPoints
	}

	allPicks, err := h.repo.ListAllPicksForWeek(weekID)
	if err != nil {
		return
	}

	userPickMap := make(map[int64]map[int64]*db.Pick)
	for _, p := range allPicks {
		if userPickMap[p.UserID] == nil {
			userPickMap[p.UserID] = make(map[int64]*db.Pick)
		}
		userPickMap[p.UserID][p.GameID] = p
	}

	liveWins := make(map[int64]int, len(entries))
	for _, entry := range entries {
		entry.HasLiveGames = true
		liveBonus := 0
		userPicks := userPickMap[entry.UserID]
		for _, lg := range liveGames {
			p := userPicks[lg.ID]
			if p != nil {
				prov := p.ProvisionalWinnerCorrect(lg)
				if prov != nil && *prov {
					liveBonus += winnerPts
					liveWins[entry.UserID]++
				}
			}
		}
		entry.LiveProjectedPoints = entry.TotalPoints + liveBonus

		if liveTiebreaker != nil {
			entry.HasLiveTiebreaker = true
			if p := userPicks[liveTiebreaker.ID]; p != nil {
				if diff := p.LiveTiebreakerDiff(liveTiebreaker); diff >= 0 {
					entry.LiveTiebreakerHasPick = true
					entry.LiveTiebreakerError = diff
					switch prov := p.ProvisionalWinnerCorrect(liveTiebreaker); {
					case prov == nil:
						entry.LiveTiebreakerState = "tied"
					case *prov:
						entry.LiveTiebreakerState = "winning"
					default:
						entry.LiveTiebreakerState = "losing"
					}
				}
			}
		}
	}

	markLiveLeaders(entries, liveWins)
}

// liveStanding is a player's position if the live games ended with the current scores.
type liveStanding struct {
	points, correct int
	tbWinner        bool
	tbError         int
}

func liveStandingOf(e *db.LeaderboardEntry, liveWins map[int64]int) liveStanding {
	st := liveStanding{
		points:   e.LiveProjectedPoints,
		correct:  e.CorrectPicks + liveWins[e.UserID],
		tbWinner: e.TiebreakerWinnerCorrect,
		tbError:  e.TiebreakerError,
	}
	if e.HasLiveTiebreaker {
		st.tbWinner = e.LiveTiebreakerState == "winning"
		st.tbError = 999
		if e.LiveTiebreakerHasPick {
			st.tbError = e.LiveTiebreakerError
		}
	}
	return st
}

// better applies the official weekly ordering: points, correct picks, tiebreaker winner, tiebreaker error.
func (a liveStanding) better(b liveStanding) bool {
	if a.points != b.points {
		return a.points > b.points
	}
	if a.correct != b.correct {
		return a.correct > b.correct
	}
	if a.tbWinner != b.tbWinner {
		return a.tbWinner
	}
	return a.tbError < b.tbError
}

// markLiveLeaders flags the human player(s) at the top of the live standings. The AI bot is a
// ghost benchmark and never takes the lead; fully tied players share it.
func markLiveLeaders(entries []*db.LeaderboardEntry, liveWins map[int64]int) {
	var best *liveStanding
	for _, e := range entries {
		e.IsLiveLeader = false
		if e.IsAI() {
			continue
		}
		st := liveStandingOf(e, liveWins)
		if best == nil || st.better(*best) {
			best = &st
		}
	}
	if best == nil || best.points <= 0 {
		return
	}
	for _, e := range entries {
		if !e.IsAI() && liveStandingOf(e, liveWins) == *best {
			e.IsLiveLeader = true
		}
	}
}
