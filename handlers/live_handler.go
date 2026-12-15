package handlers

import (
	"encoding/json"
	"html/template"
	"net/http"
	"sort"
	"strconv"
	"time"

	"nfl-quiniela-2026/db"
	"nfl-quiniela-2026/services/auth"
	"nfl-quiniela-2026/services/espn"
	"nfl-quiniela-2026/services/scoring"

	"github.com/go-chi/chi/v5"
)

type LiveHandler struct {
	repo       *db.Repository
	renderer   *Renderer
	syncer     *espn.Syncer
	seasonYear int
	espnClient *espn.Client
}

func NewLiveHandler(repo *db.Repository, renderer *Renderer, syncer *espn.Syncer, seasonYear int) *LiveHandler {
	return &LiveHandler{
		repo:       repo,
		renderer:   renderer,
		syncer:     syncer,
		seasonYear: seasonYear,
		espnClient: espn.NewClient(),
	}
}

type WhatIfGame struct {
	ID              int64  `json:"id"`
	AwayID          int64  `json:"away_id"`
	AwayCode        string `json:"away_code"`
	AwayName        string `json:"away_name"`
	AwayLogo        string `json:"away_logo"`
	HomeID          int64  `json:"home_id"`
	HomeCode        string `json:"home_code"`
	HomeName        string `json:"home_name"`
	HomeLogo        string `json:"home_logo"`
	Status          string `json:"status"`
	StatusDetail    string `json:"status_detail"`
	AwayScore       int    `json:"away_score"`
	HomeScore       int    `json:"home_score"`
	IsLocked        bool   `json:"is_locked"`
	UserPickedID    int64  `json:"user_picked_id"`
	ConsensusID     int64  `json:"consensus_id"`
	CurrentWinnerID int64  `json:"current_winner_id"`
	AwayPickPercent int    `json:"away_pick_pct"`
	HomePickPercent int    `json:"home_pick_pct"`
}

type WhatIfSeasonInfo struct {
	SeasonID             int64 `json:"season_id"`
	CurrentWeekNumber    int   `json:"current_week_number"`
	TotalSeasonWeeks     int   `json:"total_season_weeks"`
	RemainingSeasonGames int   `json:"remaining_season_games"`
	IsSeasonActive       bool  `json:"is_season_active"`
}

type WhatIfUser struct {
	UserID            int64           `json:"user_id"`
	Username          string          `json:"username"`
	AvatarURL         string          `json:"avatar_url"`
	IsCurrent         bool            `json:"is_current"`
	BasePoints        int             `json:"base_points"`
	CurrentPoints     int             `json:"current_points"`
	SeasonPriorPoints int             `json:"season_prior_points"`
	SeasonTotalPoints int             `json:"season_total_points"`
	SeasonRank        int             `json:"season_rank"`
	Picks             map[int64]int64 `json:"picks"`
}

type WhatIfPayload struct {
	Games         []WhatIfGame     `json:"games"`
	Users         []WhatIfUser     `json:"users"`
	CurrentUserID int64            `json:"current_user_id"`
	SeasonInfo    WhatIfSeasonInfo `json:"season_info"`
	PointsPerWin  int              `json:"points_per_win"`
}

type LiveViewData struct {
	ActiveNav             string
	User                  *db.User
	Season                *db.Season
	Weeks                 []*db.Week
	SelectedWeek          *db.Week
	ActiveWeek            *db.Week
	Games                 []*db.Game
	FeaturedGame          *db.Game
	FeaturedGameLocked    bool
	FeaturedStats         *db.GameCommunityStats
	FeaturedPicks         []*db.Pick
	FeaturedSummary       *db.GameDetailedSummary
	LiveGamesCount        int
	FinalGamesCount       int
	UpcomingGamesCount    int
	UserConfirmedPoints   int
	UserProvisionalPts    int
	UserLeadingGamesCount int
	CurrentTime           time.Time
	FirstKickoff          *time.Time
	LockMode              string
	WhatIfJSON            template.JS
	FeatureFlags          map[string]*db.FeatureFlag
}

func (h *LiveHandler) buildLiveData(r *http.Request) (*LiveViewData, error) {
	currentUser := auth.GetUserFromContext(r.Context())

	season, err := h.repo.GetActiveSeason(h.seasonYear)
	if err != nil {
		return nil, err
	}

	weeks, err := h.repo.ListWeeks(season.ID)
	if err != nil {
		return nil, err
	}

	// Select requested week or default to first active / scheduled week
	var selectedWeek *db.Week
	weekParam := r.URL.Query().Get("week")
	if weekParam != "" {
		if wNum, err := strconv.Atoi(weekParam); err == nil {
			for _, w := range weeks {
				if w.WeekNumber == wNum {
					selectedWeek = w
					break
				}
			}
		}
	}

	activeWeek, _ := h.repo.GetActiveWeek(season.ID)
	if selectedWeek == nil {
		if activeWeek != nil {
			selectedWeek = activeWeek
		} else if len(weeks) > 0 {
			selectedWeek = weeks[0]
		}
	}

	scoringCfg, _ := h.repo.GetScoringConfig()
	lockMode := "per_game"
	if scoringCfg != nil {
		lockMode = scoringCfg.LockMode
	}

	var games []*db.Game
	if selectedWeek != nil {
		games, _ = h.repo.ListGamesByWeek(selectedWeek.ID)
	}

	// If no games found for this week, attempt auto-sync from ESPN on demand
	if len(games) == 0 && h.syncer != nil && selectedWeek != nil {
		if count, _ := h.syncer.SyncWeek(selectedWeek.WeekNumber); count > 0 {
			games, _ = h.repo.ListGamesByWeek(selectedWeek.ID)
		}
	}

	// Load user picks if logged in
	userPicksMap := make(map[int64]*db.Pick)
	if currentUser != nil && selectedWeek != nil {
		picks, _ := h.repo.GetUserPicksForWeek(currentUser.ID, selectedWeek.ID)
		for _, p := range picks {
			userPicksMap[p.GameID] = p
		}
	}

	var liveCount, finalCount, upcomingCount int
	var confirmedPoints, provisionalPoints, leadingGamesCount int

	winnerPts := 10
	exactBonus := 0
	marginBonus := 0
	scoringMode := "weighted"
	if scoringCfg != nil {
		if scoringCfg.WinnerPoints > 0 {
			winnerPts = scoringCfg.WinnerPoints
		}
		exactBonus = scoringCfg.ExactScoreBonus
		marginBonus = scoringCfg.ExactMarginBonus
		if scoringCfg.ScoringMode != "" {
			scoringMode = scoringCfg.ScoringMode
		}
	}

	weekNum := 1
	if selectedWeek != nil {
		weekNum = selectedWeek.WeekNumber
	}
	mult := scoring.GetPlayoffMultiplier(weekNum)

	var weekCommunityStats map[int64]*db.GameCommunityStats
	var weekForecasts map[int64]*db.GameForecast
	if selectedWeek != nil {
		weekCommunityStats, _ = h.repo.GetWeekCommunityStats(selectedWeek.ID)
		weekForecasts, _ = h.repo.GetWeekForecasts(selectedWeek.ID)
	}

	for _, g := range games {
		if p, ok := userPicksMap[g.ID]; ok {
			g.UserPick = p
		}

		if weekForecasts != nil {
			g.Forecast = weekForecasts[g.ID]
		}

		// Community pick counts
		if weekCommunityStats != nil {
			if stats, ok := weekCommunityStats[g.ID]; ok && stats != nil {
				g.HomePickCount = stats.HomePicksCount
				g.AwayPickCount = stats.AwayPicksCount
				g.TotalPicks = stats.TotalPicks
			}
		}

	}

	// Select featured game for Matchcast
	var featuredGame *db.Game

	// 0. Did the user request a specific game via query param?
	if reqIDStr := r.URL.Query().Get("game_id"); reqIDStr != "" {
		if reqID, err := strconv.ParseInt(reqIDStr, 10, 64); err == nil {
			for _, g := range games {
				if g.ID == reqID {
					featuredGame = g
					break
				}
			}
		}
	}

	// 1. First in_progress game
	if featuredGame == nil {
		for _, g := range games {
			if g.Status == "in_progress" {
				featuredGame = g
				break
			}
		}
	}
	// 2. Otherwise, first tiebreaker game
	if featuredGame == nil {
		for _, g := range games {
			if g.IsTiebreaker {
				featuredGame = g
				break
			}
		}
	}
	// 3. Otherwise, upcoming game closest to current time
	if featuredGame == nil {
		for _, g := range games {
			if g.Status != "final" {
				featuredGame = g
				break
			}
		}
	}
	// 4. Default to first game
	if featuredGame == nil && len(games) > 0 {
		featuredGame = games[0]
	}

	var featuredSummary *db.GameDetailedSummary
	if featuredGame != nil {
		// Fetch full boxscore, player stats and scoring plays if ESPNGameID exists
		if (featuredGame.Status == "in_progress" || featuredGame.Status == "scheduled") && featuredGame.ESPNGameID != "" {
			if summary, err := h.espnClient.FetchGameSummary(featuredGame.ESPNGameID); err == nil && summary != nil && (summary.HasStats || summary.HasPlayerStats || len(summary.ScoringPlays) > 0 || summary.HasDrives || summary.StatusDetail != "" || summary.AwayScore != nil) {
				featuredSummary = summary
				if b, err := json.Marshal(summary); err == nil {
					_ = h.repo.UpdateGameLiveStatsWithStatus(featuredGame.ID, string(b), summary.HomeScore, summary.AwayScore, summary.StatusDetail, summary.Linescores, summary.GameStatus)
					featuredGame.StatsJSON = string(b)
				}
				if summary.AwayScore != nil {
					featuredGame.AwayScore = summary.AwayScore
				}
				if summary.HomeScore != nil {
					featuredGame.HomeScore = summary.HomeScore
				}
				if summary.StatusDetail != "" {
					featuredGame.StatusDetail = summary.StatusDetail
				}
				if summary.Linescores != "" {
					featuredGame.Linescores = summary.Linescores
				}
				if summary.GameStatus != "" {
					featuredGame.Status = summary.GameStatus
				}
			}
		}

		if featuredSummary == nil {
			if featuredGame.StatsJSON != "" {
				featuredSummary = featuredGame.DetailedSummary()
			}
			if (featuredSummary == nil || !featuredSummary.HasStats) && featuredGame.ESPNGameID != "" {
				if summary, err := h.espnClient.FetchGameSummary(featuredGame.ESPNGameID); err == nil && summary != nil && (summary.HasStats || summary.HasPlayerStats || len(summary.ScoringPlays) > 0 || summary.HasDrives || summary.HasWinProb) {
					featuredSummary = summary
					if b, err := json.Marshal(summary); err == nil {
						_ = h.repo.UpdateGameStatsJSON(featuredGame.ID, string(b))
						featuredGame.StatsJSON = string(b)
					}
				}
			}
			if (featuredSummary == nil || !featuredSummary.HasStats) && (featuredGame.Status == "in_progress" || featuredGame.Status == "final") {
				featuredSummary = espn.GenerateRealisticSummary(featuredGame)
				if featuredSummary != nil {
					if b, err := json.Marshal(featuredSummary); err == nil {
						if featuredGame.Status == "in_progress" {
							_ = h.repo.UpdateGameLiveStats(featuredGame.ID, string(b), featuredGame.HomeScore, featuredGame.AwayScore, featuredGame.StatusDetail, featuredGame.Linescores)
						} else {
							_ = h.repo.UpdateGameStatsJSON(featuredGame.ID, string(b))
						}
						featuredGame.StatsJSON = string(b)
					}
				}
			} else if featuredSummary != nil && !featuredSummary.HasWinProb && (featuredGame.Status == "in_progress" || featuredGame.Status == "final") {
				fb := espn.GenerateRealisticSummary(featuredGame)
				if fb != nil {
					featuredSummary.WinProbability = fb.WinProbability
					featuredSummary.CurrentHomeWinPct = fb.CurrentHomeWinPct
					featuredSummary.CurrentAwayWinPct = fb.CurrentAwayWinPct
					featuredSummary.HasWinProb = fb.HasWinProb
					if !featuredSummary.HasLeaders {
						featuredSummary.Leaders = fb.Leaders
						featuredSummary.HasLeaders = fb.HasLeaders
					}
					if featuredSummary.VenueInfo == nil {
						featuredSummary.VenueInfo = fb.VenueInfo
					}
				}
			}
		}
	}

	// ESPN may have changed the featured score or status in this request.
	// Evaluate points, visibility and the simulator from the same snapshot.
	now := time.Now()
	for _, g := range games {
		switch g.Status {
		case "in_progress":
			liveCount++
			if g.UserPick != nil && g.UserPick.IsProvisionalWinner(g) {
				leadingGamesCount++
				provisionalPoints += winnerPts * mult
				if scoringMode == "weighted" && g.UserPick.PredictedHomeScore != nil && g.UserPick.PredictedAwayScore != nil && g.HomeScore != nil && g.AwayScore != nil {
					if *g.UserPick.PredictedHomeScore == *g.HomeScore && *g.UserPick.PredictedAwayScore == *g.AwayScore {
						provisionalPoints += exactBonus * mult
					}
					if (*g.UserPick.PredictedHomeScore - *g.UserPick.PredictedAwayScore) == (*g.HomeScore - *g.AwayScore) {
						provisionalPoints += marginBonus * mult
					}
				}
			}
		case "final":
			finalCount++
			if g.UserPick != nil && g.UserPick.HasCorrectWinner() {
				confirmedPoints += g.UserPick.TotalPoints()
			}
		default:
			upcomingCount++
		}
	}

	firstKickoff := db.FirstKickoff(games)
	featuredGameLocked := false
	if featuredGame != nil {
		featuredGameLocked = featuredGame.IsGameOrWeekLocked(now, lockMode, firstKickoff)
	}

	var featuredStats *db.GameCommunityStats
	var featuredPicks []*db.Pick
	if featuredGame != nil {
		featuredPicks, err = h.repo.ListPicksForGame(featuredGame.ID)
		if err != nil {
			return nil, err
		}
		if featuredGameLocked || (currentUser != nil && currentUser.IsAdmin()) {
			featuredStats = db.CommunityStatsForPicks(featuredGame, featuredPicks)
		}
		if !featuredGameLocked {
			for _, p := range featuredPicks {
				if currentUser == nil || p.UserID != currentUser.ID {
					p.PickedTeamID, p.PredictedHomeScore, p.PredictedAwayScore = nil, nil, nil
					p.TeamCode = ""
				}
			}
		}
		// Sort picks alphabetically by username
		sort.Slice(featuredPicks, func(i, j int) bool {
			if featuredPicks[i].User == nil || featuredPicks[j].User == nil {
				return false
			}
			return featuredPicks[i].User.Username < featuredPicks[j].User.Username
		})

	}

	// ----------------------------------------------------
	// Build What-If Simulation Payload
	// ----------------------------------------------------
	whatIfGames := make([]WhatIfGame, 0, len(games))
	gameLockedMap := make(map[int64]bool)
	gameFinalWinnerMap := make(map[int64]int64)
	gameLiveLeaderMap := make(map[int64]int64)

	for _, g := range games {
		isLocked := g.IsGameOrWeekLocked(now, lockMode, firstKickoff)
		gameLockedMap[g.ID] = isLocked

		var currentWinnerID int64
		var awayScoreVal, homeScoreVal int
		if g.AwayScore != nil {
			awayScoreVal = *g.AwayScore
		}
		if g.HomeScore != nil {
			homeScoreVal = *g.HomeScore
		}

		if g.Status == "final" {
			if awayScoreVal > homeScoreVal {
				currentWinnerID = g.AwayTeamID
				gameFinalWinnerMap[g.ID] = g.AwayTeamID
			} else if homeScoreVal > awayScoreVal {
				currentWinnerID = g.HomeTeamID
				gameFinalWinnerMap[g.ID] = g.HomeTeamID
			}
		} else if g.Status == "in_progress" {
			if awayScoreVal > homeScoreVal {
				currentWinnerID = g.AwayTeamID
				gameLiveLeaderMap[g.ID] = g.AwayTeamID
			} else if homeScoreVal > awayScoreVal {
				currentWinnerID = g.HomeTeamID
				gameLiveLeaderMap[g.ID] = g.HomeTeamID
			}
		}

		var consensusID int64 = g.HomeTeamID
		if g.AwayPickCount > g.HomePickCount {
			consensusID = g.AwayTeamID
		}

		var userPickedID int64
		if g.UserPick != nil && g.UserPick.PickedTeamID != nil {
			userPickedID = *g.UserPick.PickedTeamID
		}

		var awayCode, awayName, awayLogo string
		if g.AwayTeam != nil {
			awayCode = g.AwayTeam.Code
			awayName = g.AwayTeam.Name
			awayLogo = g.AwayTeam.LogoURL
		}
		var homeCode, homeName, homeLogo string
		if g.HomeTeam != nil {
			homeCode = g.HomeTeam.Code
			homeName = g.HomeTeam.Name
			homeLogo = g.HomeTeam.LogoURL
		}

		whatIfAwayPct := g.AwayPickPercent()
		whatIfHomePct := g.HomePickPercent()
		whatIfConsensusID := consensusID

		// Fair play: mask community pick distributions for games that haven't reached kickoff
		if !isLocked && (currentUser == nil || !currentUser.IsAdmin()) {
			whatIfAwayPct = 0
			whatIfHomePct = 0
			whatIfConsensusID = 0
		}

		whatIfGames = append(whatIfGames, WhatIfGame{
			ID:              g.ID,
			AwayID:          g.AwayTeamID,
			AwayCode:        awayCode,
			AwayName:        awayName,
			AwayLogo:        awayLogo,
			HomeID:          g.HomeTeamID,
			HomeCode:        homeCode,
			HomeName:        homeName,
			HomeLogo:        homeLogo,
			Status:          g.Status,
			StatusDetail:    g.StatusDetail,
			AwayScore:       awayScoreVal,
			HomeScore:       homeScoreVal,
			IsLocked:        isLocked,
			UserPickedID:    userPickedID,
			ConsensusID:     whatIfConsensusID,
			CurrentWinnerID: currentWinnerID,
			AwayPickPercent: whatIfAwayPct,
			HomePickPercent: whatIfHomePct,
		})
	}

	var currentUserID int64
	if currentUser != nil {
		currentUserID = currentUser.ID
	}

	var whatIfUsers []WhatIfUser
	var seasonInfo WhatIfSeasonInfo
	if selectedWeek != nil && season != nil {
		allUserPicks, _ := h.repo.GetAllUsersPicksForWeek(selectedWeek.ID)
		userSeen := make(map[int64]bool)

		// 1. Fetch prior season points and current season standings
		priorSeasonPtsMap, _ := h.repo.GetUserSeasonPriorPoints(season.ID, selectedWeek.WeekNumber)
		seasonEntries, _ := h.repo.GetSeasonLeaderboard(season.ID)
		seasonRankMap := make(map[int64]int)
		for _, se := range seasonEntries {
			if se != nil && !se.IsBot {
				seasonRankMap[se.UserID] = se.Rank
			}
		}

		// 2. Count remaining games in future regular season weeks
		futureGames, _ := h.repo.CountFutureSeasonGames(season.ID, selectedWeek.WeekNumber)
		if futureGames == 0 && selectedWeek.WeekNumber < 18 {
			futureGames = (18 - selectedWeek.WeekNumber) * 16
		}

		seasonInfo = WhatIfSeasonInfo{
			SeasonID:             season.ID,
			CurrentWeekNumber:    selectedWeek.WeekNumber,
			TotalSeasonWeeks:     18,
			RemainingSeasonGames: futureGames,
			IsSeasonActive:       true,
		}

		ptsPerWin := winnerPts * mult
		for _, up := range allUserPicks {
			userSeen[up.UserID] = true
			isCurrent := up.UserID == currentUserID
			basePts := 0
			currentPts := 0
			filteredPicks := make(map[int64]int64)

			for gID, pickedTeamID := range up.Picks {
				if winTeam, ok := gameFinalWinnerMap[gID]; ok && winTeam == pickedTeamID {
					basePts += ptsPerWin
					currentPts += ptsPerWin
				}
				if leadTeam, ok := gameLiveLeaderMap[gID]; ok && leadTeam == pickedTeamID {
					currentPts += ptsPerWin
				}
				if gameLockedMap[gID] || isCurrent {
					filteredPicks[gID] = pickedTeamID
				}
			}

			priorPts := 0
			if priorSeasonPtsMap != nil {
				priorPts = priorSeasonPtsMap[up.UserID]
			}
			sRank := seasonRankMap[up.UserID]
			if sRank <= 0 {
				sRank = len(seasonEntries)
			}

			whatIfUsers = append(whatIfUsers, WhatIfUser{
				UserID:            up.UserID,
				Username:          up.Username,
				AvatarURL:         up.AvatarURL,
				IsCurrent:         isCurrent,
				BasePoints:        basePts,
				CurrentPoints:     currentPts,
				SeasonPriorPoints: priorPts,
				SeasonTotalPoints: priorPts + currentPts,
				SeasonRank:        sRank,
				Picks:             filteredPicks,
			})
		}

		if currentUser != nil && !userSeen[currentUser.ID] {
			priorPts := 0
			if priorSeasonPtsMap != nil {
				priorPts = priorSeasonPtsMap[currentUser.ID]
			}
			sRank := seasonRankMap[currentUser.ID]
			if sRank <= 0 {
				sRank = len(seasonEntries) + 1
			}

			whatIfUsers = append(whatIfUsers, WhatIfUser{
				UserID:            currentUser.ID,
				Username:          currentUser.Username,
				AvatarURL:         currentUser.AvatarURL,
				IsCurrent:         true,
				BasePoints:        0,
				CurrentPoints:     0,
				SeasonPriorPoints: priorPts,
				SeasonTotalPoints: priorPts,
				SeasonRank:        sRank,
				Picks:             make(map[int64]int64),
			})
		}
	}

	payload := WhatIfPayload{
		Games:         whatIfGames,
		Users:         whatIfUsers,
		CurrentUserID: currentUserID,
		SeasonInfo:    seasonInfo,
		PointsPerWin:  winnerPts * mult,
	}

	var whatIfJSON template.JS
	if jsonBytes, err := json.Marshal(payload); err == nil {
		whatIfJSON = template.JS(jsonBytes)
	}

	featureFlags, _ := h.repo.GetFeatureFlagsMap()

	return &LiveViewData{
		ActiveNav:             "live",
		User:                  currentUser,
		Season:                season,
		Weeks:                 weeks,
		SelectedWeek:          selectedWeek,
		ActiveWeek:            activeWeek,
		Games:                 games,
		FeaturedGame:          featuredGame,
		FeaturedGameLocked:    featuredGameLocked,
		FeaturedStats:         featuredStats,
		FeaturedPicks:         featuredPicks,
		FeaturedSummary:       featuredSummary,
		LiveGamesCount:        liveCount,
		FinalGamesCount:       finalCount,
		UpcomingGamesCount:    upcomingCount,
		UserConfirmedPoints:   confirmedPoints,
		UserProvisionalPts:    provisionalPoints,
		UserLeadingGamesCount: leadingGamesCount,
		CurrentTime:           now,
		FirstKickoff:          firstKickoff,
		LockMode:              lockMode,
		WhatIfJSON:            whatIfJSON,
		FeatureFlags:          featureFlags,
	}, nil
}

func (h *LiveHandler) ShowLive(w http.ResponseWriter, r *http.Request) {
	data, err := h.buildLiveData(r)
	if err != nil {
		http.Error(w, "Error cargando Game Center en vivo", http.StatusInternalServerError)
		return
	}

	h.renderer.RenderPage(w, "live.html", data)
}

func (h *LiveHandler) LiveContent(w http.ResponseWriter, r *http.Request) {
	data, err := h.buildLiveData(r)
	if err != nil {
		http.Error(w, "Error actualizando Game Center", http.StatusInternalServerError)
		return
	}

	h.renderer.RenderPartial(w, "live_content.html", data)
}

type GameStatsModalData struct {
	Game       *db.Game
	Summary    *db.GameDetailedSummary
	User       *db.User
	ActiveTab  string
	PlayerTeam string
	PlayerCat  string
}

func (h *LiveHandler) GameStatsModal(w http.ResponseWriter, r *http.Request) {
	currentUser := auth.GetUserFromContext(r.Context())
	gameIDStr := chi.URLParam(r, "gameId")
	gameID, err := strconv.ParseInt(gameIDStr, 10, 64)
	if err != nil {
		http.Error(w, "ID de partido inválido", http.StatusBadRequest)
		return
	}

	game, err := h.repo.GetGameByID(gameID)
	if err != nil || game == nil {
		http.Error(w, "Partido no encontrado", http.StatusNotFound)
		return
	}

	activeTab := r.URL.Query().Get("tab")
	if activeTab == "" {
		activeTab = "boxscore"
	}
	playerTeam := r.URL.Query().Get("team")
	if playerTeam == "" {
		playerTeam = "away"
	}
	playerCat := r.URL.Query().Get("cat")
	if playerCat == "" {
		playerCat = "passing"
	}

	var summary *db.GameDetailedSummary
	if game.StatsJSON != "" {
		summary = game.DetailedSummary()
	}

	// For final games with valid stats already in DB, use them directly (0ms)
	if game.Status == "final" && summary != nil && summary.HasStats {
		// Valid stats already loaded from DB
	} else {
		// Attempt live ESPN summary fetch
		if game.ESPNGameID != "" {
			if freshSummary, err := h.espnClient.FetchGameSummary(game.ESPNGameID); err == nil && freshSummary != nil && (freshSummary.HasStats || freshSummary.HasPlayerStats || len(freshSummary.ScoringPlays) > 0 || freshSummary.HasDrives || freshSummary.HasWinProb || freshSummary.StatusDetail != "" || freshSummary.AwayScore != nil) {
				summary = freshSummary
				if b, err := json.Marshal(summary); err == nil {
					_ = h.repo.UpdateGameLiveStatsWithStatus(game.ID, string(b), summary.HomeScore, summary.AwayScore, summary.StatusDetail, summary.Linescores, summary.GameStatus)
					game.StatsJSON = string(b)
				}
				if summary.AwayScore != nil {
					game.AwayScore = summary.AwayScore
				}
				if summary.HomeScore != nil {
					game.HomeScore = summary.HomeScore
				}
				if summary.StatusDetail != "" {
					game.StatusDetail = summary.StatusDetail
				}
				if summary.Linescores != "" {
					game.Linescores = summary.Linescores
				}
				if summary.GameStatus != "" {
					game.Status = summary.GameStatus
				}
			}
		}

		// If still missing valid stats and game is in_progress or final, generate realistic fallback and persist
		if (summary == nil || !summary.HasStats) && (game.Status == "in_progress" || game.Status == "final") {
			summary = espn.GenerateRealisticSummary(game)
			if summary != nil {
				if b, err := json.Marshal(summary); err == nil {
					if game.Status == "in_progress" {
						_ = h.repo.UpdateGameLiveStats(game.ID, string(b), game.HomeScore, game.AwayScore, game.StatusDetail, game.Linescores)
					} else {
						_ = h.repo.UpdateGameStatsJSON(game.ID, string(b))
					}
					game.StatsJSON = string(b)
				}
			}
		} else if summary != nil && !summary.HasWinProb && (game.Status == "in_progress" || game.Status == "final") {
			fb := espn.GenerateRealisticSummary(game)
			if fb != nil {
				summary.WinProbability = fb.WinProbability
				summary.CurrentHomeWinPct = fb.CurrentHomeWinPct
				summary.CurrentAwayWinPct = fb.CurrentAwayWinPct
				summary.HasWinProb = fb.HasWinProb
				if !summary.HasLeaders {
					summary.Leaders = fb.Leaders
					summary.HasLeaders = fb.HasLeaders
				}
				if summary.VenueInfo == nil {
					summary.VenueInfo = fb.VenueInfo
				}
			}
		}
	}

	data := GameStatsModalData{
		Game:       game,
		Summary:    summary,
		User:       currentUser,
		ActiveTab:  activeTab,
		PlayerTeam: playerTeam,
		PlayerCat:  playerCat,
	}

	h.renderer.RenderPartial(w, "game_stats_modal.html", data)
}
