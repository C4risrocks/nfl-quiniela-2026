package handlers

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"nfl-quiniela-2026/db"
	"nfl-quiniela-2026/services/auth"
	"nfl-quiniela-2026/services/espn"
	"nfl-quiniela-2026/services/forecasting"
)

type PicksHandler struct {
	repo       *db.Repository
	renderer   *Renderer
	syncer     *espn.Syncer
	advisor    *forecasting.AdvisorEngine
	seasonYear int
}

func NewPicksHandler(repo *db.Repository, renderer *Renderer, syncer *espn.Syncer, seasonYear int) *PicksHandler {
	return &PicksHandler{
		repo:       repo,
		renderer:   renderer,
		syncer:     syncer,
		advisor:    forecasting.NewAdvisorEngine(),
		seasonYear: seasonYear,
	}
}

func (h *PicksHandler) ShowPicks(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	season, err := h.repo.GetActiveSeason(h.seasonYear)
	if err != nil {
		http.Error(w, "Season not found", http.StatusInternalServerError)
		return
	}

	weeks, err := h.repo.ListWeeks(season.ID)
	if err != nil || len(weeks) == 0 {
		http.Error(w, "Weeks not found", http.StatusInternalServerError)
		return
	}

	// Determine selected week
	activeWeek, _ := h.repo.GetActiveWeek(season.ID)
	selectedWeekNum := 1
	if activeWeek != nil {
		selectedWeekNum = activeWeek.WeekNumber
	}
	if weekParam := r.URL.Query().Get("week"); weekParam != "" {
		if wNum, err := strconv.Atoi(weekParam); err == nil && wNum >= 1 && wNum <= len(weeks) {
			selectedWeekNum = wNum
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
		if activeWeek != nil {
			selectedWeek = activeWeek
		} else {
			selectedWeek = weeks[0]
		}
	}

	games, err := h.repo.ListGamesByWeek(selectedWeek.ID)
	if err != nil {
		http.Error(w, "Error loading games", http.StatusInternalServerError)
		return
	}

	// If no games found for this week, attempt auto-sync from ESPN on demand
	if len(games) == 0 && h.syncer != nil {
		if count, _ := h.syncer.SyncWeek(selectedWeek.WeekNumber); count > 0 {
			games, _ = h.repo.ListGamesByWeek(selectedWeek.ID)
		}
	}

	// Fetch scoring config and calculate earliest kickoff for full-week lock
	scoringCfg, _ := h.repo.GetScoringConfig()
	firstKickoff := db.FirstKickoff(games)
	isFullWeekLocked := false
	now := time.Now()
	effectiveFirstKickoff := firstKickoff
	if selectedWeek != nil && selectedWeek.WeekNumber == 1 && effectiveFirstKickoff != nil && effectiveFirstKickoff.Before(db.Week1GraceDeadline) && now.Before(db.Week1GraceDeadline) {
		effectiveFirstKickoff = &db.Week1GraceDeadline
	}
	if scoringCfg.LockMode == "full_week" && effectiveFirstKickoff != nil {
		isFullWeekLocked = now.After(*effectiveFirstKickoff) || now.Equal(*effectiveFirstKickoff)
	}

	// Fetch user's picks
	var userPicks map[int64]*db.Pick
	if user != nil {
		userPicks, _ = h.repo.GetUserPicksForWeek(user.ID, selectedWeek.ID)
	}

	picksCount := 0
	userWeeklyPts := 0
	userCorrectPicks := 0

	var weekCommunityStats map[int64]*db.GameCommunityStats
	var weekForecasts map[int64]*db.GameForecast
	var weekIntel map[int64]*db.MatchupIntel
	if selectedWeek != nil {
		weekCommunityStats, _ = h.repo.GetWeekCommunityStats(selectedWeek.ID)
		weekForecasts, _ = h.repo.GetWeekForecasts(selectedWeek.ID)
		weekIntel, _ = h.repo.GetWeekMatchupIntel(selectedWeek.ID, h.seasonYear)
	}

	for _, g := range games {
		if weekForecasts != nil {
			g.Forecast = weekForecasts[g.ID]
		}
		if weekIntel != nil {
			g.Intel = weekIntel[g.ID]
		}
		if weekCommunityStats != nil {
			if cs, exists := weekCommunityStats[g.ID]; exists && cs != nil {
				g.TotalPicks = cs.TotalPicks
				g.HomePickCount = cs.HomePicksCount
				g.AwayPickCount = cs.AwayPicksCount
			}
		}
		if userPicks != nil {
			if pick, exists := userPicks[g.ID]; exists {
				pick.InferWinnerFromScores(g)
				g.UserPick = pick
				if g.HasPickCompleted() {
					picksCount++
				}
				userWeeklyPts += pick.PointsEarned + pick.BonusPoints
				if pick.IsCorrect != nil && *pick.IsCorrect {
					userCorrectPicks++
				}
			}
		}
	}

	// Upcoming kickoff & 24h deadline countdown calculation
	upcomingKickoff, upcomingGame, _ := h.repo.GetUpcomingKickoffForWeek(selectedWeek.ID, now)
	hasUpcomingDeadline := false
	var timeUntilKickoff time.Duration
	var nextKickoffISO string
	var formattedNextKickoff string
	var closingTargetDeadline *time.Time

	if scoringCfg.LockMode == "full_week" && effectiveFirstKickoff != nil {
		closingTargetDeadline = effectiveFirstKickoff
	} else if upcomingKickoff != nil {
		closingTargetDeadline = upcomingKickoff
	}

	if closingTargetDeadline != nil {
		nextKickoffISO = closingTargetDeadline.Format(time.RFC3339)
		timeUntilKickoff = closingTargetDeadline.Sub(now)
		if timeUntilKickoff > 0 && timeUntilKickoff <= 24*time.Hour {
			hasUpcomingDeadline = true
		}
		formattedNextKickoff = h.formatKickoff(*closingTargetDeadline)
	}

	missingPicksCount := 0
	liveGamesCount := 0
	for _, g := range games {
		if g.Status == "in_progress" {
			liveGamesCount++
		}
		isLocked := g.IsGameOrWeekLocked(now, scoringCfg.LockMode, firstKickoff)
		if !isLocked && !g.HasPickCompleted() {
			missingPicksCount++
		}
	}

	featureFlags, _ := h.repo.GetFeatureFlagsMap()

	totalUsersCount := 0
	readyUsersCount := 0
	readyPercent := 0
	if summaries, err := h.repo.GetUserWeeklySummaries(selectedWeek.ID); err == nil && len(summaries) > 0 {
		totalUsersCount = len(summaries)
		for _, s := range summaries {
			if s.TotalGames > 0 && s.CompletedPicks == s.TotalGames {
				readyUsersCount++
			}
		}
		if totalUsersCount > 0 {
			readyPercent = int(math.Round(float64(readyUsersCount) * 100.0 / float64(totalUsersCount)))
		}
	}

	h.renderer.RenderPage(w, "picks.html", map[string]interface{}{
		"ActiveNav":               "picks",
		"User":                    user,
		"Weeks":                   weeks,
		"SelectedWeek":            selectedWeek,
		"ActiveWeek":              activeWeek,
		"Games":                   games,
		"LiveGamesCount":          liveGamesCount,
		"PicksCount":              picksCount,
		"UserWeeklyPoints":        userWeeklyPts,
		"UserCorrectPicks":        userCorrectPicks,
		"CurrentTime":             time.Now(),
		"ScoringConfig":           scoringCfg,
		"LockMode":                scoringCfg.LockMode,
		"FirstKickoff":            firstKickoff,
		"IsFullWeekLocked":        isFullWeekLocked,
		"JustSaved":               r.URL.Query().Get("saved") == "1",
		"MissingCount":            func() int { m, _ := strconv.Atoi(r.URL.Query().Get("missing")); return m }(),
		"IsWeek1GraceActive":      selectedWeek.WeekNumber == 1 && time.Now().Before(db.Week1GraceDeadline),
		"Week1GraceDeadline":      db.Week1GraceDeadline,
		"HasUpcomingDeadline":     hasUpcomingDeadline,
		"UpcomingKickoff":         closingTargetDeadline,
		"UpcomingGame":            upcomingGame,
		"NextKickoffISO":          nextKickoffISO,
		"FormattedNextKickoff":    formattedNextKickoff,
		"TimeUntilKickoffSeconds": int64(timeUntilKickoff.Seconds()),
		"MissingPicksCount":       missingPicksCount,
		"FeatureFlags":            featureFlags,
		"TotalUsersCount":         totalUsersCount,
		"ReadyUsersCount":         readyUsersCount,
		"ReadyPercent":            readyPercent,
	})
}

func parseScore(value string) (*int, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, true
	}
	score, err := strconv.Atoi(value)
	if err != nil || score < 0 || score > 99 {
		return nil, false
	}
	return &score, true
}

func (h *PicksHandler) SavePick(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	if user == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if !user.EmailVerified && !user.IsAdmin() && !user.IsBot() {
		w.Header().Set("HX-Trigger", `{"show-toast": {"message": "Debes verificar tu correo para ingresar pronósticos.", "type": "error"}}`)
		http.Error(w, "Correo no verificado", http.StatusForbidden)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form data", http.StatusBadRequest)
		return
	}

	gameID, err := strconv.ParseInt(r.FormValue("game_id"), 10, 64)
	if err != nil {
		http.Error(w, "Invalid game_id", http.StatusBadRequest)
		return
	}

	game, err := h.repo.GetGameByID(gameID)
	if err != nil || game == nil {
		http.Error(w, "Game not found", http.StatusNotFound)
		return
	}

	scoringCfg, _ := h.repo.GetScoringConfig()
	weekGames, _ := h.repo.ListGamesByWeek(game.WeekID)
	firstKickoff := db.FirstKickoff(weekGames)

	// Enforce lock check (per-game or full-week)
	if game.IsGameOrWeekLocked(time.Now(), scoringCfg.LockMode, firstKickoff) {
		if scoringCfg.LockMode == "full_week" {
			http.Error(w, "La jornada completa se encuentra bloqueada porque el primer partido ya inició.", http.StatusForbidden)
		} else {
			http.Error(w, "Este partido ya se encuentra bloqueado.", http.StatusForbidden)
		}
		return
	}

	var pickedTeamID *int64
	if teamStr := r.FormValue("picked_team_id"); teamStr != "" {
		if tid, err := strconv.ParseInt(teamStr, 10, 64); err == nil {
			pickedTeamID = &tid
		}
	}

	homeScore, homeOK := parseScore(r.FormValue("home_score"))
	awayScore, awayOK := parseScore(r.FormValue("away_score"))
	if !homeOK || !awayOK {
		http.Error(w, "El marcador debe ser un entero entre 0 y 99.", http.StatusBadRequest)
		return
	}

	if pickedTeamID == nil && homeScore != nil && awayScore != nil {
		if *homeScore > *awayScore {
			pickedTeamID = &game.HomeTeamID
		} else if *awayScore > *homeScore {
			pickedTeamID = &game.AwayTeamID
		}
	}

	pick, err := h.repo.UpdatePickFields(user.ID, gameID, pickedTeamID, homeScore, awayScore, db.PickFields{
		Team: pickedTeamID != nil || r.PostForm.Has("picked_team_id"), Home: r.PostForm.Has("home_score"), Away: r.PostForm.Has("away_score"),
	})
	if err != nil {
		http.Error(w, "Error saving pick", http.StatusInternalServerError)
		return
	}

	pick.InferWinnerFromScores(game)
	game.UserPick = pick
	game.Intel, _ = h.repo.GetMatchupIntel(game.ID)

	w.Header().Set("HX-Trigger", `{"show-toast": {"message": "¡Pronóstico guardado exitosamente!", "type": "success"}}`)

	// Render updated single game card partial
	h.renderer.RenderPartial(w, "game_card.html", map[string]interface{}{
		"Game":             game,
		"CurrentTime":      time.Now(),
		"FormattedKickoff": h.formatKickoff(game.KickoffTime),
		"LockMode":         scoringCfg.LockMode,
		"FirstKickoff":     firstKickoff,
		"ScoringMode":      scoringCfg.ScoringMode,
		"ScoringConfig":    scoringCfg,
		"User":             user,
	})
}

func (h *PicksHandler) SaveScore(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	if user == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if !user.EmailVerified && !user.IsAdmin() && !user.IsBot() {
		w.Header().Set("HX-Trigger", `{"show-toast": {"message": "Debes verificar tu correo para ingresar pronósticos.", "type": "error"}}`)
		http.Error(w, "Correo no verificado", http.StatusForbidden)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form data", http.StatusBadRequest)
		return
	}

	gameID, err := strconv.ParseInt(r.FormValue("game_id"), 10, 64)
	if err != nil {
		http.Error(w, "Invalid game_id", http.StatusBadRequest)
		return
	}

	game, err := h.repo.GetGameByID(gameID)
	if err != nil || game == nil {
		http.Error(w, "Game not found", http.StatusNotFound)
		return
	}

	scoringCfg, _ := h.repo.GetScoringConfig()
	weekGames, _ := h.repo.ListGamesByWeek(game.WeekID)
	firstKickoff := db.FirstKickoff(weekGames)

	// Enforce lock check
	if game.IsGameOrWeekLocked(time.Now(), scoringCfg.LockMode, firstKickoff) {
		if scoringCfg.LockMode == "full_week" {
			http.Error(w, "La jornada completa se encuentra bloqueada porque el primer partido ya inició.", http.StatusForbidden)
		} else {
			http.Error(w, "Este partido ya se encuentra bloqueado.", http.StatusForbidden)
		}
		return
	}

	homeScore, homeOK := parseScore(r.FormValue("home_score"))
	awayScore, awayOK := parseScore(r.FormValue("away_score"))
	if !homeOK || !awayOK {
		http.Error(w, "El marcador debe ser un entero entre 0 y 99.", http.StatusBadRequest)
		return
	}

	var pickedTeamID *int64
	if homeScore != nil && awayScore != nil {
		if *homeScore > *awayScore {
			pickedTeamID = &game.HomeTeamID
		} else if *awayScore > *homeScore {
			pickedTeamID = &game.AwayTeamID
		}
	}

	pick, err := h.repo.UpdatePickFields(user.ID, gameID, pickedTeamID, homeScore, awayScore, db.PickFields{
		Team: pickedTeamID != nil || r.PostForm.Has("picked_team_id"), Home: r.PostForm.Has("home_score"), Away: r.PostForm.Has("away_score"),
	})
	if err != nil {
		http.Error(w, "Error saving score", http.StatusInternalServerError)
		return
	}

	pick.InferWinnerFromScores(game)
	game.UserPick = pick
	game.Intel, _ = h.repo.GetMatchupIntel(game.ID)

	w.Header().Set("HX-Trigger", `{"show-toast": {"message": "¡Marcador guardado exitosamente!", "type": "success"}}`)

	h.renderer.RenderPartial(w, "game_card.html", map[string]interface{}{
		"Game":             game,
		"CurrentTime":      time.Now(),
		"FormattedKickoff": h.formatKickoff(game.KickoffTime),
		"LockMode":         scoringCfg.LockMode,
		"FirstKickoff":     firstKickoff,
		"ScoringMode":      scoringCfg.ScoringMode,
		"ScoringConfig":    scoringCfg,
		"User":             user,
	})
}

// SaveAll saves all submitted picks and predicted scores for a week at once
func (h *PicksHandler) SaveAll(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	if user == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if !user.EmailVerified && !user.IsAdmin() && !user.IsBot() {
		w.Header().Set("HX-Trigger", `{"show-toast": {"message": "Debes verificar tu correo para ingresar pronósticos.", "type": "error"}}`)
		http.Error(w, "Correo no verificado", http.StatusForbidden)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form data", http.StatusBadRequest)
		return
	}

	weekID, err := strconv.ParseInt(r.FormValue("week_id"), 10, 64)
	if err != nil {
		http.Error(w, "Invalid week_id", http.StatusBadRequest)
		return
	}

	week, err := h.repo.GetWeekByID(weekID)
	if err != nil || week == nil {
		http.Error(w, "Week not found", http.StatusNotFound)
		return
	}

	scoringCfg, err := h.repo.GetScoringConfig()
	if err != nil || scoringCfg == nil {
		http.Error(w, "No se pudo verificar el cierre de la jornada.", http.StatusInternalServerError)
		return
	}
	existing, err := h.repo.GetUserPicksForWeek(user.ID, weekID)
	if err != nil {
		http.Error(w, "No se pudieron comprobar tus pronósticos.", http.StatusInternalServerError)
		return
	}
	weekGames, err := h.repo.ListGamesByWeek(weekID)
	if err != nil {
		http.Error(w, "Error listing games", http.StatusInternalServerError)
		return
	}
	firstKickoff := db.FirstKickoff(weekGames)
	type change struct {
		matchup    string
		game       *db.Game
		team       *int64
		home, away *int
		fields     db.PickFields
	}
	var changes []change
	var failures []string
	open, saved, complete := 0, 0, 0
	// Validate the entire submission before writing any row.
	for _, game := range weekGames {
		id := strconv.FormatInt(game.ID, 10)
		matchup := game.AwayTeam.Code + " vs. " + game.HomeTeam.Code
		teamKey, homeKey, awayKey := "picked_team_"+id, "home_score_"+id, "away_score_"+id
		fields := db.PickFields{Team: r.PostForm.Has(teamKey), Home: r.PostForm.Has(homeKey), Away: r.PostForm.Has(awayKey)}
		locked := game.IsGameOrWeekLocked(time.Now(), scoringCfg.LockMode, firstKickoff)
		if !locked {
			open++
		}
		if !fields.Team && !fields.Home && !fields.Away {
			continue
		}
		teamStr := strings.TrimSpace(r.PostForm.Get(teamKey))
		if teamStr == "" && r.PostForm.Get(homeKey) == "" && r.PostForm.Get(awayKey) == "" && existing[game.ID] == nil {
			continue
		}
		if locked {
			failures = append(failures, matchup+": partido cerrado")
			continue
		}
		home, homeOK := parseScore(r.PostForm.Get(homeKey))
		away, awayOK := parseScore(r.PostForm.Get(awayKey))
		if !homeOK || !awayOK {
			http.Error(w, matchup+": usa marcadores enteros de 0 a 99.", http.StatusBadRequest)
			return
		}
		var team *int64
		if teamStr != "" {
			tid, err := strconv.ParseInt(teamStr, 10, 64)
			if err != nil || (tid != game.HomeTeamID && tid != game.AwayTeamID) {
				http.Error(w, "Equipo inválido en el partido "+id+".", http.StatusBadRequest)
				return
			}
			team = &tid
		} else if home != nil && away != nil && *home != *away {
			team = &game.HomeTeamID
			if *away > *home {
				team = &game.AwayTeamID
			}
			fields.Team = true
		}
		changes = append(changes, change{matchup, game, team, home, away, fields})
	}
	status := http.StatusConflict
	for _, c := range changes {
		if c.game.IsGameOrWeekLocked(time.Now(), scoringCfg.LockMode, firstKickoff) {
			failures = append(failures, c.matchup+": partido cerrado")
			continue
		}
		pick, err := h.repo.UpdatePickFields(user.ID, c.game.ID, c.team, c.home, c.away, c.fields)
		if err != nil || pick == nil {
			failures = append(failures, c.matchup+": error al guardar. Inténtalo de nuevo")
			status = http.StatusInternalServerError
			continue
		}
		saved++
		pick.InferWinnerFromScores(c.game)
		if pick.IsCompleteForGame(c.game) {
			complete++
		}
	}
	if len(failures) > 0 {
		http.Error(w, fmt.Sprintf("Partidos guardados: %d. %s.", saved, strings.Join(failures, ". ")), status)
		return
	}
	if saved == 0 {
		http.Error(w, "No hay pronósticos abiertos para guardar.", http.StatusConflict)
		return
	}
	redirectURL := fmt.Sprintf("/picks?week=%d&saved=1&missing=%d", week.WeekNumber, open-complete)
	if r.Header.Get("X-Picks-Form") == "1" {
		w.Header().Set("Location", redirectURL)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", redirectURL)
		w.WriteHeader(http.StatusOK)
		return
	}

	http.Redirect(w, r, redirectURL, http.StatusSeeOther)
}

// communityVisibility uses the same week and kickoff as the save handlers.
func communityVisibility(repo *db.Repository, game *db.Game) (bool, time.Time, error) {
	mode, err := repo.GetSetting("lock_mode", "per_game")
	if err != nil {
		return false, time.Time{}, err
	}
	var first *time.Time
	if mode == "full_week" {
		games, err := repo.ListGamesByWeek(game.WeekID)
		if err != nil {
			return false, time.Time{}, err
		}
		first = db.FirstKickoff(games)
		if first == nil {
			return false, time.Time{}, fmt.Errorf("missing kickoff for week %d", game.WeekID)
		}
	}
	return game.IsGameOrWeekLocked(time.Now(), mode, first), game.PickDeadline(mode, first), nil
}

func (h *PicksHandler) CommunityPicks(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	gameIDStr := chi.URLParam(r, "gameId")
	gameID, err := strconv.ParseInt(gameIDStr, 10, 64)
	if err != nil {
		http.Error(w, "Invalid game id", http.StatusBadRequest)
		return
	}

	game, err := h.repo.GetGameByID(gameID)
	if err != nil || game == nil {
		http.Error(w, "Game not found", http.StatusNotFound)
		return
	}

	visible, deadline, err := communityVisibility(h.repo, game)
	if err != nil {
		http.Error(w, "No se pudo verificar el cierre.", http.StatusInternalServerError)
		return
	}
	if !visible {
		h.renderer.RenderPartial(w, "community_picks.html", map[string]interface{}{
			"LockedFairPlay": true,
			"RevealAt":       deadline,
			"Game":           game,
		})
		return
	}

	picks, err := h.repo.ListPicksForGame(gameID)
	if err != nil {
		http.Error(w, "Error loading community picks", http.StatusInternalServerError)
		return
	}

	stats := db.CommunityStatsForPicks(game, picks)

	h.renderer.RenderPartial(w, "community_picks.html", map[string]interface{}{
		"Picks": picks,
		"Game":  game,
		"Stats": stats,
	})
}

// ComparePicks handles the head-to-head comparison modal between two players
func (h *PicksHandler) ComparePicks(w http.ResponseWriter, r *http.Request) {
	currentUser := auth.GetUserFromContext(r.Context())
	if currentUser == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	if !h.repo.IsFeatureAccessible("picks_compare", currentUser) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `<div class="p-6 rounded-2xl bg-zinc-950 border border-purple-500/30 text-center space-y-3"><div class="w-12 h-12 rounded-2xl bg-purple-500/20 text-purple-400 border border-purple-500/40 flex items-center justify-center mx-auto text-xl"><i class="fa-solid fa-flask"></i></div><h3 class="text-sm font-bold text-white">Duelo Cara a Cara (Beta Privada)</h3><p class="text-xs text-zinc-400">Esta función está reservada temporalmente para Beta Testers y Administradores.</p></div>`)
		return
	}

	rivalIDStr := r.URL.Query().Get("rival_id")
	rivalID, err := strconv.ParseInt(rivalIDStr, 10, 64)
	if err != nil || rivalID <= 0 {
		http.Error(w, "Invalid rival_id", http.StatusBadRequest)
		return
	}

	rival, err := h.repo.GetUserByID(rivalID)
	if err != nil || rival == nil {
		http.Error(w, "Rival not found", http.StatusNotFound)
		return
	}
	if rival.IsAdmin() {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `<div class="p-6 rounded-2xl bg-zinc-950 border border-zinc-800 text-center space-y-3"><div class="w-12 h-12 rounded-2xl bg-zinc-900 text-zinc-400 border border-zinc-800 flex items-center justify-center mx-auto text-xl"><i class="fa-solid fa-shield-halved"></i></div><h3 class="text-sm font-bold text-white">Cuenta de Administración</h3><p class="text-xs text-zinc-400">Las cuentas de administración no participan en competencias ni duelos directos.</p></div>`)
		return
	}

	weekIDStr := r.URL.Query().Get("week_id")
	var weekID int64
	if weekIDStr != "" {
		weekID, _ = strconv.ParseInt(weekIDStr, 10, 64)
	}

	if weekID <= 0 {
		season, err := h.repo.GetActiveSeason(h.seasonYear)
		if err != nil {
			http.Error(w, "Active season not found", http.StatusInternalServerError)
			return
		}
		weeks, _ := h.repo.ListWeeks(season.ID)
		if len(weeks) > 0 {
			weekID = weeks[0].ID
			for _, wk := range weeks {
				if wk.Status == "active" {
					weekID = wk.ID
					break
				}
			}
		}
	}

	comparison, err := h.repo.GetHeadToHeadComparison(weekID, currentUser.ID, rivalID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Error generating comparison: %v", err), http.StatusInternalServerError)
		return
	}

	var seasonID int64
	season, err := h.repo.GetActiveSeason(h.seasonYear)
	if err == nil && season != nil {
		seasonID = season.ID
	} else if comparison.Week != nil {
		seasonID = comparison.Week.SeasonID
	}

	seasonHistory, _ := h.repo.GetHeadToHeadSeasonHistory(currentUser.ID, rivalID, seasonID)

	h.renderer.RenderPartial(w, "head_to_head_modal.html", map[string]interface{}{
		"Comparison":    comparison,
		"CurrentUser":   currentUser,
		"SeasonHistory": seasonHistory,
	})
}

func (h *PicksHandler) formatKickoff(t time.Time) string {
	if t.IsZero() {
		return "--"
	}
	if CDMXLocation != nil {
		t = t.In(CDMXLocation)
	}
	dayAbbr := map[string]string{"Mon": "Lun", "Tue": "Mar", "Wed": "Mié", "Thu": "Jue", "Fri": "Vie", "Sat": "Sáb", "Sun": "Dom"}[t.Format("Mon")]
	monthAbbr := map[string]string{"Jan": "Ene", "Feb": "Feb", "Mar": "Mar", "Apr": "Abr", "May": "May", "Jun": "Jun", "Jul": "Jul", "Aug": "Ago", "Sep": "Sep", "Oct": "Oct", "Nov": "Nov", "Dec": "Dic"}[t.Format("Jan")]
	return dayAbbr + ", " + t.Format("2") + " " + monthAbbr + " - " + t.Format("3:04 PM")
}

// ShowPicksMatrix displays the full community picks matrix (sábana)
func (h *PicksHandler) ShowPicksMatrix(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	if !h.repo.IsFeatureAccessible("picks_matrix", user) {
		h.renderer.RenderPage(w, "beta_locked.html", map[string]interface{}{
			"ActiveNav":   "picks",
			"User":        user,
			"FeatureName": "Matriz de Pronósticos",
			"FeatureDesc": "La sábana comparativa comunitaria permite ver en una sola grilla en tiempo real los pronósticos de todos los competidores semana a semana.",
		})
		return
	}

	season, err := h.repo.GetActiveSeason(2026)
	if err != nil {
		http.Error(w, "Error loading season", http.StatusInternalServerError)
		return
	}

	weeks, err := h.repo.ListWeeks(season.ID)
	if err != nil || len(weeks) == 0 {
		http.Error(w, "No weeks found", http.StatusNotFound)
		return
	}

	activeWeek, _ := h.repo.GetActiveWeek(season.ID)
	weekNumStr := r.URL.Query().Get("week")
	var selectedWeek *db.Week
	if weekNumStr != "" {
		wn, _ := strconv.Atoi(weekNumStr)
		for _, wk := range weeks {
			if wk.WeekNumber == wn {
				selectedWeek = wk
				break
			}
		}
	}
	if selectedWeek == nil {
		if activeWeek != nil {
			selectedWeek = activeWeek
		} else {
			selectedWeek = weeks[0]
		}
	}

	var currentUserID int64 = 0
	if user != nil {
		currentUserID = user.ID
	}

	matrixData, err := h.repo.GetPicksMatrixForWeek(selectedWeek.ID, currentUserID)
	if err != nil {
		http.Error(w, "Error loading picks matrix: "+err.Error(), http.StatusInternalServerError)
		return
	}

	matrixData.User = user

	if r.Header.Get("HX-Request") == "true" || r.URL.Query().Get("partial") == "1" {
		h.renderer.RenderPartial(w, "picks_matrix_table.html", map[string]interface{}{
			"Matrix":       matrixData,
			"User":         user,
			"SelectedWeek": selectedWeek,
			"ActiveWeek":   activeWeek,
			"Weeks":        weeks,
		})
		return
	}

	h.renderer.RenderPage(w, "picks_matrix.html", map[string]interface{}{
		"ActiveNav":    "picks",
		"User":         user,
		"Matrix":       matrixData,
		"SelectedWeek": selectedWeek,
		"ActiveWeek":   activeWeek,
		"Weeks":        weeks,
	})
}

func (h *PicksHandler) PicksReadinessModal(w http.ResponseWriter, r *http.Request) {
	currentUser := auth.GetUserFromContext(r.Context())
	if currentUser == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	weekIDStr := r.URL.Query().Get("week_id")
	var weekID int64
	if weekIDStr != "" {
		weekID, _ = strconv.ParseInt(weekIDStr, 10, 64)
	}

	var selectedWeek *db.Week
	if weekID > 0 {
		selectedWeek, _ = h.repo.GetWeekByID(weekID)
	}

	if selectedWeek == nil {
		season, err := h.repo.GetActiveSeason(h.seasonYear)
		if err != nil {
			http.Error(w, "Active season not found", http.StatusInternalServerError)
			return
		}
		if activeWeek, _ := h.repo.GetActiveWeek(season.ID); activeWeek != nil {
			selectedWeek = activeWeek
		} else {
			weeks, _ := h.repo.ListWeeks(season.ID)
			if len(weeks) > 0 {
				selectedWeek = weeks[0]
			}
		}
	}

	if selectedWeek == nil {
		http.Error(w, "Week not found", http.StatusNotFound)
		return
	}

	summaries, err := h.repo.GetUserWeeklySummaries(selectedWeek.ID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Error fetching summaries: %v", err), http.StatusInternalServerError)
		return
	}

	readyCount := 0
	inProgressCount := 0
	pendingCount := 0
	totalCount := len(summaries)

	for _, s := range summaries {
		if s.TotalGames > 0 && s.CompletedPicks == s.TotalGames {
			readyCount++
		} else if s.CompletedPicks > 0 {
			inProgressCount++
		} else {
			pendingCount++
		}
	}

	readyPercent := 0
	if totalCount > 0 {
		readyPercent = int(math.Round(float64(readyCount) * 100.0 / float64(totalCount)))
	}

	h.renderer.RenderPartial(w, "picks_readiness_modal.html", map[string]interface{}{
		"Week":            selectedWeek,
		"Summaries":       summaries,
		"CurrentUser":     currentUser,
		"TotalCount":      totalCount,
		"ReadyCount":      readyCount,
		"InProgressCount": inProgressCount,
		"PendingCount":    pendingCount,
		"ReadyPercent":    readyPercent,
	})
}

func (h *PicksHandler) advisorCommunity(weekID int64, games []*db.Game, user *db.User, mode string, first *time.Time, now time.Time) map[int64]*db.GameCommunityStats {
	stats, _ := h.repo.GetWeekCommunityStats(weekID)
	for _, g := range games {
		if !user.IsAdmin() && !g.IsGameOrWeekLocked(now, mode, first) {
			delete(stats, g.ID)
		}
	}
	return stats
}

// ShowPicksAdvisor displays the AI Picks Advisor & Risk Matrix dashboard for Beta Users.
func (h *PicksHandler) ShowPicksAdvisor(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	if user == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	// Feature flag access control (Exclusive to Beta Testers & Admins)
	if !h.repo.IsFeatureAccessible("picks_advisor", user) {
		h.renderer.RenderPage(w, "beta_locked.html", map[string]interface{}{
			"ActiveNav":   "picks",
			"User":        user,
			"FeatureName": "Asistente Inteligente & Matriz de Riesgo",
			"FeatureDesc": "Herramienta analítica de optimización de pronósticos basada en valor esperado (+EV), arbitraje frente al consenso de la comunidad y simulador de escenarios para maximizar tu puntaje en la quiniela.",
		})
		return
	}

	season, err := h.repo.GetActiveSeason(h.seasonYear)
	if err != nil {
		http.Error(w, "Season not found", http.StatusInternalServerError)
		return
	}

	weeks, err := h.repo.ListWeeks(season.ID)
	if err != nil || len(weeks) == 0 {
		http.Error(w, "No weeks found", http.StatusNotFound)
		return
	}

	activeWeek, _ := h.repo.GetActiveWeek(season.ID)
	selectedWeekNum := 1
	if activeWeek != nil {
		selectedWeekNum = activeWeek.WeekNumber
	}
	if weekParam := r.URL.Query().Get("week"); weekParam != "" {
		if wNum, err := strconv.Atoi(weekParam); err == nil && wNum >= 1 && wNum <= len(weeks) {
			selectedWeekNum = wNum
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
		if activeWeek != nil {
			selectedWeek = activeWeek
		} else {
			selectedWeek = weeks[0]
		}
	}

	games, _ := h.repo.ListGamesByWeek(selectedWeek.ID)
	if len(games) == 0 && h.syncer != nil {
		if count, _ := h.syncer.SyncWeek(selectedWeek.WeekNumber); count > 0 {
			games, _ = h.repo.ListGamesByWeek(selectedWeek.ID)
		}
	}

	forecasts, _ := h.repo.GetWeekForecasts(selectedWeek.ID)
	if forecasts == nil {
		forecasts = make(map[int64]*db.GameForecast)
	}

	userPicks, _ := h.repo.GetUserPicksForWeek(user.ID, selectedWeek.ID)
	scoringCfg, _ := h.repo.GetScoringConfig()
	firstKickoff := db.FirstKickoff(games)
	now := time.Now()
	commStats := h.advisorCommunity(selectedWeek.ID, games, user, scoringCfg.LockMode, firstKickoff, now)

	presetID := r.URL.Query().Get("preset")
	if presetID == "" {
		presetID = "balanced"
	}

	overview := h.advisor.BuildWeeklyAdvisor(
		selectedWeek,
		weeks,
		games,
		forecasts,
		commStats,
		userPicks,
		scoringCfg,
		presetID,
		firstKickoff,
		now,
	)

	featureFlags, _ := h.repo.GetFeatureFlagsMap()

	data := map[string]interface{}{
		"ActiveNav":    "picks",
		"User":         user,
		"Overview":     overview,
		"SelectedWeek": selectedWeek,
		"ActiveWeek":   activeWeek,
		"Weeks":        weeks,
		"FeatureFlags": featureFlags,
		"AppliedToast": r.URL.Query().Get("applied") == "1",
	}

	if r.Header.Get("HX-Request") == "true" && r.URL.Query().Get("full") != "1" {
		h.renderer.RenderPartial(w, "picks_advisor_content.html", data)
		return
	}

	h.renderer.RenderPage(w, "picks_advisor.html", data)
}

// ApplyAdvisorPicks saves the recommendations of a selected strategy to the user's unstarted picks
func (h *PicksHandler) ApplyAdvisorPicks(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUserFromContext(r.Context())
	if user == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if !user.EmailVerified && !user.IsAdmin() && !user.IsBot() {
		w.Header().Set("HX-Trigger", `{"show-toast": {"message": "Debes verificar tu correo para ingresar pronósticos.", "type": "error"}}`)
		http.Error(w, "Correo no verificado", http.StatusForbidden)
		return
	}

	if !h.repo.IsFeatureAccessible("picks_advisor", user) {
		http.Error(w, "Feature restricted to Beta Testers", http.StatusForbidden)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form data", http.StatusBadRequest)
		return
	}

	weekIDStr := r.FormValue("week_id")
	weekID, err := strconv.ParseInt(weekIDStr, 10, 64)
	if err != nil || weekID <= 0 {
		http.Error(w, "Invalid week_id", http.StatusBadRequest)
		return
	}

	week, err := h.repo.GetWeekByID(weekID)
	if err != nil || week == nil {
		http.Error(w, "Week not found", http.StatusNotFound)
		return
	}

	presetID := r.FormValue("preset")
	if presetID == "" {
		presetID = "balanced"
	}

	games, _ := h.repo.ListGamesByWeek(week.ID)
	forecasts, _ := h.repo.GetWeekForecasts(week.ID)
	userPicks, _ := h.repo.GetUserPicksForWeek(user.ID, week.ID)
	scoringCfg, _ := h.repo.GetScoringConfig()
	firstKickoff := db.FirstKickoff(games)
	now := time.Now()
	commStats := h.advisorCommunity(week.ID, games, user, scoringCfg.LockMode, firstKickoff, now)

	overview := h.advisor.BuildWeeklyAdvisor(
		week,
		[]*db.Week{week},
		games,
		forecasts,
		commStats,
		userPicks,
		scoringCfg,
		presetID,
		firstKickoff,
		now,
	)

	appliedCount := 0
	if overview != nil && overview.ActivePreset != nil {
		for _, rec := range overview.ActivePreset.Recommendations {
			// Fair play check: only save for games that are NOT locked
			if rec.IsLocked || rec.Game == nil || rec.RecommendedWinner == nil {
				continue
			}

			winnerID := rec.RecommendedWinner.ID
			hScore := &rec.RecommendedHomeScore
			aScore := &rec.RecommendedAwayScore

			// Save pick in database
			if _, err := h.repo.SavePick(user.ID, rec.Game.ID, &winnerID, hScore, aScore); err == nil {
				appliedCount++
			}
		}
	}

	redirectURL := fmt.Sprintf("/picks/advisor?week=%d&preset=%s&applied=1&count=%d", week.WeekNumber, presetID, appliedCount)
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", redirectURL)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, redirectURL, http.StatusSeeOther)
}
