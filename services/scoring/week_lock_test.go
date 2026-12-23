package scoring

import (
	"path/filepath"
	"testing"
	"time"

	"nfl-quiniela-2026/db"
)

// Recalculations of the same week are serialized: a run cannot read and commit while another
// run of that week is in its critical section, so stale results never overwrite fresher ones.
func TestCalculateWeekScores_SerializedPerWeek(t *testing.T) {
	database, err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "lock.db"))
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	defer database.Close()
	repo := db.NewRepository(database)
	_ = db.SeedDatabase(repo, "admin", "admin@test.com", "pass12345", 2026)
	calc := NewCalculator(repo)
	season, _ := repo.GetActiveSeason(2026)
	w1, _ := repo.GetWeekByNumber(season.ID, 1)
	w2, _ := repo.GetWeekByNumber(season.ID, 2)

	unlock := calc.lockWeek(w1.ID)

	sameWeek := make(chan error, 1)
	go func() { sameWeek <- calc.CalculateWeekScores(w1.ID) }()
	select {
	case <-sameWeek:
		t.Fatalf("recalculation of a locked week ran concurrently")
	case <-time.After(150 * time.Millisecond):
	}

	// Other weeks are not blocked.
	if err := calc.CalculateWeekScores(w2.ID); err != nil {
		t.Fatalf("other week: %v", err)
	}

	unlock()
	select {
	case err := <-sameWeek:
		if err != nil {
			t.Fatalf("recalculation after unlock: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("recalculation did not proceed after the week was unlocked")
	}
}

func TestWeekScoresRollbackAndRetry(t *testing.T) {
	database, err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "atomic.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	repo := db.NewRepository(database)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(db.SeedDatabase(repo, "admin", "admin@test.com", "pass12345", 2026))
	season, err := repo.GetActiveSeason(2026)
	check(err)
	week, err := repo.GetWeekByNumber(season.ID, 1)
	check(err)
	games, err := repo.ListGamesByWeek(week.ID)
	check(err)
	g := games[0]
	bot, err := repo.GetUserByUsername("ia_quiniela")
	check(err)
	pick, err := repo.SavePick(bot.ID, g.ID, &g.HomeTeamID, nil, nil)
	check(err)
	h, a := 24, 14
	check(repo.UpdateGameScoreAndStatus(g.ID, &h, &a, "final", "Final"))
	calc := NewCalculator(repo)
	for _, op := range []string{"UPDATE ON picks", "INSERT ON weekly_leaderboard"} {
		_, err = database.Exec("CREATE TRIGGER reject_write BEFORE " + op + " BEGIN SELECT RAISE(ABORT,'forced error'); END")
		check(err)
		if err = calc.CalculateWeekScores(week.ID); err == nil {
			t.Fatal("ignored failure on " + op)
		}
		var pts, rows int
		check(database.QueryRow("SELECT points_earned,(SELECT count(*) FROM weekly_leaderboard WHERE week_id=?) FROM picks WHERE id=?", week.ID, pick.ID).Scan(&pts, &rows))
		if pts != 0 || rows != 0 {
			t.Fatalf("partial score after %s: %d points, %d rows", op, pts, rows)
		}
		_, err = database.Exec("DROP TRIGGER reject_write")
		check(err)
	}
	check(calc.CalculateWeekScores(week.ID))
	var pts, total int
	check(database.QueryRow("SELECT p.points_earned,w.total_points FROM picks p JOIN weekly_leaderboard w ON w.user_id=p.user_id WHERE p.id=? AND w.week_id=?", pick.ID, week.ID).Scan(&pts, &total))
	if pts <= 0 || pts != total {
		t.Fatalf("inconsistent retry: %d vs %d", pts, total)
	}
}
