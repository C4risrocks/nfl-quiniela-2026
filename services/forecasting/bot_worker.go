package forecasting

import (
	"errors"
	"fmt"
	"log"
	"time"

	"nfl-quiniela-2026/db"
)

type BotWorker struct{ repo *db.Repository }

func NewBotWorker(repo *db.Repository) *BotWorker { return &BotWorker{repo: repo} }

// Results returns only earlier, completed matchups in the same season.
func Results(repo *db.Repository, seasonID int64, beforeWeek int, cutoff time.Time) ([]*db.Game, error) {
	rows, err := repo.GetDB().Query(`SELECT g.id,w.week_number,h.code,a.code,g.home_score,g.away_score,g.kickoff_time
 FROM games g JOIN weeks w ON w.id=g.week_id JOIN teams h ON h.id=g.home_team_id JOIN teams a ON a.id=g.away_team_id
 WHERE w.season_id=? AND w.week_number<? AND g.status='final' AND g.home_score IS NOT NULL AND g.away_score IS NOT NULL
 ORDER BY w.week_number,g.kickoff_time,g.id`, seasonID, beforeWeek)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var games []*db.Game
	for rows.Next() {
		g := &db.Game{HomeTeam: &db.Team{}, AwayTeam: &db.Team{}, Status: "final"}
		if err := rows.Scan(&g.ID, &g.WeekNumber, &g.HomeTeam.Code, &g.AwayTeam.Code, &g.HomeScore, &g.AwayScore, &g.KickoffTime); err != nil {
			return nil, err
		}
		if !g.KickoffTime.IsZero() && g.KickoffTime.Before(cutoff) {
			games = append(games, g)
		}
	}
	return games, rows.Err()
}

func (b *BotWorker) loadAbsences(p *Predictor, now time.Time) error {
	rows, err := b.repo.GetDB().Query(`SELECT DISTINCT i.team_code,i.athlete_espn_id,i.status,i.position,i.updated_at,d.updated_at
 FROM team_injuries i JOIN team_depth_charts d ON d.team_code=i.team_code AND d.athlete_espn_id=i.athlete_espn_id
 WHERE i.athlete_espn_id<>'' AND d.depth_rank=1 AND i.status IN ('Out','Doubtful','Injured Reserve')`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var code, id, status, pos string
		var report, chart time.Time
		if err := rows.Scan(&code, &id, &status, &pos, &report, &chart); err != nil {
			return err
		}
		if report.After(now) || chart.After(now) || now.Sub(report) > 72*time.Hour || now.Sub(chart) > 7*24*time.Hour {
			continue
		}
		if code == "WAS" {
			code = "WSH"
		}
		loss := .08
		if pos == "QB" {
			loss = .4
		}
		if status == "Doubtful" {
			loss /= 2
		}
		p.absences[code] += loss
	}
	return rows.Err()
}

// A nil map is startup: never replace an existing market prediction on restart.
func (b *BotWorker) SyncWeek(weekID int64, lines map[int64]*OddsInput) error {
	w, err := b.repo.GetWeekByID(weekID)
	if err != nil {
		return err
	}
	if w.Status == "completed" {
		return nil
	}
	games, err := b.repo.ListGamesByWeek(weekID)
	if err != nil {
		return err
	}
	mode, err := b.repo.GetSetting("lock_mode", "per_game")
	if err != nil {
		return err
	}
	weekly := mode == "full_week" || w.LockType == "week_start"
	now := time.Now()
	first := db.FirstKickoff(games)
	if first == nil || weekly && !now.Before(*first) {
		return nil
	}
	previous, err := b.repo.GetWeekForecasts(weekID)
	if err != nil {
		return err
	}
	p := NewPredictor()
	history, err := Results(b.repo, w.SeasonID, w.WeekNumber, now)
	if err != nil {
		return err
	}
	p.ObserveWeek(history)
	if err := b.loadAbsences(p, now); err != nil {
		log.Printf("[Bot] injuries: %v", err)
		p.absences = nil
	}
	var failures []error
	for _, g := range games {
		if g.IsLocked || g.Status != "scheduled" || !now.Before(g.KickoffTime) {
			continue
		}
		odds, seen := lines[g.ID]
		old := previous[g.ID]
		if !seen && old != nil {
			continue
		}
		if old != nil && old.VegasSpread != nil && marketLine(odds, g.HomeTeam.Code, g.AwayTeam.Code) == nil && now.Sub(old.CalculatedAt) < 24*time.Hour {
			continue
		}
		f := p.PredictGame(g, g.HomeTeam, g.AwayTeam, odds)
		if err := b.repo.SaveBotForecast(f, ModelVersion, weekly); err != nil {
			failures = append(failures, fmt.Errorf("game %d: %w", g.ID, err))
		}
	}
	return errors.Join(failures...)
}

func (b *BotWorker) SeedOpenWeeks(seasonID int64) {
	weeks, err := b.repo.ListWeeks(seasonID)
	if err != nil {
		log.Printf("[Bot] weeks: %v", err)
		return
	}
	for _, w := range weeks {
		if w.Status == "active" {
			if err := b.SyncWeek(w.ID, nil); err != nil {
				log.Printf("[Bot] week %d: %v", w.WeekNumber, err)
			}
		}
	}
}
