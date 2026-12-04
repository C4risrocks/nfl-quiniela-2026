package espn

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"nfl-quiniela-2026/db"
	_ "modernc.org/sqlite"
)

func setupTestDB(t *testing.T) (*db.Repository, func()) {
	t.Helper()
	testDB, err := db.InitDB("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("failed to init in-memory db: %v", err)
	}

	repo := db.NewRepository(testDB)
	if err := db.SeedDatabase(repo, "admin_test", "adm_test@quiniela.com", "pass12345", 2026); err != nil {
		t.Fatalf("failed to seed test db: %v", err)
	}

	cleanup := func() {
		_ = testDB.Close()
	}
	return repo, cleanup
}

func TestFetchCurrentWeekNumber_LaggedDBAdvances(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	season, err := repo.GetActiveSeason(2026)
	if err != nil {
		t.Fatalf("failed to get active season: %v", err)
	}

	// Set Week 8 as active with games in the past
	w8, err := repo.GetWeekByNumber(season.ID, 8)
	if err != nil {
		t.Fatalf("failed to get week 8: %v", err)
	}
	_ = repo.UpdateWeekStatus(w8.ID, "active")

	// Insert past game for week 8
	kcTeam, _ := repo.GetTeamByCode("KC")
	balTeam, _ := repo.GetTeamByCode("BAL")
	pastKickoff := time.Now().Add(-72 * time.Hour) // 3 days ago
	_, err = repo.CreateManualGame(&db.Game{
		WeekID:       w8.ID,
		HomeTeamID:   kcTeam.ID,
		AwayTeamID:   balTeam.ID,
		KickoffTime:  pastKickoff,
		Status:       "final",
		IsTiebreaker: true,
	})
	if err != nil {
		t.Fatalf("failed to create game: %v", err)
	}

	client := NewClient()
	syncer := NewSyncer(client, repo, nil, nil, 2026)

	currentWk := syncer.FetchCurrentWeekNumber()
	// Since week 8's games ended 3 days ago and ESPN is in Week 11+,
	// syncer should not be pinned to 8.
	if currentWk < 11 {
		t.Errorf("expected syncer to advance beyond week 8, got week %d", currentWk)
	}
}

func TestScheduleValidation_WeeksHaveTiebreakersAndGames(t *testing.T) {
	// Open the active quiniela.db if present to audit its schedule integrity
	dbPath := "quiniela.db"
	if _, err := sql.Open("sqlite", dbPath); err != nil {
		dbPath = "../../quiniela.db"
	} else {
		// check if file exists
		if _, err := sql.Open("sqlite", "../../quiniela.db"); err == nil {
			dbPath = "../../quiniela.db"
		}
	}
	sqliteDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Skip("quiniela.db not found, skipping local DB audit test")
	}
	defer sqliteDB.Close()

	var count int
	if err := sqliteDB.QueryRow("SELECT count(*) FROM seasons WHERE year = 2026").Scan(&count); err != nil || count == 0 {
		t.Skip("no 2026 season in quiniela.db, skipping")
	}

	// 1. Audit game counts for weeks 1 to 18
	rows, err := sqliteDB.Query(`
		SELECT w.week_number, count(g.id), sum(case when g.is_tiebreaker = 1 then 1 else 0 end)
		FROM weeks w
		LEFT JOIN games g ON g.week_id = w.id
		WHERE w.week_number <= 18
		GROUP BY w.id
		ORDER BY w.week_number ASC
	`)
	if err != nil {
		t.Fatalf("failed to query weeks: %v", err)
	}
	defer rows.Close()

	for rows.Next() {
		var wNum, gameCount, tbCount int
		if err := rows.Scan(&wNum, &gameCount, &tbCount); err != nil {
			t.Fatalf("scan error: %v", err)
		}

		if gameCount < 13 || gameCount > 16 {
			t.Errorf("Week %d has unexpected game count %d (expected 13-16)", wNum, gameCount)
		}

		if tbCount < 1 {
			t.Errorf("Week %d does not have a tiebreaker game designated", wNum)
		}
	}

	// 2. Audit Week 11 active status and flex times
	var w11Status string
	if err := sqliteDB.QueryRow("SELECT status FROM weeks WHERE week_number = 11").Scan(&w11Status); err != nil {
		t.Fatalf("failed to query week 11 status: %v", err)
	}
	if w11Status != "active" {
		t.Errorf("expected week 11 to be active, got %s", w11Status)
	}

	// 3. Verify Week 11 flexed game PIT @ PHI is 18:00:00 UTC
	var pitPhiKickoff string
	err = sqliteDB.QueryRow(`
		SELECT g.kickoff_time 
		FROM games g 
		JOIN teams ht ON g.home_team_id = ht.id 
		JOIN teams at ON g.away_team_id = at.id 
		JOIN weeks w ON g.week_id = w.id
		WHERE w.week_number = 11 AND ht.code = 'PHI' AND at.code = 'PIT'
	`).Scan(&pitPhiKickoff)
	if err != nil {
		t.Fatalf("failed to query PIT @ PHI game: %v", err)
	}
	if !strings.Contains(pitPhiKickoff, "18:00:00") {
		t.Errorf("expected PIT @ PHI kickoff to contain 18:00:00, got %s", pitPhiKickoff)
	}
}
