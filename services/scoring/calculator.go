package scoring

import (
	"fmt"
	"log"
	"math"
	"sort"
	"sync"

	"nfl-quiniela-2026/db"
)

type Calculator struct {
	repo *db.Repository
	// weekLocks serializes recalculations of the same week (map[int64]*sync.Mutex). Each run reads
	// games/picks and writes points as one critical section, so a run that read stale results can
	// never commit after a later run that read fresher ones (e.g. ESPN sync vs. admin correction).
	weekLocks sync.Map
}

func (c *Calculator) lockWeek(weekID int64) func() {
	m, _ := c.weekLocks.LoadOrStore(weekID, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func NewCalculator(repo *db.Repository) *Calculator {
	return &Calculator{repo: repo}
}

// GetPlayoffMultiplier returns the point multiplier for the given week:
// Weeks 1-18 (Regular Season): 1x
// Week 19 (Wild Card): 1x
// Week 20 (Divisional Round): 2x
// Week 21 (Conference Championship): 3x
// Week 22 (Super Bowl): 5x
func GetPlayoffMultiplier(weekNumber int) int {
	switch weekNumber {
	case 20:
		return 2
	case 21:
		return 3
	case 22:
		return 5
	default:
		return 1
	}
}

// CalculatePickScores calculates points for a single pick on a finished game,
// applying progressive playoff multipliers if weekNumberOpt is specified.
func (c *Calculator) CalculatePickScores(pick *db.Pick, game *db.Game, cfg *db.ScoringConfig, weekNumberOpt ...int) (pointsEarned int, bonusPoints int, isCorrect *bool) {
	if game.Status != "final" || game.HomeScore == nil || game.AwayScore == nil {
		return 0, 0, nil
	}

	weekNum := 1
	if len(weekNumberOpt) > 0 {
		weekNum = weekNumberOpt[0]
	}
	mult := GetPlayoffMultiplier(weekNum)

	actualHome := *game.HomeScore
	actualAway := *game.AwayScore
	winningTeamID := game.WinningTeamID()

	// Check winner
	var winnerCorrect bool
	if winningTeamID != nil && pick.PickedTeamID != nil && *pick.PickedTeamID == *winningTeamID {
		winnerCorrect = true
		pointsEarned = cfg.WinnerPoints * mult
	} else {
		winnerCorrect = false
		pointsEarned = 0
	}
	isCorrect = &winnerCorrect

	// Calculate bonus points if in weighted mode
	bonusPoints = 0
	if cfg.ScoringMode == "weighted" && pick.PredictedHomeScore != nil && pick.PredictedAwayScore != nil {
		predHome := *pick.PredictedHomeScore
		predAway := *pick.PredictedAwayScore

		// Exact score bonus
		if predHome == actualHome && predAway == actualAway {
			bonusPoints += cfg.ExactScoreBonus * mult
		}

		// Exact margin of victory bonus
		actualDiff := actualHome - actualAway
		predDiff := predHome - predAway
		if actualDiff == predDiff {
			bonusPoints += cfg.ExactMarginBonus * mult
		}
	}

	return pointsEarned, bonusPoints, isCorrect
}

// CalculateWeekScores computes pick points and generates updated leaderboard standings for a week
func (c *Calculator) CalculateWeekScores(weekID int64) error {
	unlock := c.lockWeek(weekID)
	defer unlock()

	cfg, err := c.repo.GetScoringConfig()
	if err != nil {
		return fmt.Errorf("loading scoring config: %w", err)
	}

	week, _ := c.repo.GetWeekByID(weekID)
	weekNum := 1
	if week != nil {
		weekNum = week.WeekNumber
	}

	games, err := c.repo.ListGamesByWeek(weekID)
	if err != nil {
		return fmt.Errorf("listing games for week: %w", err)
	}

	gameMap := make(map[int64]*db.Game)
	var tiebreakerGame *db.Game
	for _, g := range games {
		gameMap[g.ID] = g
		if g.IsTiebreaker {
			tiebreakerGame = g
		}
	}

	picks, err := c.repo.ListAllPicksForWeek(weekID)
	if err != nil {
		return fmt.Errorf("listing picks for week: %w", err)
	}

	type scoredPick struct {
		id           int64
		pointsEarned int
		bonusPoints  int
		isCorrect    *bool
	}
	var scoredPicks []scoredPick

	// Group picks by user
	userPicks := make(map[int64][]*db.Pick)
	for _, p := range picks {
		game, exists := gameMap[p.GameID]
		if !exists {
			continue
		}

		pts, bonus, isCorrect := c.CalculatePickScores(p, game, cfg, weekNum)
		p.PointsEarned = pts
		p.BonusPoints = bonus
		p.IsCorrect = isCorrect

		scoredPicks = append(scoredPicks, scoredPick{
			id:           p.ID,
			pointsEarned: pts,
			bonusPoints:  bonus,
			isCorrect:    isCorrect,
		})

		userPicks[p.UserID] = append(userPicks[p.UserID], p)
	}

	// Calculate user weekly totals
	users, err := c.repo.ListUsers()
	if err != nil {
		return fmt.Errorf("listing users: %w", err)
	}

	hasLiveGames := false
	hasFinalGamesInWeek := false
	for _, g := range games {
		if g.Status == "in_progress" {
			hasLiveGames = true
		} else if g.Status == "final" {
			hasFinalGamesInWeek = true
		}
	}

	var leaderboardEntries []*db.LeaderboardEntry

	for _, u := range users {
		if u.IsAdmin() {
			continue
		}
		if !u.EmailVerified && !u.IsBot() {
			continue
		}
		if u.IsBot() && len(userPicks[u.ID]) == 0 {
			continue
		}
		picksList := userPicks[u.ID]
		totalPts := 0
		correctCount := 0
		totalCount := 0
		tbError := 999 // default high error
		tbWinnerCorrect := false
		liveProjectedPts := 0
		finalPicksCount := 0

		for _, p := range picksList {
			g, exists := gameMap[p.GameID]
			if !exists {
				continue
			}

			// Final game points
			totalPts += p.PointsEarned + p.BonusPoints
			if g.Status == "final" {
				finalPicksCount++
				if p.IsCorrect != nil && *p.IsCorrect {
					correctCount++
				}
			}

			// Provisional live points for in_progress games
			if g.Status == "in_progress" {
				provWinner := p.ProvisionalWinnerCorrect(g)
				if provWinner != nil && *provWinner {
					liveProjectedPts += cfg.WinnerPoints
					if cfg.ScoringMode == "weighted" && p.PredictedHomeScore != nil && p.PredictedAwayScore != nil && g.HomeScore != nil && g.AwayScore != nil {
						if *p.PredictedHomeScore == *g.HomeScore && *p.PredictedAwayScore == *g.AwayScore {
							liveProjectedPts += cfg.ExactScoreBonus
						}
						if (*p.PredictedHomeScore - *p.PredictedAwayScore) == (*g.HomeScore - *g.AwayScore) {
							liveProjectedPts += cfg.ExactMarginBonus
						}
					}
				}
			}

			// If this is the tiebreaker game, compute score distance and winner ONLY when game is final
			if tiebreakerGame != nil && p.GameID == tiebreakerGame.ID &&
				tiebreakerGame.Status == "final" &&
				tiebreakerGame.HomeScore != nil && tiebreakerGame.AwayScore != nil &&
				p.PredictedHomeScore != nil && p.PredictedAwayScore != nil {
				actualTotal := *tiebreakerGame.HomeScore + *tiebreakerGame.AwayScore
				predTotal := *p.PredictedHomeScore + *p.PredictedAwayScore
				tbError = int(math.Abs(float64(actualTotal - predTotal)))
				if p.IsCorrect != nil && *p.IsCorrect {
					tbWinnerCorrect = true
				}
			}
		}

		if hasFinalGamesInWeek {
			totalCount = finalPicksCount
		} else {
			totalCount = 0
		}

		entry := &db.LeaderboardEntry{
			UserID:                  u.ID,
			Username:                u.Username,
			AvatarURL:               u.AvatarURL,
			TotalPoints:             totalPts,
			LiveProjectedPoints:     totalPts + liveProjectedPts,
			CorrectPicks:            correctCount,
			TotalPicks:              totalCount,
			TiebreakerError:         tbError,
			TiebreakerWinnerCorrect: tbWinnerCorrect,
			HasLiveGames:            hasLiveGames,
			IsBot:                   u.IsBot(),
		}
		leaderboardEntries = append(leaderboardEntries, entry)
	}

	// Sort leaderboard entries:
	// 1. Total Points Descending (Most points ALWAYS wins the week)
	// 2. Correct Picks Descending
	// 3. Tiebreaker Winner Correct (If points & picks tie, whoever picked the MNF winner wins)
	// 4. Tiebreaker error Ascending (Closer combined score wins)
	// 5. Username Ascending
	sort.Slice(leaderboardEntries, func(i, j int) bool {
		a := leaderboardEntries[i]
		b := leaderboardEntries[j]

		// 1. Total Points Descending
		if a.TotalPoints != b.TotalPoints {
			return a.TotalPoints > b.TotalPoints
		}
		// 2. Correct Picks Descending
		if a.CorrectPicks != b.CorrectPicks {
			return a.CorrectPicks > b.CorrectPicks
		}
		// 3. Tiebreaker Winner Correct (true ranks ahead of false)
		if a.TiebreakerWinnerCorrect != b.TiebreakerWinnerCorrect {
			return a.TiebreakerWinnerCorrect
		}
		// 4. Tiebreaker error Ascending (lower is closer)
		if a.TiebreakerError != b.TiebreakerError {
			return a.TiebreakerError < b.TiebreakerError
		}
		// 5. Username Ascending
		return a.Username < b.Username
	})

	// Assign rank with Ghost Ranking for bot (handling shared ties: 1, 1, 3, 4):
	// The AI Bot (@ia_quiniela) participates as a ghost/reference benchmark:
	// it appears in its score position, but does NOT consume human rank or displace human competitors from the podium.
	humanRankCounter := 0
	var prevHuman *db.LeaderboardEntry
	for _, entry := range leaderboardEntries {
		if entry.IsBot {
			entry.Rank = 0
		} else {
			humanRankCounter++
			if prevHuman != nil && entry.TotalPoints == prevHuman.TotalPoints &&
				entry.CorrectPicks == prevHuman.CorrectPicks &&
				entry.TiebreakerWinnerCorrect == prevHuman.TiebreakerWinnerCorrect &&
				entry.TiebreakerError == prevHuman.TiebreakerError {
				entry.Rank = prevHuman.Rank
			} else {
				entry.Rank = humanRankCounter
			}
			prevHuman = entry
		}
	}

	// Persist all calculated points and weekly leaderboard entries in an atomic transaction.
	// If any write fails, roll back completely and return error so that partial or inconsistent
	// state is never saved to the database (A16).
	tx, err := c.repo.GetDB().Begin()
	if err != nil {
		return fmt.Errorf("starting scoring transaction: %w", err)
	}
	defer tx.Rollback()

	for _, sp := range scoredPicks {
		if err := c.repo.UpdatePickPointsTx(tx, sp.id, sp.pointsEarned, sp.bonusPoints, sp.isCorrect); err != nil {
			return fmt.Errorf("updating pick points for pick #%d: %w", sp.id, err)
		}
	}

	for _, entry := range leaderboardEntries {
		if err := c.repo.UpsertWeeklyLeaderboardTx(tx, entry, weekID); err != nil {
			return fmt.Errorf("saving weekly leaderboard for user %d: %w", entry.UserID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing scoring transaction: %w", err)
	}

	// Evaluate gamification achievements
	if week == nil {
		week, err = c.repo.GetWeekByID(weekID)
	}
	if week == nil {
		log.Printf("[Scoring] Warning: could not load week #%d for achievements: %v", weekID, err)
	} else {
		c.evaluateAchievements(week, games, leaderboardEntries, userPicks)
	}

	log.Printf("[Scoring] Calculated leaderboard for Week ID #%d (%d players ranked).", weekID, len(leaderboardEntries))
	return nil
}

// RecalculateAllWeeks recomputes scores for all weeks in the active season
func (c *Calculator) RecalculateAllWeeks(seasonYear int) error {
	season, err := c.repo.GetActiveSeason(seasonYear)
	if err != nil {
		return err
	}
	weeks, err := c.repo.ListWeeks(season.ID)
	if err != nil {
		return err
	}
	for _, w := range weeks {
		if err := c.CalculateWeekScores(w.ID); err != nil {
			log.Printf("[Scoring] Error recalculating week %d: %v", w.WeekNumber, err)
		}
	}
	return nil
}
