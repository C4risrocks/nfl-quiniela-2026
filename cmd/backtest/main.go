// Command backtest replays weekly predictions without reading current injuries or retroactive lines.
package main

import (
	"database/sql"
	"flag"
	"fmt"
	"log"
	"net/url"
	"path/filepath"
	"time"

	"nfl-quiniela-2026/db"
	"nfl-quiniela-2026/services/forecasting"
)

type metric struct {
	hits, n int
	brier   float64
}

func (m *metric) add(p float64, homeWon bool) {
	y := 0.0
	if homeWon {
		y = 1
	}
	if (p >= .5) == homeWon {
		m.hits++
	}
	m.n++
	m.brier += (p - y) * (p - y)
}
func (m metric) String() string {
	if m.n == 0 {
		return "—"
	}
	return fmt.Sprintf("%d/%d", m.hits, m.n)
}

func main() {
	path := flag.String("db", "quiniela.db", "SQLite file (read only)")
	year := flag.Int("year", 2026, "season year")
	flag.Parse()
	abs, err := filepath.Abs(*path)
	if err != nil {
		log.Fatal(err)
	}
	u := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro"}
	conn, err := sql.Open("sqlite", u.String())
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	repo := db.NewRepository(&db.DB{DB: conn, DriverName: "sqlite"})
	var season int64
	if err := conn.QueryRow("SELECT id FROM seasons WHERE year=?", *year).Scan(&season); err != nil {
		log.Fatal(err)
	}
	weeks, err := repo.ListWeeks(season)
	if err != nil {
		log.Fatal(err)
	}
	var versions int
	if err := conn.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='forecast_versions'").Scan(&versions); err != nil {
		log.Fatal(err)
	}
	var botID int64
	if err := conn.QueryRow("SELECT id FROM users WHERE username='ia_quiniela'").Scan(&botID); err != nil && err != sql.ErrNoRows {
		log.Fatal(err)
	}
	var all [5]metric
	fmt.Printf("Semana  Elo fijo  %s sin mercado  %s con línea  Favorito  Guardado\n", forecasting.ModelVersion, forecasting.ModelVersion)
	for _, w := range weeks {
		games, err := repo.ListGamesByWeek(w.ID)
		if err != nil {
			log.Fatal(err)
		}
		first := db.FirstKickoff(games)
		if first == nil || first.After(time.Now()) {
			continue
		}
		history, err := forecasting.Results(repo, season, w.WeekNumber, *first)
		if err != nil {
			log.Fatal(err)
		}
		p := forecasting.NewPredictor()
		p.ObserveWeek(history)
		picks, err := repo.GetUserPicksForWeek(botID, w.ID)
		if err != nil {
			log.Fatal(err)
		}
		var row [5]metric
		for _, g := range games {
			winner := g.WinningTeamID()
			if winner == nil {
				continue
			}
			home := *winner == g.HomeTeamID
			rating := func(code string) float64 {
				if code == "WSH" {
					return 1500
				}
				return forecasting.GetTeamRating(code)
			}
			baseline, _ := forecasting.EloWinProbability(rating(g.HomeTeam.Code), rating(g.AwayTeam.Code))
			model := p.PredictGame(g, g.HomeTeam, g.AwayTeam, nil)
			row[0].add(baseline, home)
			row[1].add(model.EloHomeProb, home)
			if pick := picks[g.ID]; pick != nil && pick.PickedTeamID != nil {
				row[4].n++
				if *pick.PickedTeamID == *winner {
					row[4].hits++
				}
			}
			if versions > 0 {
				var prob float64
				var fav int64
				var at time.Time
				err := conn.QueryRow("SELECT home_probability,market_favorite_id,calculated_at FROM forecast_versions WHERE game_id=? AND model_version=? AND market_favorite_id IS NOT NULL", g.ID, forecasting.ModelVersion).Scan(&prob, &fav, &at)
				if err == sql.ErrNoRows {
					continue
				}
				if err != nil {
					log.Fatal(err)
				}
				if at.Before(g.KickoffTime) {
					row[2].add(prob, home)
					if fav == *winner {
						row[3].hits++
					}
					row[3].n++
				}
			}
		}
		if row[0].n == 0 {
			continue
		}
		fmt.Printf("%6d  %-9s %-17s %-15s %-9s %s\n", w.WeekNumber, row[0], row[1], row[2], row[3], row[4])
		for i, v := range row {
			all[i].hits += v.hits
			all[i].n += v.n
			all[i].brier += v.brier
		}
	}
	fmt.Printf(" Total  %-9s %-17s %-15s %-9s %s\n", all[0], all[1], all[2], all[3], all[4])
	if all[0].n > 0 {
		fmt.Printf("Brier (menor es mejor)   original %.4f   sin mercado %.4f\n", all[0].brier/float64(all[0].n), all[1].brier/float64(all[1].n))
	}
}
