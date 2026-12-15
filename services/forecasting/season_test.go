package forecasting

import (
	"path/filepath"
	"testing"
	"time"

	"nfl-quiniela-2026/db"
)

func TestSeasonEvidence(t *testing.T) {
	p := NewPredictor()
	h, a := &db.Team{ID: 1, Code: "WSH"}, &db.Team{ID: 2, Code: "CLE"}
	g := &db.Game{HomeTeam: h, AwayTeam: a, KickoffTime: time.Now().Add(24 * time.Hour)}
	if GetTeamRating("WSH") != 1490 {
		t.Fatal("Washington alias")
	}
	initial := p.PredictGame(g, h, a, nil)
	if initial.PredictedWinnerID != h.ID {
		t.Fatal("expected home advantage")
	}
	market := p.PredictGame(g, h, a, &OddsInput{Details: "CLE -10.5", Spread: -10.5})
	if market.PredictedWinnerID != a.ID || market.ProjHomeScore >= market.ProjAwayScore || *market.VegasSpread != 10.5 {
		t.Fatalf("wrong market direction: %+v", market)
	}
	if p.PredictGame(g, h, a, &OddsInput{OverUnder: 50}).ESPNAvailable {
		t.Fatal("total alone is not a line")
	}
	x, y := 3, 27
	past := &db.Game{HomeTeam: h, AwayTeam: a, KickoffTime: g.KickoffTime.Add(-7 * 24 * time.Hour), HomeScore: &x, AwayScore: &y, Status: "in_progress"}
	p.ObserveWeek([]*db.Game{past})
	if p.team(h.Code).games != 0 {
		t.Fatal("used live score")
	}
	past.Status = "final"
	p.ObserveWeek([]*db.Game{past})
	if p.PredictGame(g, h, a, nil).EloHomeProb >= initial.EloHomeProb || p.slope() >= 1 {
		t.Fatal("did not adapt")
	}
}

func TestBotLocksAndVersion(t *testing.T) {
	d, err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	repo := db.NewRepository(d)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(db.SeedDatabase(repo, "admin", "admin@test.com", "testpass", 2026))
	season, err := repo.GetActiveSeason(2026)
	check(err)
	week, err := repo.GetWeekByNumber(season.ID, 2)
	check(err)
	h, err := repo.GetTeamByCode("KC")
	check(err)
	a, err := repo.GetTeamByCode("BAL")
	check(err)
	g := &db.Game{WeekID: week.ID, ESPNGameID: "test-bot", HomeTeamID: h.ID, AwayTeamID: a.ID, KickoffTime: time.Now().UTC().Add(24 * time.Hour), Status: "scheduled", IsTiebreaker: true}
	check(repo.UpsertGameByESPNID(g))
	worker := NewBotWorker(repo)
	check(repo.SaveTeamInjuries("KC", []*db.TeamInjury{{AthleteESPNID: "123", Position: "QB", Status: "Out"}}))
	check(repo.SaveTeamDepthChart("KC", []*db.TeamDepthChartSlot{{AthleteESPNID: "123", PositionCode: "QB", DepthRank: 1}}))
	p := NewPredictor()
	check(worker.loadAbsences(p, time.Now()))
	if p.absences["KC"] != .4 {
		t.Fatal("missing starting QB")
	}
	check(worker.SyncWeek(week.ID, map[int64]*OddsInput{g.ID: {Details: "BAL -14"}}))
	f, err := repo.GetGameForecast(g.ID)
	check(err)
	if f.PredictedWinnerID != a.ID {
		t.Fatalf("unexpected forecast %+v", f)
	}
	change := NewPredictor().PredictGame(g, h, a, nil)
	for _, status := range []string{"is_locked=1", "is_locked=0,status='in_progress'", "status='final'", "status='scheduled', kickoff_time='2020-01-01 00:00:00'"} {
		_, err = d.Exec("UPDATE games SET "+status+" WHERE id=?", g.ID)
		check(err)
		check(repo.SaveBotForecast(change, "future", false))
		check(worker.SyncWeek(week.ID, map[int64]*OddsInput{g.ID: {Details: "KC -14"}}))
		var winner, pick, versions, score int64
		check(d.QueryRow(`SELECT f.predicted_winner_id,p.picked_team_id,count(v.game_id),p.predicted_away_score FROM game_forecasts f JOIN picks p ON p.game_id=f.game_id JOIN forecast_versions v ON v.game_id=f.game_id WHERE f.game_id=?`, g.ID).Scan(&winner, &pick, &versions, &score))
		if winner != a.ID || pick != a.ID || versions != 1 || score != int64(f.ProjAwayScore) {
			t.Fatalf("lock failed %s", status)
		}
	}
	// Even a scheduled game with a future kickoff is closed under full-week rules.
	later := *g
	later.ID = 0
	later.ESPNGameID = "test-later"
	check(repo.UpsertGameByESPNID(&later))
	change.GameID = later.ID
	check(repo.SaveBotForecast(change, ModelVersion, true))
	var count int
	check(d.QueryRow("SELECT count(*) FROM game_forecasts WHERE game_id=?", later.ID).Scan(&count))
	if count != 0 {
		t.Fatal("wrote past weekly deadline")
	}
	// A pick failure must roll back both projections and their version records.
	_, err = d.Exec("CREATE TRIGGER reject_pick BEFORE INSERT ON picks BEGIN SELECT RAISE(ABORT,'fail'); END")
	check(err)
	if err := repo.SaveBotForecast(change, ModelVersion, false); err == nil {
		t.Fatal("missing pick error")
	}
	check(d.QueryRow("SELECT (SELECT count(*) FROM game_forecasts WHERE game_id=?)+(SELECT count(*) FROM forecast_versions WHERE game_id=?)", later.ID, later.ID).Scan(&count))
	if count != 0 {
		t.Fatal("partial prediction after rollback")
	}
}
