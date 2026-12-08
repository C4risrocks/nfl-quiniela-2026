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
