package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Repository struct {
	db        *DB
	teamMapMu sync.RWMutex
	teamMap   map[int64]*Team
}

func NewRepository(db *DB) *Repository {
	return &Repository{db: db}
}

func (r *Repository) GetDB() *DB {
	return r.db
}

// ----------------------------------------------------
// System Settings
// ----------------------------------------------------

func (r *Repository) GetSetting(key, fallback string) (string, error) {
	var val string
	err := r.db.QueryRow("SELECT value FROM system_settings WHERE key = ?", key).Scan(&val)
	if err == sql.ErrNoRows {
		return fallback, nil
	}
	if err != nil {
		return fallback, err
	}
	return val, nil
}

func (r *Repository) SetSetting(key, value string) error {
	query := `
	INSERT INTO system_settings (key, value, updated_at)
	VALUES (?, ?, CURRENT_TIMESTAMP)
	ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = CURRENT_TIMESTAMP;`
	_, err := r.db.Exec(query, key, value)
	return err
}

func (r *Repository) IsRegistrationEnabled() bool {
	val, err := r.GetSetting("registration_enabled", "true")
	if err != nil {
		return true
	}
	return val == "true" || val == "1"
}

func (r *Repository) SetRegistrationEnabled(enabled bool) error {
	val := "false"
	if enabled {
		val = "true"
	}
	return r.SetSetting("registration_enabled", val)
}

func (r *Repository) GetScoringConfig() (*ScoringConfig, error) {
	mode, _ := r.GetSetting("scoring_mode", "weighted")
	winnerPtsStr, _ := r.GetSetting("winner_points", "10")
	exactBonusStr, _ := r.GetSetting("exact_score_bonus", "5")
	marginBonusStr, _ := r.GetSetting("margin_bonus", "2")
	lockMode, _ := r.GetSetting("lock_mode", "per_game")

	winnerPts, _ := strconv.Atoi(winnerPtsStr)
	if winnerPts == 0 {
		if mode == "pure_tiebreaker" {
			winnerPts = 1
		} else {
			winnerPts = 10
		}
	}
	exactBonus, _ := strconv.Atoi(exactBonusStr)
	if exactBonus == 0 && mode == "weighted" {
		exactBonus = 5
	}
	marginBonus, _ := strconv.Atoi(marginBonusStr)
	if marginBonus == 0 && mode == "weighted" {
		marginBonus = 2
	}

	if lockMode != "full_week" {
		lockMode = "per_game"
	}

	return &ScoringConfig{
		ScoringMode:      mode,
		WinnerPoints:     winnerPts,
		ExactScoreBonus:  exactBonus,
		ExactMarginBonus: marginBonus,
		LockMode:         lockMode,
	}, nil
}

func (r *Repository) SetScoringConfig(cfg *ScoringConfig) error {
	if err := r.SetSetting("scoring_mode", cfg.ScoringMode); err != nil {
		return err
	}
	if err := r.SetSetting("winner_points", strconv.Itoa(cfg.WinnerPoints)); err != nil {
		return err
	}
	if err := r.SetSetting("exact_score_bonus", strconv.Itoa(cfg.ExactScoreBonus)); err != nil {
		return err
	}
	if err := r.SetSetting("margin_bonus", strconv.Itoa(cfg.ExactMarginBonus)); err != nil {
		return err
	}
	lockMode := cfg.LockMode
	if lockMode != "full_week" {
		lockMode = "per_game"
	}
	if err := r.SetSetting("lock_mode", lockMode); err != nil {
		return err
	}
	return nil
}

// ----------------------------------------------------
// Users
// ----------------------------------------------------

const userColumns = `id, username, email, password_hash, role, avatar_url, favorite_team_id, email_verified, verification_token, verification_sent_at, reset_token, reset_token_expires_at, notify_email, created_at, bio, featured_badge_code, notify_kickoff, notify_recap, is_beta_tester, notify_push, token_version`

func scanUserRow(scanner interface{ Scan(dest ...any) error }) (*User, error) {
	var u User
	var favTeamID sql.NullInt64
	var createdAtStr string
	var verifSentAtStr sql.NullString
	var resetExpStr sql.NullString
	var bioStr sql.NullString
	var featBadgeStr sql.NullString
	var notifyKickoff sql.NullBool
	var notifyRecap sql.NullBool
	var isBetaTester sql.NullBool
	var notifyPush sql.NullBool
	var tokenVer sql.NullInt64

	err := scanner.Scan(
		&u.ID, &u.Username, &u.Email, &u.PasswordHash, &u.Role, &u.AvatarURL, &favTeamID,
		&u.EmailVerified, &u.VerificationToken, &verifSentAtStr,
		&u.ResetToken, &resetExpStr, &u.NotifyEmail, &createdAtStr,
		&bioStr, &featBadgeStr, &notifyKickoff, &notifyRecap, &isBetaTester, &notifyPush,
		&tokenVer,
	)
	if err != nil {
		return nil, err
	}
	if favTeamID.Valid && favTeamID.Int64 > 0 {
		tid := favTeamID.Int64
		u.FavoriteTeamID = &tid
	}
	u.TokenVersion = 1
	if tokenVer.Valid && tokenVer.Int64 > 0 {
		u.TokenVersion = int(tokenVer.Int64)
	}
	u.CreatedAt = parseTimeSafe(createdAtStr)
	if verifSentAtStr.Valid {
		t := parseTimeSafe(verifSentAtStr.String)
		u.VerificationSentAt = &t
	}
	if resetExpStr.Valid {
		t := parseTimeSafe(resetExpStr.String)
		u.ResetTokenExpiresAt = &t
	}
	if bioStr.Valid {
		u.Bio = bioStr.String
	}
	if featBadgeStr.Valid {
		u.FeaturedBadgeCode = featBadgeStr.String
	}
	u.NotifyKickoff = true
	if notifyKickoff.Valid {
		u.NotifyKickoff = notifyKickoff.Bool
	}
	u.NotifyRecap = true
	if notifyRecap.Valid {
		u.NotifyRecap = notifyRecap.Bool
	}
	u.NotifyPush = true
	if notifyPush.Valid {
		u.NotifyPush = notifyPush.Bool
	}
	if isBetaTester.Valid {
		u.IsBetaTester = isBetaTester.Bool
	}
	return &u, nil
}

func (r *Repository) CreateUser(username, email, passwordHash, role string) (*User, error) {
	return r.CreateUserWithVerification(username, email, passwordHash, role, "")
}

func (r *Repository) CreateUserWithVerification(username, email, passwordHash, role, token string) (*User, error) {
	var verifToken *string
	var verifSentAt *string
	if token != "" {
		verifToken = &token
		nowStr := time.Now().UTC().Format("2006-01-02 15:04:05")
		verifSentAt = &nowStr
	}

	query := `
	INSERT INTO users (username, email, password_hash, role, email_verified, verification_token, verification_sent_at, notify_email, created_at)
	VALUES (?, ?, ?, ?, ?, ?, ?, TRUE, CURRENT_TIMESTAMP);`

	emailVerified := false
	if token != "" {
		verifToken = &token
		nowStr := time.Now().UTC().Format("2006-01-02 15:04:05")
		verifSentAt = &nowStr
	}

	if role == "admin" || role == "bot" || username == "ia_quiniela" {
		emailVerified = true
	}

	res, err := r.db.Exec(query, username, email, passwordHash, role, emailVerified, verifToken, verifSentAt)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil || id == 0 {
		if u, getErr := r.GetUserByUsername(username); getErr == nil && u != nil {
			return u, nil
		}
		if err != nil {
			return nil, err
		}
	}
	return r.GetUserByID(id)
}

func (r *Repository) GetTeamMap() (map[int64]*Team, error) {
	r.teamMapMu.RLock()
	if len(r.teamMap) > 0 {
		m := make(map[int64]*Team, len(r.teamMap))
		for k, v := range r.teamMap {
			m[k] = v
		}
		r.teamMapMu.RUnlock()
		return m, nil
	}
	r.teamMapMu.RUnlock()

	r.teamMapMu.Lock()
	defer r.teamMapMu.Unlock()
	if len(r.teamMap) > 0 {
		m := make(map[int64]*Team, len(r.teamMap))
		for k, v := range r.teamMap {
			m[k] = v
		}
		return m, nil
	}

	teams, err := r.ListTeams()
	if err != nil {
		return nil, err
	}
	r.teamMap = make(map[int64]*Team, len(teams))
	m := make(map[int64]*Team, len(teams))
	for _, t := range teams {
		r.teamMap[t.ID] = t
		m[t.ID] = t
	}
	return m, nil
}

func (r *Repository) EnrichUser(u *User, teamMap map[int64]*Team) {
	if u == nil {
		return
	}
	if u.FavoriteTeamID != nil && *u.FavoriteTeamID > 0 {
		if teamMap == nil {
			teamMap, _ = r.GetTeamMap()
		}
		if teamMap != nil {
			u.FavoriteTeam = teamMap[*u.FavoriteTeamID]
		}
	}
	if u.FeaturedBadgeCode != "" {
		if b := GetBadgeDefinitionByCode(u.FeaturedBadgeCode); b != nil {
			u.FeaturedBadge = b
			u.FeaturedBadgeTitle = b.Name
			u.FeaturedBadgeIcon = b.Icon
		}
	}
	if u.Username == "ia_quiniela" {
		if u.Bio == "" {
			u.Bio = "🤖 Bot Oficial de IA de la Quiniela"
		}
		if u.AvatarURL == "" {
			u.AvatarURL = "/static/icons/bot_avatar.svg"
		}
	}
}

func (r *Repository) EnrichUsers(users []*User) {
	if len(users) == 0 {
		return
	}
	teamMap, _ := r.GetTeamMap()
	for _, u := range users {
		r.EnrichUser(u, teamMap)
	}
}

func (r *Repository) EnrichLeaderboardEntries(entries []*LeaderboardEntry) {
	if len(entries) == 0 {
		return
	}
	teamMap, _ := r.GetTeamMap()
	for _, e := range entries {
		if e.FavoriteTeamID != nil && *e.FavoriteTeamID > 0 && teamMap != nil {
			e.FavoriteTeam = teamMap[*e.FavoriteTeamID]
		}
		if e.FeaturedBadgeCode != "" {
			if b := GetBadgeDefinitionByCode(e.FeaturedBadgeCode); b != nil {
				e.FeaturedBadge = b
				e.FeaturedBadgeTitle = b.Name
				e.FeaturedBadgeIcon = b.Icon
			}
		}
		if e.IsAI() {
			if e.Bio == "" {
				e.Bio = "🤖 Bot Oficial de IA de la Quiniela"
			}
			if e.AvatarURL == "" {
				e.AvatarURL = "/static/icons/bot_avatar.svg"
			}
		}
	}
}

func (r *Repository) GetUserByID(id int64) (*User, error) {
	query := fmt.Sprintf(`SELECT %s FROM users WHERE id = ?`, userColumns)
	u, err := scanUserRow(r.db.QueryRow(query, id))
	if err != nil {
		return nil, err
	}
	r.EnrichUser(u, nil)
	return u, nil
}

func (r *Repository) GetUserByUsername(username string) (*User, error) {
	query := fmt.Sprintf(`SELECT %s FROM users WHERE LOWER(username) = LOWER(?)`, userColumns)
	u, err := scanUserRow(r.db.QueryRow(query, username))
	if err != nil {
		return nil, err
	}
	r.EnrichUser(u, nil)
	return u, nil
}

func (r *Repository) GetUserByEmail(email string) (*User, error) {
	query := fmt.Sprintf(`SELECT %s FROM users WHERE LOWER(email) = LOWER(?)`, userColumns)
	u, err := scanUserRow(r.db.QueryRow(query, email))
	if err != nil {
		return nil, err
	}
	r.EnrichUser(u, nil)
	return u, nil
}

func (r *Repository) SetVerificationToken(userID int64, token string) error {
	nowStr := time.Now().UTC().Format("2006-01-02 15:04:05")
	query := `UPDATE users SET verification_token = ?, verification_sent_at = ? WHERE id = ?`
	_, err := r.db.Exec(query, token, nowStr, userID)
	return err
}

func (r *Repository) VerifyUserEmail(token string) (*User, error) {
	if token == "" {
		return nil, fmt.Errorf("token cannot be empty")
	}
	query := fmt.Sprintf(`SELECT %s FROM users WHERE verification_token = ?`, userColumns)
	u, err := scanUserRow(r.db.QueryRow(query, token))
	if err != nil {
		return nil, fmt.Errorf("token de verificación no encontrado o inválido")
	}

	updateQuery := `UPDATE users SET email_verified = TRUE, verification_token = NULL, verification_sent_at = NULL WHERE id = ?`
	if _, err := r.db.Exec(updateQuery, u.ID); err != nil {
		return nil, err
	}
	u.EmailVerified = true
	u.VerificationToken = nil
	u.VerificationSentAt = nil
	return u, nil
}

func (r *Repository) SetPasswordResetToken(email, token string, expiresAt time.Time) (*User, error) {
	u, err := r.GetUserByEmail(email)
	if err != nil {
		return nil, err
	}
	expStr := expiresAt.UTC().Format("2006-01-02 15:04:05")
	query := `UPDATE users SET reset_token = ?, reset_token_expires_at = ? WHERE id = ?`
	if _, err := r.db.Exec(query, token, expStr, u.ID); err != nil {
		return nil, err
	}
	u.ResetToken = &token
	u.ResetTokenExpiresAt = &expiresAt
	return u, nil
}

func (r *Repository) GetUserByResetToken(token string) (*User, error) {
	if token == "" {
		return nil, fmt.Errorf("token cannot be empty")
	}
	query := fmt.Sprintf(`SELECT %s FROM users WHERE reset_token = ?`, userColumns)
	u, err := scanUserRow(r.db.QueryRow(query, token))
	if err != nil {
		return nil, fmt.Errorf("el enlace de restablecimiento es inválido")
	}
	if u.ResetTokenExpiresAt != nil && time.Now().UTC().After(u.ResetTokenExpiresAt.UTC()) {
		return nil, fmt.Errorf("el enlace de restablecimiento ha expirado. Por favor solicita uno nuevo")
	}
	return u, nil
}

func (r *Repository) ResetPasswordWithToken(token, newPasswordHash string) error {
	u, err := r.GetUserByResetToken(token)
	if err != nil {
		return err
	}
	return r.consumeResetToken(u.ID, token, newPasswordHash)
}

// consumeResetToken atomically applies the new password only while this exact token is still
// stored for the user, so two concurrent submissions (or a token replaced between validation
// and write) cannot both succeed.
func (r *Repository) consumeResetToken(userID int64, token, newPasswordHash string) error {
	query := `UPDATE users SET password_hash = ?, reset_token = NULL, reset_token_expires_at = NULL, token_version = token_version + 1 WHERE id = ? AND reset_token = ?`
	res, err := r.db.Exec(query, newPasswordHash, userID, token)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return fmt.Errorf("el enlace de restablecimiento ya fue utilizado o reemplazado. Por favor solicita uno nuevo")
	}
	return nil
}

func (r *Repository) UpdateUserPassword(userID int64, newPasswordHash string) error {
	query := `UPDATE users SET password_hash = ?, token_version = token_version + 1 WHERE id = ?`
	_, err := r.db.Exec(query, newPasswordHash, userID)
	return err
}

func (r *Repository) UpdateUserPreferences(userID int64, avatarURL string, favoriteTeamID *int64, notifyEmail bool, bio, featuredBadgeCode string, notifyOpts ...bool) error {
	notifyKickoff := true
	notifyRecap := true
	notifyPush := true
	if len(notifyOpts) >= 1 {
		notifyKickoff = notifyOpts[0]
	}
	if len(notifyOpts) >= 2 {
		notifyRecap = notifyOpts[1]
	}
	if len(notifyOpts) >= 3 {
		notifyPush = notifyOpts[2]
	}
	query := `UPDATE users SET avatar_url = ?, favorite_team_id = ?, notify_email = ?, bio = ?, featured_badge_code = ?, notify_kickoff = ?, notify_recap = ?, notify_push = ? WHERE id = ?`
	_, err := r.db.Exec(query, avatarURL, favoriteTeamID, notifyEmail, bio, featuredBadgeCode, notifyKickoff, notifyRecap, notifyPush, userID)
	return err
}

func (r *Repository) GetUserStats(userID int64) (*UserStats, error) {
	var totalPicks, correctPicks, totalPoints int

	statsQuery := `
	SELECT 
		COUNT(p.id),
		COALESCE(SUM(CASE WHEN p.is_correct = TRUE THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(p.points_earned + p.bonus_points), 0)
	FROM picks p
	JOIN games g ON p.game_id = g.id
	WHERE p.user_id = ? AND g.status = 'final'`

	err := r.db.QueryRow(statsQuery, userID).Scan(&totalPicks, &correctPicks, &totalPoints)
	if err != nil {
		return nil, err
	}

	accuracy := 0.0
	if totalPicks > 0 {
		accuracy = (float64(correctPicks) / float64(totalPicks)) * 100.0
	}

	return &UserStats{
		TotalPicks:   totalPicks,
		CorrectPicks: correctPicks,
		TotalPoints:  totalPoints,
		AccuracyRate: accuracy,
	}, nil
}

func (r *Repository) GetAdvancedUserStats(userID int64) (*AdvancedUserStats, error) {
	baseStats, err := r.GetUserStats(userID)
	if err != nil {
		return nil, err
	}

	adv := &AdvancedUserStats{
		UserStats: *baseStats,
		AFCStats: ConferenceStat{
			Conference: "AFC",
		},
		NFCStats: ConferenceStat{
			Conference: "NFC",
		},
		InterconfStats: ConferenceStat{
			Conference: "Interconferencia",
		},
	}

	query := `
	SELECT 
		p.is_correct,
		g.home_team_id, g.away_team_id, p.picked_team_id,
		ht.conference, at.conference,
		COALESCE(pt.code, ''), COALESCE(pt.name, ''), COALESCE(pt.logo_url, '')
	FROM picks p
	JOIN games g ON p.game_id = g.id
	JOIN teams ht ON g.home_team_id = ht.id
	JOIN teams at ON g.away_team_id = at.id
	LEFT JOIN teams pt ON p.picked_team_id = pt.id
	WHERE p.user_id = ? AND g.status = 'final'
	ORDER BY g.kickoff_time ASC, g.id ASC`

	rows, err := r.db.Query(query, userID)
	if err != nil {
		return adv, nil
	}
	defer rows.Close()

	type teamCounter struct {
		code    string
		name    string
		logo    string
		total   int
		correct int
	}
	teamMap := make(map[string]*teamCounter)

	currentStreak := 0
	maxStreak := 0

	for rows.Next() {
		var isCorrectNullable sql.NullBool
		var homeID, awayID int64
		var pickedID sql.NullInt64
		var homeConf, awayConf string
		var ptCode, ptName, ptLogo string

		if err := rows.Scan(&isCorrectNullable, &homeID, &awayID, &pickedID, &homeConf, &awayConf, &ptCode, &ptName, &ptLogo); err != nil {
			continue
		}

		isCorrect := isCorrectNullable.Valid && isCorrectNullable.Bool

		// Streaks
		if isCorrect {
			currentStreak++
			if currentStreak > maxStreak {
				maxStreak = currentStreak
			}
		} else {
			currentStreak = 0
		}

		// Conference breakdown
		if homeConf == "AFC" && awayConf == "AFC" {
			adv.AFCStats.TotalPicks++
			if isCorrect {
				adv.AFCStats.CorrectPicks++
			}
		} else if homeConf == "NFC" && awayConf == "NFC" {
			adv.NFCStats.TotalPicks++
			if isCorrect {
				adv.NFCStats.CorrectPicks++
			}
		} else {
			adv.InterconfStats.TotalPicks++
			if isCorrect {
				adv.InterconfStats.CorrectPicks++
			}
		}

		// Home vs Away pick tendency
		if pickedID.Valid {
			if pickedID.Int64 == homeID {
				adv.HomePicksTotal++
				if isCorrect {
					adv.HomePicksCorrect++
				}
			} else if pickedID.Int64 == awayID {
				adv.AwayPicksTotal++
				if isCorrect {
					adv.AwayPicksCorrect++
				}
			}

			// Team Affinity
			if ptCode != "" {
				tc, exists := teamMap[ptCode]
				if !exists {
					tc = &teamCounter{code: ptCode, name: ptName, logo: ptLogo}
					teamMap[ptCode] = tc
				}
				tc.total++
				if isCorrect {
					tc.correct++
				}
			}
		}
	}

	adv.CurrentStreak = currentStreak
	adv.MaxStreak = maxStreak

	// Compute conference accuracies
	if adv.AFCStats.TotalPicks > 0 {
		adv.AFCStats.Accuracy = (float64(adv.AFCStats.CorrectPicks) / float64(adv.AFCStats.TotalPicks)) * 100.0
	}
	if adv.NFCStats.TotalPicks > 0 {
		adv.NFCStats.Accuracy = (float64(adv.NFCStats.CorrectPicks) / float64(adv.NFCStats.TotalPicks)) * 100.0
	}
	if adv.InterconfStats.TotalPicks > 0 {
		adv.InterconfStats.Accuracy = (float64(adv.InterconfStats.CorrectPicks) / float64(adv.InterconfStats.TotalPicks)) * 100.0
	}

	// Compute home/away accuracies
	if adv.HomePicksTotal > 0 {
		adv.HomeAccuracy = (float64(adv.HomePicksCorrect) / float64(adv.HomePicksTotal)) * 100.0
	}
	if adv.AwayPicksTotal > 0 {
		adv.AwayAccuracy = (float64(adv.AwayPicksCorrect) / float64(adv.AwayPicksTotal)) * 100.0
	}

	// Identify Talisman (best team) and Nemesis (worst team)
	var bestTeam *teamCounter
	var worstTeam *teamCounter

	for _, tc := range teamMap {
		if tc.total == 0 {
			continue
		}
		acc := float64(tc.correct) / float64(tc.total)

		// Talisman: high accuracy and at least 1 correct
		if tc.correct > 0 {
			if bestTeam == nil {
				bestTeam = tc
			} else {
				bestAcc := float64(bestTeam.correct) / float64(bestTeam.total)
				if acc > bestAcc || (acc == bestAcc && tc.correct > bestTeam.correct) {
					bestTeam = tc
				}
			}
		}

		// Nemesis: failures > 0 and low accuracy
		failed := tc.total - tc.correct
		if failed > 0 {
			if worstTeam == nil {
				worstTeam = tc
			} else {
				worstAcc := float64(worstTeam.correct) / float64(worstTeam.total)
				if acc < worstAcc || (acc == worstAcc && failed > (worstTeam.total-worstTeam.correct)) {
					worstTeam = tc
				}
			}
		}
	}

	if bestTeam != nil {
		adv.TalismanTeam = &TeamAffinityStat{
			TeamCode:     bestTeam.code,
			TeamName:     bestTeam.name,
			LogoURL:      bestTeam.logo,
			TotalPicked:  bestTeam.total,
			CorrectCount: bestTeam.correct,
			Accuracy:     (float64(bestTeam.correct) / float64(bestTeam.total)) * 100.0,
		}
	}
	if worstTeam != nil {
		adv.NemesisTeam = &TeamAffinityStat{
			TeamCode:     worstTeam.code,
			TeamName:     worstTeam.name,
			LogoURL:      worstTeam.logo,
			TotalPicked:  worstTeam.total,
			CorrectCount: worstTeam.correct,
			Accuracy:     (float64(worstTeam.correct) / float64(worstTeam.total)) * 100.0,
		}
	}

	return adv, nil
}

func (r *Repository) ListUsers() ([]*User, error) {
	query := fmt.Sprintf(`SELECT %s FROM users ORDER BY username ASC`, userColumns)
	rows, err := r.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []*User
	for rows.Next() {
		u, err := scanUserRow(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	r.EnrichUsers(users)
	return users, nil
}

// ----------------------------------------------------
// Seasons & Weeks
// ----------------------------------------------------

func (r *Repository) GetActiveSeason(year int) (*Season, error) {
	query := `SELECT id, year, name, is_active FROM seasons WHERE year = ? LIMIT 1`
	var s Season
	err := r.db.QueryRow(query, year).Scan(&s.ID, &s.Year, &s.Name, &s.IsActive)
	if err == sql.ErrNoRows {
		// Auto-create season if missing
		ins := `INSERT INTO seasons (year, name, is_active) VALUES (?, ?, TRUE)`
		res, err := r.db.Exec(ins, year, fmt.Sprintf("%d NFL Season", year))
		if err != nil {
			return nil, err
		}
		id, _ := res.LastInsertId()
		if id == 0 {
			_ = r.db.QueryRow(`SELECT id FROM seasons WHERE year = ?`, year).Scan(&id)
		}
		return &Season{ID: id, Year: year, Name: fmt.Sprintf("%d NFL Season", year), IsActive: true}, nil
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (r *Repository) ListWeeks(seasonID int64) ([]*Week, error) {
	query := `SELECT id, season_id, week_number, name, status, lock_type, created_at FROM weeks WHERE season_id = ? ORDER BY week_number ASC`
	rows, err := r.db.Query(query, seasonID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var weeks []*Week
	for rows.Next() {
		var w Week
		if err := rows.Scan(&w.ID, &w.SeasonID, &w.WeekNumber, &w.Name, &w.Status, &w.LockType, &w.CreatedAt); err != nil {
			return nil, err
		}
		weeks = append(weeks, &w)
	}
	return weeks, nil
}

func (r *Repository) GetWeekByID(id int64) (*Week, error) {
	query := `SELECT id, season_id, week_number, name, status, lock_type, created_at FROM weeks WHERE id = ?`
	var w Week
	err := r.db.QueryRow(query, id).Scan(&w.ID, &w.SeasonID, &w.WeekNumber, &w.Name, &w.Status, &w.LockType, &w.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &w, nil
}

func (r *Repository) GetWeekByNumber(seasonID int64, weekNumber int) (*Week, error) {
	query := `SELECT id, season_id, week_number, name, status, lock_type, created_at FROM weeks WHERE season_id = ? AND week_number = ?`
	var w Week
	err := r.db.QueryRow(query, seasonID, weekNumber).Scan(&w.ID, &w.SeasonID, &w.WeekNumber, &w.Name, &w.Status, &w.LockType, &w.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &w, nil
}

// GetActiveWeek determines the current active week for a season based on game status, schedule,
// and the post-MNF rollover policy (holds active until Tuesday 00:00 CDMX):
// 1. Explicitly marked active week (status = 'active')
// 2. Week with games currently in progress (status = 'in_progress')
// 3. Post-MNF Hold: If the most recently finished round ended on Monday (or Sunday), hold that round active until Tuesday 00:00 CDMX so users can view recap and leaderboard
// 4. Time-window: Week whose games span around current real-world date (-2 days before first kickoff to +1 day after last kickoff)
// 5. Week with earliest upcoming scheduled games (kickoff in the future, guarded against skipping prior uncompleted weeks)
// 6. First uncompleted week (status != 'completed') in strict monotonic order (ensuring no skipping)
// 7. Fallback: Most recently completed week (latest final kickoff)
// 8. Fallback: First week of the season
func (r *Repository) GetActiveWeek(seasonID int64) (*Week, error) {
	return r.getActiveWeekAt(seasonID, time.Now())
}

func (r *Repository) getActiveWeekAt(seasonID int64, now time.Time) (*Week, error) {
	var w Week

	staleCutoff := now.Add(-LiveGameStaleAfter)

	// 1. Explicitly marked active week, unless every one of its kickoffs is older than the
	// staleness window: a week left "active" by stale data (e.g. an in-progress game ESPN no
	// longer lists) must not pin Picks/Live/Leaderboard to an old round. Weeks without games
	// are still honoured (manually activated rounds).
	queryActive := `SELECT w.id, w.season_id, w.week_number, w.name, w.status, w.lock_type, w.created_at, MAX(g.kickoff_time)
	                FROM weeks w LEFT JOIN games g ON g.week_id = w.id
	                WHERE w.season_id = ? AND w.status = 'active'
	                GROUP BY w.id, w.season_id, w.week_number, w.name, w.status, w.lock_type, w.created_at
	                ORDER BY w.week_number ASC`
	activeRows, err := r.db.Query(queryActive, seasonID)
	if err != nil {
		return nil, fmt.Errorf("querying active weeks: %w", err)
	}
	var activeFound *Week
	for activeRows.Next() {
		var candidate Week
		var lastValue any
		if err := activeRows.Scan(&candidate.ID, &candidate.SeasonID, &candidate.WeekNumber, &candidate.Name,
			&candidate.Status, &candidate.LockType, &candidate.CreatedAt, &lastValue); err != nil {
			activeRows.Close()
			return nil, fmt.Errorf("reading active week: %w", err)
		}
		if lastValue != nil {
			if last, perr := parseDatabaseTimestamp(lastValue); perr == nil && last.Before(staleCutoff) {
				continue
			}
		}
		activeFound = &candidate
		break
	}
	activeRows.Close()
	if activeFound != nil {
		return activeFound, nil
	}

	// 2. Week with games in progress, ignoring in_progress rows whose kickoff is older than the
	// staleness window (no real game lasts that long).
	queryInProgress := `SELECT w.id, w.season_id, w.week_number, w.name, w.status, w.lock_type, w.created_at, g.kickoff_time
	                    FROM weeks w
	                    JOIN games g ON g.week_id = w.id
	                    WHERE w.season_id = ? AND g.status = 'in_progress'
	                    ORDER BY g.kickoff_time ASC`
	liveRows, err := r.db.Query(queryInProgress, seasonID)
	if err != nil {
		return nil, fmt.Errorf("querying in-progress games: %w", err)
	}
	var liveFound *Week
	for liveRows.Next() {
		var candidate Week
		var kickoffValue any
		if err := liveRows.Scan(&candidate.ID, &candidate.SeasonID, &candidate.WeekNumber, &candidate.Name,
			&candidate.Status, &candidate.LockType, &candidate.CreatedAt, &kickoffValue); err != nil {
			liveRows.Close()
			return nil, fmt.Errorf("reading in-progress game week: %w", err)
		}
		if kickoff, perr := parseDatabaseTimestamp(kickoffValue); perr != nil || kickoff.Before(staleCutoff) {
			continue
		}
		liveFound = &candidate
		break
	}
	liveRows.Close()
	if liveFound != nil {
		return liveFound, nil
	}

	// 3. Post-MNF Hold: Check most recently finished round.
	// If its games finished recently and current local time is still before Tuesday 00:00 CDMX,
	// keep that round active so users can inspect final scores, tiebreakers, and rankings.
	var lastFinishedWeek Week
	var maxKickoffValue any
	queryLastFinished := `SELECT w.id, w.season_id, w.week_number, w.name, w.status, w.lock_type, w.created_at, MAX(g.kickoff_time)
	                      FROM weeks w
	                      JOIN games g ON g.week_id = w.id
	                      WHERE w.season_id = ? AND g.status IN ('final', 'cancelled')
	                        AND NOT EXISTS (SELECT 1 FROM games g2 WHERE g2.week_id = w.id AND g2.status NOT IN ('final', 'cancelled'))
	                      GROUP BY w.id
	                      ORDER BY MAX(g.kickoff_time) DESC LIMIT 1`
	if err := r.db.QueryRow(queryLastFinished, seasonID).Scan(
		&lastFinishedWeek.ID, &lastFinishedWeek.SeasonID, &lastFinishedWeek.WeekNumber,
		&lastFinishedWeek.Name, &lastFinishedWeek.Status, &lastFinishedWeek.LockType,
		&lastFinishedWeek.CreatedAt, &maxKickoffValue,
	); err == nil && maxKickoffValue != nil {
		if tLast, parseErr := parseDatabaseTimestamp(maxKickoffValue); parseErr == nil {
			loc, locErr := time.LoadLocation("America/Mexico_City")
			if locErr != nil {
				loc = time.FixedZone("CST", -6*3600)
			}
			nowLocal := now.In(loc)
			tLocal := tLast.In(loc)

			// Rollover boundary: Tuesday 00:00 CDMX immediately following the round
			var nextTuesday time.Time
			switch tLocal.Weekday() {
			case time.Monday:
				nextTuesday = time.Date(tLocal.Year(), tLocal.Month(), tLocal.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, 1)
			case time.Sunday:
				nextTuesday = time.Date(tLocal.Year(), tLocal.Month(), tLocal.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, 2)
			case time.Tuesday:
				// If game kicked off early Tuesday (or extended past midnight)
				nextTuesday = time.Date(tLocal.Year(), tLocal.Month(), tLocal.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, 1)
			}

			if !nextTuesday.IsZero() && nowLocal.Before(nextTuesday) && nowLocal.After(tLocal.Add(-6*time.Hour)) {
				return &lastFinishedWeek, nil
			}
		}
	}

	// 4. Compare the round window in Go so both SQL dialects use the same UTC boundaries.
	queryTimeWindow := `SELECT w.id, w.season_id, w.week_number, w.name, w.status, w.lock_type, w.created_at,
	                           MIN(g.kickoff_time), MAX(g.kickoff_time)
	                    FROM weeks w
	                    JOIN games g ON g.week_id = w.id
	                    WHERE w.season_id = ? AND w.status != 'completed'
	                      AND EXISTS (SELECT 1 FROM games g2 WHERE g2.week_id = w.id AND g2.status NOT IN ('final', 'cancelled'))
	                    GROUP BY w.id
	                    ORDER BY w.week_number ASC`
	rows, err := r.db.Query(queryTimeWindow, seasonID)
	if err != nil {
		return nil, fmt.Errorf("querying active week windows: %w", err)
	}
	for rows.Next() {
		var candidate Week
		var firstValue, lastValue any
		if err := rows.Scan(&candidate.ID, &candidate.SeasonID, &candidate.WeekNumber, &candidate.Name,
			&candidate.Status, &candidate.LockType, &candidate.CreatedAt, &firstValue, &lastValue); err != nil {
			rows.Close()
			return nil, fmt.Errorf("reading active week window: %w", err)
		}
		first, firstErr := parseDatabaseTimestamp(firstValue)
		last, lastErr := parseDatabaseTimestamp(lastValue)
		if firstErr != nil || lastErr != nil {
			rows.Close()
			return nil, fmt.Errorf("invalid kickoff window for week %d", candidate.ID)
		}
		if !now.Before(first.Add(-48*time.Hour)) && !now.After(last.Add(24*time.Hour)) {
			rows.Close()
			return &candidate, nil
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("reading active week windows: %w", err)
	}
	rows.Close()

	// 5. Week with earliest upcoming scheduled games (guarded against skipping prior uncompleted weeks).
	// Kickoffs are compared in Go (both SQL dialects). A "scheduled" game whose kickoff is more than
	// 24h in the past is a game pending reconciliation (postponed, moved, or not yet resolved), not an
	// upcoming one, so it must not pin the visible round to an old week.
	// staleCutoff (now - LiveGameStaleAfter) also bounds overdue "scheduled" kickoffs here.
	queryScheduled := `SELECT w.id, w.season_id, w.week_number, w.name, w.status, w.lock_type, w.created_at, g.kickoff_time
	                   FROM weeks w 
	                   JOIN games g ON g.week_id = w.id 
	                   WHERE w.season_id = ? AND g.status = 'scheduled' 
	                   ORDER BY g.kickoff_time ASC`
	var upcoming *Week
	if schedRows, err := r.db.Query(queryScheduled, seasonID); err == nil {
		for schedRows.Next() {
			var candidate Week
			var kickoffValue any
			if err := schedRows.Scan(&candidate.ID, &candidate.SeasonID, &candidate.WeekNumber, &candidate.Name,
				&candidate.Status, &candidate.LockType, &candidate.CreatedAt, &kickoffValue); err != nil {
				continue
			}
			kickoff, kErr := parseDatabaseTimestamp(kickoffValue)
			if kErr != nil || kickoff.Before(staleCutoff) {
				continue
			}
			upcoming = &candidate
			break
		}
		schedRows.Close()
	}
	if upcoming != nil {
		// Monotonic safeguard: don't leap over an earlier week that has not been played yet.
		// Earlier weeks whose last kickoff is already >24h old are only pending reconciliation
		// (they keep being retried by the syncer) and must not hold the visible round back.
		queryPrior := `SELECT w.id, w.season_id, w.week_number, w.name, w.status, w.lock_type, w.created_at, MAX(g.kickoff_time)
		               FROM weeks w
		               LEFT JOIN games g ON g.week_id = w.id
		               WHERE w.season_id = ? AND w.status != 'completed' AND w.week_number < ?
		               GROUP BY w.id, w.season_id, w.week_number, w.name, w.status, w.lock_type, w.created_at
		               ORDER BY w.week_number ASC`
		if priorRows, err := r.db.Query(queryPrior, seasonID, upcoming.WeekNumber); err == nil {
			var prior *Week
			for priorRows.Next() {
				var candidate Week
				var lastValue any
				if err := priorRows.Scan(&candidate.ID, &candidate.SeasonID, &candidate.WeekNumber, &candidate.Name,
					&candidate.Status, &candidate.LockType, &candidate.CreatedAt, &lastValue); err != nil {
					continue
				}
				if lastValue != nil {
					if last, lErr := parseDatabaseTimestamp(lastValue); lErr == nil && last.Before(staleCutoff) {
						continue
					}
				}
				prior = &candidate
				break
			}
			priorRows.Close()
			if prior != nil {
				return prior, nil
			}
		}
		return upcoming, nil
	}

	// 6. First scheduled week if any completed weeks exist (continuous progression)
	var countCompleted int
	_ = r.db.QueryRow(`SELECT COUNT(*) FROM weeks WHERE season_id = ? AND status = 'completed'`, seasonID).Scan(&countCompleted)
	if countCompleted > 0 {
		queryNextScheduled := `SELECT id, season_id, week_number, name, status, lock_type, created_at 
		                       FROM weeks 
		                       WHERE season_id = ? AND status = 'scheduled' 
		                       ORDER BY week_number ASC LIMIT 1`
		if err := r.db.QueryRow(queryNextScheduled, seasonID).Scan(&w.ID, &w.SeasonID, &w.WeekNumber, &w.Name, &w.Status, &w.LockType, &w.CreatedAt); err == nil {
			return &w, nil
		}
	}

	// 7. Most recently completed week (latest final kickoff)
	queryFinal := `SELECT w.id, w.season_id, w.week_number, w.name, w.status, w.lock_type, w.created_at 
	               FROM weeks w 
	               JOIN games g ON g.week_id = w.id 
	               WHERE w.season_id = ? AND g.status = 'final' 
	               ORDER BY g.kickoff_time DESC LIMIT 1`
	if err := r.db.QueryRow(queryFinal, seasonID).Scan(&w.ID, &w.SeasonID, &w.WeekNumber, &w.Name, &w.Status, &w.LockType, &w.CreatedAt); err == nil {
		return &w, nil
	}

	// 8. Fallback: First week of the season
	queryFirst := `SELECT id, season_id, week_number, name, status, lock_type, created_at 
	               FROM weeks WHERE season_id = ? ORDER BY week_number ASC LIMIT 1`
	if err := r.db.QueryRow(queryFirst, seasonID).Scan(&w.ID, &w.SeasonID, &w.WeekNumber, &w.Name, &w.Status, &w.LockType, &w.CreatedAt); err == nil {
		return &w, nil
	}

	return nil, fmt.Errorf("no weeks found for season %d", seasonID)
}

func (r *Repository) UpdateWeekStatus(weekID int64, status string) error {
	query := `UPDATE weeks SET status = ? WHERE id = ?`
	_, err := r.db.Exec(query, status, weekID)
	return err
}

func (r *Repository) CreateWeek(seasonID int64, weekNum int, name string) (*Week, error) {
	query := `INSERT INTO weeks (season_id, week_number, name, status, lock_type) VALUES (?, ?, ?, 'scheduled', 'per_game')`
	res, err := r.db.Exec(query, seasonID, weekNum, name)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	if id == 0 {
		_ = r.db.QueryRow(`SELECT id FROM weeks WHERE season_id = ? AND week_number = ?`, seasonID, weekNum).Scan(&id)
	}
	return r.GetWeekByID(id)
}

// ----------------------------------------------------
// Teams
// ----------------------------------------------------

func (r *Repository) ListTeams() ([]*Team, error) {
	query := `SELECT id, code, name, city, logo_url, primary_color, secondary_color, conference, division FROM teams ORDER BY city ASC, name ASC`
	rows, err := r.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var teams []*Team
	for rows.Next() {
		var t Team
		if err := rows.Scan(&t.ID, &t.Code, &t.Name, &t.City, &t.LogoURL, &t.PrimaryColor, &t.SecondaryColor, &t.Conference, &t.Division); err != nil {
			return nil, err
		}
		teams = append(teams, &t)
	}
	return teams, nil
}

func (r *Repository) GetTeamByID(id int64) (*Team, error) {
	query := `SELECT id, code, name, city, logo_url, primary_color, secondary_color, conference, division FROM teams WHERE id = ?`
	var t Team
	err := r.db.QueryRow(query, id).Scan(&t.ID, &t.Code, &t.Name, &t.City, &t.LogoURL, &t.PrimaryColor, &t.SecondaryColor, &t.Conference, &t.Division)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func (r *Repository) GetTeamByCode(code string) (*Team, error) {
	query := `SELECT id, code, name, city, logo_url, primary_color, secondary_color, conference, division FROM teams WHERE code = ?`
	var t Team
	err := r.db.QueryRow(query, code).Scan(&t.ID, &t.Code, &t.Name, &t.City, &t.LogoURL, &t.PrimaryColor, &t.SecondaryColor, &t.Conference, &t.Division)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func (r *Repository) UpsertTeam(t *Team) error {
	query := `
	INSERT INTO teams (code, name, city, logo_url, primary_color, secondary_color, conference, division)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(code) DO UPDATE SET
		name = excluded.name,
		city = excluded.city,
		logo_url = excluded.logo_url,
		primary_color = excluded.primary_color,
		secondary_color = excluded.secondary_color,
		conference = excluded.conference,
		division = excluded.division;`
	_, err := r.db.Exec(query, t.Code, t.Name, t.City, t.LogoURL, t.PrimaryColor, t.SecondaryColor, t.Conference, t.Division)
	return err
}

// ----------------------------------------------------
// Games
// ----------------------------------------------------

func (r *Repository) ListGamesByWeek(weekID int64) ([]*Game, error) {
	week, _ := r.GetWeekByID(weekID)
	weekNum := 0
	if week != nil {
		weekNum = week.WeekNumber
	}

	query := `
	SELECT g.id, g.week_id, g.espn_game_id, g.home_team_id, g.away_team_id, g.kickoff_time,
	       g.home_score, g.away_score, g.status, g.status_detail,
	       COALESCE(g.broadcast, ''), COALESCE(g.situation, ''), COALESCE(g.linescores, ''), COALESCE(g.stats_json, ''),
	       g.is_tiebreaker, g.is_locked, g.created_at,
	       ht.id, ht.code, ht.name, ht.city, ht.logo_url, ht.primary_color, ht.secondary_color, ht.conference, ht.division,
	       at.id, at.code, at.name, at.city, at.logo_url, at.primary_color, at.secondary_color, at.conference, at.division
	FROM games g
	JOIN teams ht ON g.home_team_id = ht.id
	JOIN teams at ON g.away_team_id = at.id
	WHERE g.week_id = ?
	ORDER BY g.kickoff_time ASC, g.id ASC`

	rows, err := r.db.Query(query, weekID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var games []*Game
	for rows.Next() {
		var g Game
		var ht Team
		var at Team
		var kickoffStr string

		if err := rows.Scan(
			&g.ID, &g.WeekID, &g.ESPNGameID, &g.HomeTeamID, &g.AwayTeamID, &kickoffStr,
			&g.HomeScore, &g.AwayScore, &g.Status, &g.StatusDetail,
			&g.Broadcast, &g.Situation, &g.Linescores, &g.StatsJSON,
			&g.IsTiebreaker, &g.IsLocked, &g.CreatedAt,
			&ht.ID, &ht.Code, &ht.Name, &ht.City, &ht.LogoURL, &ht.PrimaryColor, &ht.SecondaryColor, &ht.Conference, &ht.Division,
			&at.ID, &at.Code, &at.Name, &at.City, &at.LogoURL, &at.PrimaryColor, &at.SecondaryColor, &at.Conference, &at.Division,
		); err != nil {
			return nil, err
		}

		g.WeekNumber = weekNum
		g.HomeTeam = &ht
		g.AwayTeam = &at
		g.KickoffTime = parseTimeSafe(kickoffStr)

		games = append(games, &g)
	}

	return games, nil
}

func (r *Repository) GetGameByID(id int64) (*Game, error) {
	query := `
	SELECT g.id, g.week_id, g.espn_game_id, g.home_team_id, g.away_team_id, g.kickoff_time,
	       g.home_score, g.away_score, g.status, g.status_detail,
	       COALESCE(g.broadcast, ''), COALESCE(g.situation, ''), COALESCE(g.linescores, ''), COALESCE(g.stats_json, ''),
	       g.is_tiebreaker, g.is_locked, g.created_at,
	       ht.id, ht.code, ht.name, ht.city, ht.logo_url, ht.primary_color, ht.secondary_color, ht.conference, ht.division,
	       at.id, at.code, at.name, at.city, at.logo_url, at.primary_color, at.secondary_color, at.conference, at.division
	FROM games g
	JOIN teams ht ON g.home_team_id = ht.id
	JOIN teams at ON g.away_team_id = at.id
	WHERE g.id = ?`

	var g Game
	var ht Team
	var at Team
	var kickoffStr string

	err := r.db.QueryRow(query, id).Scan(
		&g.ID, &g.WeekID, &g.ESPNGameID, &g.HomeTeamID, &g.AwayTeamID, &kickoffStr,
		&g.HomeScore, &g.AwayScore, &g.Status, &g.StatusDetail,
		&g.Broadcast, &g.Situation, &g.Linescores, &g.StatsJSON,
		&g.IsTiebreaker, &g.IsLocked, &g.CreatedAt,
		&ht.ID, &ht.Code, &ht.Name, &ht.City, &ht.LogoURL, &ht.PrimaryColor, &ht.SecondaryColor, &ht.Conference, &ht.Division,
		&at.ID, &at.Code, &at.Name, &at.City, &at.LogoURL, &at.PrimaryColor, &at.SecondaryColor, &at.Conference, &at.Division,
	)
	if err != nil {
		return nil, err
	}
	g.HomeTeam = &ht
	g.AwayTeam = &at
	g.KickoffTime = parseTimeSafe(kickoffStr)
	if w, _ := r.GetWeekByID(g.WeekID); w != nil {
		g.WeekNumber = w.WeekNumber
	}
	return &g, nil
}

func (r *Repository) UpsertGameByESPNID(g *Game) error {
	if g.ESPNGameID == "" {
		return fmt.Errorf("espn_game_id is required for upsert")
	}

	var existingID int64
	err := r.db.QueryRow("SELECT id FROM games WHERE espn_game_id = ?", g.ESPNGameID).Scan(&existingID)
	if err == sql.ErrNoRows {
		// Insert
		query := `
		INSERT INTO games (week_id, espn_game_id, home_team_id, away_team_id, kickoff_time, home_score, away_score, status, status_detail, broadcast, situation, linescores, stats_json, is_tiebreaker, is_locked)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
		res, err := r.db.Exec(query, g.WeekID, g.ESPNGameID, g.HomeTeamID, g.AwayTeamID, g.KickoffTime.Format("2006-01-02 15:04:05"), g.HomeScore, g.AwayScore, g.Status, g.StatusDetail, g.Broadcast, g.Situation, g.Linescores, g.StatsJSON, g.IsTiebreaker, g.IsLocked)
		if err != nil {
			return err
		}
		if id, err := res.LastInsertId(); err == nil && id > 0 {
			g.ID = id
		} else if g.ESPNGameID != "" {
			_ = r.db.QueryRow(`SELECT id FROM games WHERE espn_game_id = ?`, g.ESPNGameID).Scan(&g.ID)
		}
		return nil
	}
	if err != nil {
		return err
	}

	// Update existing (preserve manual is_locked or is_tiebreaker if set, and only overwrite stats_json if new one is non-empty).
	// An administrator cancellation is kept while ESPN keeps listing the event as scheduled or live;
	// only an ESPN final result (the game was actually played) replaces it.
	// If ESPN reassigns the event to another week after players already submitted picks, the game
	// keeps its original competition week so those picks and their scoring are not dragged into a
	// different round. Games without picks follow ESPN's week.
	query := `
	UPDATE games SET
		week_id = CASE WHEN EXISTS (SELECT 1 FROM picks p WHERE p.game_id = games.id) THEN week_id ELSE ? END,
		home_team_id = ?,
		away_team_id = ?,
		kickoff_time = ?,
		home_score = ?,
		away_score = ?,
		status = CASE WHEN games.status = 'cancelled' AND ? != 'final' THEN 'cancelled' ELSE ? END,
		status_detail = CASE WHEN games.status = 'cancelled' AND ? != 'final' THEN status_detail ELSE ? END,
		broadcast = ?,
		situation = ?,
		linescores = ?,
		stats_json = CASE WHEN ? != '' THEN ? ELSE stats_json END
	WHERE id = ?`
	_, err = r.db.Exec(query, g.WeekID, g.HomeTeamID, g.AwayTeamID, g.KickoffTime.Format("2006-01-02 15:04:05"), g.HomeScore, g.AwayScore, g.Status, g.Status, g.Status, g.StatusDetail, g.Broadcast, g.Situation, g.Linescores, g.StatsJSON, g.StatsJSON, existingID)
	if err != nil {
		return err
	}
	g.ID = existingID
	// Reflect the week and status actually stored (they may have been preserved above).
	if err := r.db.QueryRow(`SELECT week_id, status, COALESCE(status_detail, '') FROM games WHERE id = ?`, existingID).Scan(&g.WeekID, &g.Status, &g.StatusDetail); err != nil {
		return err
	}
	return nil
}

func (r *Repository) UpdateGameStatsJSON(gameID int64, statsJSON string) error {
	query := `UPDATE games SET stats_json = ? WHERE id = ?`
	_, err := r.db.Exec(query, statsJSON, gameID)
	return err
}

func (r *Repository) UpdateGameLiveStats(gameID int64, statsJSON string, homeScore, awayScore *int, statusDetail, linescores string) error {
	query := `UPDATE games SET stats_json = ?, home_score = COALESCE(?, home_score), away_score = COALESCE(?, away_score), status_detail = CASE WHEN ? != '' THEN ? ELSE status_detail END, linescores = CASE WHEN ? != '' THEN ? ELSE linescores END WHERE id = ?`
	_, err := r.db.Exec(query, statsJSON, homeScore, awayScore, statusDetail, statusDetail, linescores, linescores, gameID)
	return err
}

func (r *Repository) UpdateGameLiveStatsWithStatus(gameID int64, statsJSON string, homeScore, awayScore *int, statusDetail, linescores, gameStatus string) error {
	query := `UPDATE games SET stats_json = ?, home_score = COALESCE(?, home_score), away_score = COALESCE(?, away_score), status_detail = CASE WHEN ? != '' THEN ? ELSE status_detail END, linescores = CASE WHEN ? != '' THEN ? ELSE linescores END, status = CASE WHEN ? != '' THEN ? ELSE status END WHERE id = ?`
	_, err := r.db.Exec(query, statsJSON, homeScore, awayScore, statusDetail, statusDetail, linescores, linescores, gameStatus, gameStatus, gameID)
	return err
}

func (r *Repository) CreateManualGame(g *Game) (*Game, error) {
	query := `
	INSERT INTO games (week_id, espn_game_id, home_team_id, away_team_id, kickoff_time, home_score, away_score, status, status_detail, is_tiebreaker, is_locked)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	res, err := r.db.Exec(query, g.WeekID, g.ESPNGameID, g.HomeTeamID, g.AwayTeamID, g.KickoffTime.UTC().Format("2006-01-02 15:04:05"), g.HomeScore, g.AwayScore, g.Status, g.StatusDetail, g.IsTiebreaker, g.IsLocked)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	if id == 0 {
		if g.ESPNGameID != "" {
			_ = r.db.QueryRow(`SELECT id FROM games WHERE espn_game_id = ?`, g.ESPNGameID).Scan(&id)
		} else {
			_ = r.db.QueryRow(`SELECT id FROM games WHERE week_id = ? AND home_team_id = ? AND away_team_id = ? ORDER BY id DESC LIMIT 1`, g.WeekID, g.HomeTeamID, g.AwayTeamID).Scan(&id)
		}
	}
	return r.GetGameByID(id)
}

func (r *Repository) UpdateGameScoreAndStatus(gameID int64, homeScore, awayScore *int, status, statusDetail string) error {
	query := `UPDATE games SET home_score = ?, away_score = ?, status = ?, status_detail = ? WHERE id = ?`
	_, err := r.db.Exec(query, homeScore, awayScore, status, statusDetail, gameID)
	return err
}

func (r *Repository) ToggleGameLock(gameID int64, locked bool) error {
	query := `UPDATE games SET is_locked = ? WHERE id = ?`
	_, err := r.db.Exec(query, locked, gameID)
	return err
}

func (r *Repository) SetGameTiebreaker(gameID int64, isTiebreaker bool) error {
	query := `UPDATE games SET is_tiebreaker = ? WHERE id = ?`
	_, err := r.db.Exec(query, isTiebreaker, gameID)
	return err
}

func (r *Repository) DeletePlaceholderSeedGames(weekID int64) error {
	query := `DELETE FROM games WHERE week_id = ? AND espn_game_id LIKE 'seed-%'`
	_, err := r.db.Exec(query, weekID)
	return err
}

// ----------------------------------------------------
// Picks
// ----------------------------------------------------

func (r *Repository) GetUserPicksForWeek(userID, weekID int64) (map[int64]*Pick, error) {
	query := `
	SELECT p.id, p.user_id, p.game_id, p.picked_team_id, p.predicted_home_score, p.predicted_away_score, p.points_earned, p.bonus_points, p.is_correct, p.updated_at,
	       COALESCE(t.code, '') as team_code
	FROM picks p
	JOIN games g ON p.game_id = g.id
	LEFT JOIN teams t ON p.picked_team_id = t.id
	WHERE p.user_id = ? AND g.week_id = ?`

	rows, err := r.db.Query(query, userID, weekID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	picksMap := make(map[int64]*Pick)
	for rows.Next() {
		var p Pick
		if err := rows.Scan(
			&p.ID, &p.UserID, &p.GameID, &p.PickedTeamID,
			&p.PredictedHomeScore, &p.PredictedAwayScore,
			&p.PointsEarned, &p.BonusPoints, &p.IsCorrect,
			&p.UpdatedAt, &p.TeamCode,
		); err != nil {
			return nil, err
		}
		picksMap[p.GameID] = &p
	}
	return picksMap, nil
}

func (r *Repository) GetUserPickForGame(userID, gameID int64) (*Pick, error) {
	query := `
	SELECT id, user_id, game_id, picked_team_id, predicted_home_score, predicted_away_score, points_earned, bonus_points, is_correct, updated_at
	FROM picks WHERE user_id = ? AND game_id = ?`
	var p Pick
	err := r.db.QueryRow(query, userID, gameID).Scan(
		&p.ID, &p.UserID, &p.GameID, &p.PickedTeamID,
		&p.PredictedHomeScore, &p.PredictedAwayScore,
		&p.PointsEarned, &p.BonusPoints, &p.IsCorrect,
		&p.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (r *Repository) SavePick(userID, gameID int64, pickedTeamID *int64, predHome, predAway *int) (*Pick, error) {
	if pickedTeamID != nil {
		game, err := r.GetGameByID(gameID)
		if err != nil {
			return nil, fmt.Errorf("loading game %d: %w", gameID, err)
		}
		if game == nil {
			return nil, errors.New("partido no encontrado")
		}
		if *pickedTeamID != game.HomeTeamID && *pickedTeamID != game.AwayTeamID {
			return nil, errors.New("equipo seleccionado no participa en este partido")
		}
	}

	query := `
	INSERT INTO picks (user_id, game_id, picked_team_id, predicted_home_score, predicted_away_score, updated_at)
	VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
	ON CONFLICT(user_id, game_id) DO UPDATE SET
		picked_team_id = COALESCE(excluded.picked_team_id, picks.picked_team_id),
		predicted_home_score = COALESCE(excluded.predicted_home_score, picks.predicted_home_score),
		predicted_away_score = COALESCE(excluded.predicted_away_score, picks.predicted_away_score),
		updated_at = CURRENT_TIMESTAMP;`

	_, err := r.db.Exec(query, userID, gameID, pickedTeamID, predHome, predAway)
	if err != nil {
		return nil, err
	}
	return r.GetUserPickForGame(userID, gameID)
}

// SavePickFull writes explicit values for picked_team_id and predicted scores without COALESCE,
// allowing deliberate score clearing or winner adjustments.
func (r *Repository) SavePickFull(userID, gameID int64, pickedTeamID *int64, predHome, predAway *int) (*Pick, error) {
	if pickedTeamID != nil {
		game, err := r.GetGameByID(gameID)
		if err != nil {
			return nil, fmt.Errorf("loading game %d: %w", gameID, err)
		}
		if game == nil {
			return nil, errors.New("partido no encontrado")
		}
		if *pickedTeamID != game.HomeTeamID && *pickedTeamID != game.AwayTeamID {
			return nil, errors.New("equipo seleccionado no participa en este partido")
		}
	}

	query := `
	INSERT INTO picks (user_id, game_id, picked_team_id, predicted_home_score, predicted_away_score, updated_at)
	VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
	ON CONFLICT(user_id, game_id) DO UPDATE SET
		picked_team_id = excluded.picked_team_id,
		predicted_home_score = excluded.predicted_home_score,
		predicted_away_score = excluded.predicted_away_score,
		updated_at = CURRENT_TIMESTAMP;`

	_, err := r.db.Exec(query, userID, gameID, pickedTeamID, predHome, predAway)
	if err != nil {
		return nil, err
	}
	return r.GetUserPickForGame(userID, gameID)
}

// DeletePick permanently removes a user's pick for a game (e.g. when unselecting on unlocked games).
func (r *Repository) DeletePick(userID, gameID int64) error {
	query := `DELETE FROM picks WHERE user_id = ? AND game_id = ?`
	_, err := r.db.Exec(query, userID, gameID)
	return err
}

func (r *Repository) ListPicksForGame(gameID int64) ([]*Pick, error) {
	teamMap, _ := r.GetTeamMap()

	query := `
	SELECT p.id, p.user_id, p.game_id, p.picked_team_id, p.predicted_home_score, p.predicted_away_score, p.points_earned, p.bonus_points, p.is_correct, p.updated_at,
	       u.id, u.username, u.email, u.role, u.avatar_url, u.favorite_team_id, COALESCE(u.bio, ''), COALESCE(u.featured_badge_code, ''),
	       COALESCE(t.code, '') as team_code
	FROM picks p
	JOIN users u ON p.user_id = u.id
	LEFT JOIN teams t ON p.picked_team_id = t.id
	WHERE p.game_id = ? AND COALESCE(u.role, 'player') != 'admin'
	ORDER BY u.username ASC`

	rows, err := r.db.Query(query, gameID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var picks []*Pick
	for rows.Next() {
		var p Pick
		var u User
		var favTeamID sql.NullInt64
		var bioStr, featBadgeStr sql.NullString
		if err := rows.Scan(
			&p.ID, &p.UserID, &p.GameID, &p.PickedTeamID,
			&p.PredictedHomeScore, &p.PredictedAwayScore,
			&p.PointsEarned, &p.BonusPoints, &p.IsCorrect,
			&p.UpdatedAt,
			&u.ID, &u.Username, &u.Email, &u.Role, &u.AvatarURL,
			&favTeamID, &bioStr, &featBadgeStr,
			&p.TeamCode,
		); err != nil {
			return nil, err
		}
		if favTeamID.Valid && favTeamID.Int64 > 0 {
			tid := favTeamID.Int64
			u.FavoriteTeamID = &tid
		}
		if bioStr.Valid {
			u.Bio = bioStr.String
		}
		if featBadgeStr.Valid {
			u.FeaturedBadgeCode = featBadgeStr.String
		}
		r.EnrichUser(&u, teamMap)
		p.User = &u
		picks = append(picks, &p)
	}
	rows.Close()
	return picks, nil
}

func (r *Repository) GetAllUsersPicksForWeek(weekID int64) ([]*UserWeekSimulationData, error) {
	query := `
	SELECT p.user_id, u.username, COALESCE(u.avatar_url, ''), p.game_id, COALESCE(p.picked_team_id, 0)
	FROM picks p
	JOIN users u ON p.user_id = u.id
	JOIN games g ON p.game_id = g.id
	WHERE g.week_id = ? AND COALESCE(u.role, 'player') != 'admin'
	ORDER BY u.username ASC`

	rows, err := r.db.Query(query, weekID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	userMap := make(map[int64]*UserWeekSimulationData)
	var userOrder []int64

	for rows.Next() {
		var uID, gID, teamID int64
		var uname, avatar string
		if err := rows.Scan(&uID, &uname, &avatar, &gID, &teamID); err != nil {
			return nil, err
		}
		data, ok := userMap[uID]
		if !ok {
			data = &UserWeekSimulationData{
				UserID:    uID,
				Username:  uname,
				AvatarURL: avatar,
				Picks:     make(map[int64]int64),
			}
			userMap[uID] = data
			userOrder = append(userOrder, uID)
		}
		if teamID > 0 {
			data.Picks[gID] = teamID
		}
	}

	result := make([]*UserWeekSimulationData, 0, len(userOrder))
	for _, id := range userOrder {
		result = append(result, userMap[id])
	}
	return result, nil
}

func (r *Repository) GetGameCommunityStats(gameID int64) (*GameCommunityStats, error) {
	game, err := r.GetGameByID(gameID)
	if err != nil {
		return nil, err
	}
	picks, err := r.ListPicksForGame(gameID)
	if err != nil {
		return nil, err
	}

	stats := &GameCommunityStats{
		TotalPicks: len(picks),
	}

	if len(picks) == 0 {
		return stats, nil
	}

	var homeCount, awayCount int
	var homeScoreSum, awayScoreSum int
	var scoreCount int

	for _, p := range picks {
		if p.PickedTeamID != nil {
			if *p.PickedTeamID == game.HomeTeamID {
				homeCount++
			} else if *p.PickedTeamID == game.AwayTeamID {
				awayCount++
			}
		}
		if p.PredictedHomeScore != nil && p.PredictedAwayScore != nil {
			homeScoreSum += *p.PredictedHomeScore
			awayScoreSum += *p.PredictedAwayScore
			scoreCount++
		}
	}

	stats.HomePicksCount = homeCount
	stats.AwayPicksCount = awayCount

	validPicks := homeCount + awayCount
	if validPicks > 0 {
		stats.HomePct = int(math.Round(float64(homeCount) / float64(validPicks) * 100.0))
		stats.AwayPct = 100 - stats.HomePct
	}

	if scoreCount > 0 {
		avgHome := math.Round((float64(homeScoreSum)/float64(scoreCount))*10) / 10
		avgAway := math.Round((float64(awayScoreSum)/float64(scoreCount))*10) / 10
		stats.AvgHomeScore = &avgHome
		stats.AvgAwayScore = &avgAway
	}

	return stats, nil
}

// GetWeekCommunityStats returns aggregated community pick stats for all games in a given week in a single query
func (r *Repository) GetWeekCommunityStats(weekID int64) (map[int64]*GameCommunityStats, error) {
	query := `
		SELECT 
			g.id,
			COUNT(p.id) as total_picks,
			COALESCE(SUM(CASE WHEN p.picked_team_id = g.home_team_id THEN 1 ELSE 0 END), 0) as home_picks,
			COALESCE(SUM(CASE WHEN p.picked_team_id = g.away_team_id THEN 1 ELSE 0 END), 0) as away_picks
		FROM games g
		LEFT JOIN (
			picks p 
			JOIN users u ON p.user_id = u.id AND COALESCE(u.role, 'player') != 'admin'
		) ON p.game_id = g.id
		WHERE g.week_id = ?
		GROUP BY g.id
	`
	rows, err := r.db.Query(query, weekID)
	if err != nil {
		return nil, fmt.Errorf("querying week community stats: %w", err)
	}
	defer rows.Close()

	result := make(map[int64]*GameCommunityStats)
	for rows.Next() {
		var gameID int64
		var total, home, away int
		if err := rows.Scan(&gameID, &total, &home, &away); err != nil {
			return nil, fmt.Errorf("scanning week community stats row: %w", err)
		}

		st := &GameCommunityStats{
			TotalPicks:     total,
			HomePicksCount: home,
			AwayPicksCount: away,
		}
		valid := home + away
		if valid > 0 {
			st.HomePct = int(math.Round(float64(home) / float64(valid) * 100.0))
			st.AwayPct = 100 - st.HomePct
		}
		result[gameID] = st
	}

	return result, nil
}

func (r *Repository) GetHeadToHeadComparison(weekID, userAID, userBID int64) (*HeadToHeadComparison, error) {
	userA, err := r.GetUserByID(userAID)
	if err != nil {
		return nil, fmt.Errorf("user A not found: %w", err)
	}
	userB, err := r.GetUserByID(userBID)
	if err != nil {
		return nil, fmt.Errorf("user B not found: %w", err)
	}
	if userA.IsAdmin() || userB.IsAdmin() {
		return nil, fmt.Errorf("las cuentas de administración no participan en duelos directos")
	}
	week, err := r.GetWeekByID(weekID)
	if err != nil {
		return nil, fmt.Errorf("week not found: %w", err)
	}

	games, err := r.ListGamesByWeek(weekID)
	if err != nil {
		return nil, fmt.Errorf("listing games: %w", err)
	}

	teams, err := r.ListTeams()
	if err != nil {
		return nil, fmt.Errorf("listing teams: %w", err)
	}
	teamMap := make(map[int64]*Team)
	for _, t := range teams {
		teamMap[t.ID] = t
	}

	picksA, err := r.GetUserPicksForWeek(userAID, weekID)
	if err != nil {
		return nil, fmt.Errorf("listing user A picks: %w", err)
	}
	picksB, err := r.GetUserPicksForWeek(userBID, weekID)
	if err != nil {
		return nil, fmt.Errorf("listing user B picks: %w", err)
	}

	scoringCfg, _ := r.GetScoringConfig()
	winnerPts := 10
	lockMode := "per_game"
	if scoringCfg != nil {
		if scoringCfg.WinnerPoints > 0 {
			winnerPts = scoringCfg.WinnerPoints
		}
		if scoringCfg.LockMode != "" {
			lockMode = scoringCfg.LockMode
		}
	}

	var firstKickoff *time.Time
	if len(games) > 0 {
		earliest := games[0].KickoffTime
		for _, g := range games[1:] {
			if g.KickoffTime.Before(earliest) {
				earliest = g.KickoffTime
			}
		}
		firstKickoff = &earliest
	}
	now := time.Now()

	var matchups []*HeadToHeadMatchup
	agreements := 0
	divergences := 0
	userATotal := 0
	userBTotal := 0
	pointsAtStake := 0

	for _, g := range games {
		pA := picksA[g.ID]
		pB := picksB[g.ID]

		isLocked := g.IsGameOrWeekLocked(now, lockMode, firstKickoff)
		isMaskedForFairPlay := !isLocked

		var teamA, teamB *Team
		if pA != nil && pA.PickedTeamID != nil {
			teamA = teamMap[*pA.PickedTeamID]
		}
		if pB != nil && pB.PickedTeamID != nil && !isMaskedForFairPlay {
			teamB = teamMap[*pB.PickedTeamID]
		}

		ptsA := 0
		if pA != nil {
			ptsA = pA.PointsEarned + pA.BonusPoints
			userATotal += ptsA
		}
		ptsB := 0
		if pB != nil {
			ptsB = pB.PointsEarned + pB.BonusPoints
			userBTotal += ptsB
		}

		isDivergent := false
		if isLocked {
			if (pA != nil && pA.PickedTeamID != nil) || (pB != nil && pB.PickedTeamID != nil) {
				if pA == nil || pA.PickedTeamID == nil || pB == nil || pB.PickedTeamID == nil {
					isDivergent = true
				} else if *pA.PickedTeamID != *pB.PickedTeamID {
					isDivergent = true
				}
			}

			if isDivergent {
				divergences++
				if g.Status != "final" {
					pointsAtStake += winnerPts
				}
			} else if (pA != nil && pA.PickedTeamID != nil) && (pB != nil && pB.PickedTeamID != nil) {
				agreements++
			}
		}

		matchupPB := pB
		matchupTeamB := teamB
		if isMaskedForFairPlay {
			matchupPB = nil
			matchupTeamB = nil
			ptsB = 0
		}

		m := &HeadToHeadMatchup{
			Game:                g,
			UserAPick:           pA,
			UserBPick:           matchupPB,
			UserAPickedTeam:     teamA,
			UserBPickedTeam:     matchupTeamB,
			IsDivergent:         isDivergent,
			UserAPoints:         ptsA,
			UserBPoints:         ptsB,
			IsLive:              g.Status == "in_progress",
			IsFinal:             g.Status == "final",
			IsMaskedForFairPlay: isMaskedForFairPlay,
		}
		matchups = append(matchups, m)
	}

	return &HeadToHeadComparison{
		UserA:           userA,
		UserB:           userB,
		Week:            week,
		Matchups:        matchups,
		TotalGames:      len(games),
		AgreementsCount: agreements,
		DivergenceCount: divergences,
		UserATotalPts:   userATotal,
		UserBTotalPts:   userBTotal,
		PointsAtStake:   pointsAtStake,
	}, nil
}

func (r *Repository) ListAllPicksForWeek(weekID int64) ([]*Pick, error) {
	query := `
	SELECT p.id, p.user_id, p.game_id, p.picked_team_id, p.predicted_home_score, p.predicted_away_score, p.points_earned, p.bonus_points, p.is_correct, p.updated_at,
	       u.id, u.username, u.email, u.role, u.avatar_url
	FROM picks p
	JOIN games g ON p.game_id = g.id
	JOIN users u ON p.user_id = u.id
	WHERE g.week_id = ?`

	rows, err := r.db.Query(query, weekID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var picks []*Pick
	for rows.Next() {
		var p Pick
		var u User
		if err := rows.Scan(
			&p.ID, &p.UserID, &p.GameID, &p.PickedTeamID,
			&p.PredictedHomeScore, &p.PredictedAwayScore,
			&p.PointsEarned, &p.BonusPoints, &p.IsCorrect,
			&p.UpdatedAt,
			&u.ID, &u.Username, &u.Email, &u.Role, &u.AvatarURL,
		); err != nil {
			return nil, err
		}
		p.User = &u
		picks = append(picks, &p)
	}
	return picks, nil
}

func (r *Repository) UpdatePickPoints(pickID int64, pointsEarned, bonusPoints int, isCorrect *bool) error {
	query := `UPDATE picks SET points_earned = ?, bonus_points = ?, is_correct = ? WHERE id = ?`
	_, err := r.db.Exec(query, pointsEarned, bonusPoints, isCorrect, pickID)
	return err
}

func (r *Repository) UpdatePickPointsTx(tx *Tx, pickID int64, pointsEarned, bonusPoints int, isCorrect *bool) error {
	query := `UPDATE picks SET points_earned = ?, bonus_points = ?, is_correct = ? WHERE id = ?`
	_, err := tx.Exec(query, pointsEarned, bonusPoints, isCorrect, pickID)
	return err
}

// ----------------------------------------------------
// Leaderboards
// ----------------------------------------------------

func (r *Repository) UpsertWeeklyLeaderboard(entry *LeaderboardEntry, weekID int64) error {
	query := `
	INSERT INTO weekly_leaderboard (week_id, user_id, total_points, correct_picks, total_picks, tiebreaker_error, tiebreaker_winner_correct, rank, updated_at)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
	ON CONFLICT(week_id, user_id) DO UPDATE SET
		total_points = excluded.total_points,
		correct_picks = excluded.correct_picks,
		total_picks = excluded.total_picks,
		tiebreaker_error = excluded.tiebreaker_error,
		tiebreaker_winner_correct = excluded.tiebreaker_winner_correct,
		rank = excluded.rank,
		updated_at = CURRENT_TIMESTAMP;`

	_, err := r.db.Exec(query, weekID, entry.UserID, entry.TotalPoints, entry.CorrectPicks, entry.TotalPicks, entry.TiebreakerError, entry.TiebreakerWinnerCorrect, entry.Rank)
	return err
}

func (r *Repository) UpsertWeeklyLeaderboardTx(tx *Tx, entry *LeaderboardEntry, weekID int64) error {
	query := `
	INSERT INTO weekly_leaderboard (week_id, user_id, total_points, correct_picks, total_picks, tiebreaker_error, tiebreaker_winner_correct, rank, updated_at)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
	ON CONFLICT(week_id, user_id) DO UPDATE SET
		total_points = excluded.total_points,
		correct_picks = excluded.correct_picks,
		total_picks = excluded.total_picks,
		tiebreaker_error = excluded.tiebreaker_error,
		tiebreaker_winner_correct = excluded.tiebreaker_winner_correct,
		rank = excluded.rank,
		updated_at = CURRENT_TIMESTAMP;`

	_, err := tx.Exec(query, weekID, entry.UserID, entry.TotalPoints, entry.CorrectPicks, entry.TotalPicks, entry.TiebreakerError, entry.TiebreakerWinnerCorrect, entry.Rank)
	return err
}

func (r *Repository) GetWeeklyLeaderboard(weekID int64) ([]*LeaderboardEntry, error) {
	query := `
	SELECT wl.rank, wl.user_id, u.username, u.avatar_url, wl.total_points, wl.correct_picks, wl.total_picks, wl.tiebreaker_error, COALESCE(wl.tiebreaker_winner_correct, FALSE),
	       u.favorite_team_id, COALESCE(u.bio, ''), COALESCE(u.featured_badge_code, '')
	FROM weekly_leaderboard wl
	JOIN users u ON wl.user_id = u.id
	WHERE wl.week_id = ? AND COALESCE(u.role, 'player') != 'admin' AND (u.email_verified = TRUE OR u.role = 'bot' OR u.username = 'ia_quiniela')
	ORDER BY wl.total_points DESC, wl.correct_picks DESC, wl.tiebreaker_winner_correct DESC, wl.tiebreaker_error ASC, u.username ASC`

	rows, err := r.db.Query(query, weekID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var entries []*LeaderboardEntry
	for rows.Next() {
		var e LeaderboardEntry
		var favTeamID sql.NullInt64
		var bioStr, featBadgeStr sql.NullString
		if err := rows.Scan(
			&e.Rank, &e.UserID, &e.Username, &e.AvatarURL,
			&e.TotalPoints, &e.CorrectPicks, &e.TotalPicks,
			&e.TiebreakerError, &e.TiebreakerWinnerCorrect,
			&favTeamID, &bioStr, &featBadgeStr,
		); err != nil {
			return nil, err
		}
		if favTeamID.Valid && favTeamID.Int64 > 0 {
			tid := favTeamID.Int64
			e.FavoriteTeamID = &tid
		}
		if bioStr.Valid {
			e.Bio = bioStr.String
		}
		if featBadgeStr.Valid {
			e.FeaturedBadgeCode = featBadgeStr.String
		}
		if e.TotalPicks > 0 {
			e.WinPercentage = (float64(e.CorrectPicks) / float64(e.TotalPicks)) * 100.0
		}
		e.HasTiebreaker = e.TiebreakerError >= 0 && e.TiebreakerError < 999
		entries = append(entries, &e)
	}
	rows.Close()

	// Standard competition ranking (1224 ranking) for weekly standings:
	// The AI Bot (@ia_quiniela) participates as a ghost/reference benchmark:
	// it appears in its score position, but does NOT consume human rank or displace human competitors from the podium.
	humanRankCounter := 0
	var prevHuman *LeaderboardEntry
	for _, entry := range entries {
		entry.IsBot = (entry.Username == "ia_quiniela")
		if entry.IsBot {
			entry.Rank = 0
			continue
		}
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

	r.EnrichLeaderboardEntries(entries)
	return entries, nil
}

func (r *Repository) GetSeasonLeaderboard(seasonID int64) ([]*LeaderboardEntry, error) {
	query := `
	SELECT u.id, u.username, u.avatar_url,
	       COALESCE(SUM(wl.total_points), 0) as grand_total_points,
	       COALESCE(SUM(wl.correct_picks), 0) as grand_correct_picks,
	       COALESCE(SUM(wl.total_picks), 0) as grand_total_picks,
	       u.favorite_team_id, COALESCE(u.bio, ''), COALESCE(u.featured_badge_code, '')
	FROM users u
	LEFT JOIN (
	    weekly_leaderboard wl
	    JOIN weeks w ON wl.week_id = w.id AND w.season_id = ?
	) ON u.id = wl.user_id
	WHERE COALESCE(u.role, 'player') != 'admin' AND (u.email_verified = TRUE OR u.role = 'bot' OR u.username = 'ia_quiniela') AND (u.username != 'ia_quiniela' OR wl.user_id IS NOT NULL)
	GROUP BY u.id, u.username, u.avatar_url, u.favorite_team_id, u.bio, u.featured_badge_code
	ORDER BY grand_total_points DESC, 
	         grand_correct_picks DESC, 
	         COALESCE((CAST(COALESCE(SUM(wl.correct_picks), 0) AS FLOAT) / NULLIF(COALESCE(SUM(wl.total_picks), 0), 0)), 0.0) DESC, 
	         u.username ASC`

	rows, err := r.db.Query(query, seasonID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var entries []*LeaderboardEntry
	for rows.Next() {
		var e LeaderboardEntry
		var favTeamID sql.NullInt64
		var bioStr, featBadgeStr sql.NullString
		if err := rows.Scan(
			&e.UserID, &e.Username, &e.AvatarURL,
			&e.TotalPoints, &e.CorrectPicks, &e.TotalPicks,
			&favTeamID, &bioStr, &featBadgeStr,
		); err != nil {
			return nil, err
		}
		if favTeamID.Valid && favTeamID.Int64 > 0 {
			tid := favTeamID.Int64
			e.FavoriteTeamID = &tid
		}
		if bioStr.Valid {
			e.Bio = bioStr.String
		}
		if featBadgeStr.Valid {
			e.FeaturedBadgeCode = featBadgeStr.String
		}
		if e.TotalPicks > 0 {
			e.WinPercentage = (float64(e.CorrectPicks) / float64(e.TotalPicks)) * 100.0
		}
		e.TiebreakerError = 0
		e.HasTiebreaker = false // Season standings do not use weekly MNF tiebreaker
		entries = append(entries, &e)
	}
	rows.Close()

	// Standard competition ranking (1224 ranking) for season standings with Ghost Ranking for bot:
	humanRankCounter := 0
	var prevHuman *LeaderboardEntry
	for _, entry := range entries {
		entry.IsBot = (entry.Username == "ia_quiniela")
		if entry.IsBot {
			entry.Rank = 0
			continue
		}
		humanRankCounter++
		if prevHuman != nil && entry.TotalPoints == prevHuman.TotalPoints &&
			entry.CorrectPicks == prevHuman.CorrectPicks &&
			math.Abs(entry.WinPercentage-prevHuman.WinPercentage) < 0.001 {
			entry.Rank = prevHuman.Rank
		} else {
			entry.Rank = humanRankCounter
		}
		prevHuman = entry
	}

	r.EnrichLeaderboardEntries(entries)
	return entries, nil
}

// GetUserSeasonPriorPoints returns points accumulated by each user in weeks strictly prior to beforeWeekNumber
func (r *Repository) GetUserSeasonPriorPoints(seasonID int64, beforeWeekNumber int) (map[int64]int, error) {
	query := `
	SELECT wl.user_id, COALESCE(SUM(wl.total_points), 0)
	FROM weekly_leaderboard wl
	JOIN weeks w ON wl.week_id = w.id
	WHERE w.season_id = ? AND w.week_number < ?
	GROUP BY wl.user_id`
	rows, err := r.db.Query(query, seasonID, beforeWeekNumber)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	res := make(map[int64]int)
	for rows.Next() {
		var uid int64
		var pts int
		if err := rows.Scan(&uid, &pts); err == nil {
			res[uid] = pts
		}
	}
	return res, nil
}

// CountFutureSeasonGames counts unfinalized games in weeks strictly after afterWeekNumber
func (r *Repository) CountFutureSeasonGames(seasonID int64, afterWeekNumber int) (int, error) {
	query := `
	SELECT COUNT(*)
	FROM games g
	JOIN weeks w ON g.week_id = w.id
	WHERE w.season_id = ? AND w.week_number > ? AND g.status NOT IN ('final', 'cancelled')`
	var count int
	err := r.db.QueryRow(query, seasonID, afterWeekNumber).Scan(&count)
	return count, err
}

// Helpers
// Aggregate timestamps are strings in SQLite and time.Time values in pgx.
func parseDatabaseTimestamp(value any) (time.Time, error) {
	if t, ok := value.(time.Time); ok {
		return t.UTC(), nil
	}
	var text string
	switch v := value.(type) {
	case string:
		text = v
	case []byte:
		text = string(v)
	default:
		return time.Time{}, fmt.Errorf("unsupported timestamp type %T", value)
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999-07:00", "2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, text); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid database timestamp %q", text)
}

func parseTimeSafe(tStr string) time.Time {
	formats := []string{
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02T15:04Z",
		"2006-01-02T15:04:05Z",
		time.RFC3339,
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02",
	}
	for _, layout := range formats {
		if t, err := time.Parse(layout, tStr); err == nil {
			return t
		}
	}
	return time.Now()
}

// ----------------------------------------------------
// Notifications & Reminders
// ----------------------------------------------------

func (r *Repository) GetUsersWithPendingPicks(weekID int64) ([]*User, error) {
	query := `
	SELECT u.id, u.username, u.email, u.password_hash, u.role, u.created_at, u.notify_email, u.notify_kickoff, u.notify_recap
	FROM users u
	WHERE COALESCE(u.role, 'player') != 'admin'
	AND (
		SELECT COUNT(*) FROM picks p 
		JOIN games g ON p.game_id = g.id 
		WHERE p.user_id = u.id AND g.week_id = ? AND (p.picked_team_id IS NOT NULL OR (p.predicted_home_score IS NOT NULL AND p.predicted_away_score IS NOT NULL))
	) < (
		SELECT COUNT(*) FROM games WHERE week_id = ?
	)
	AND (SELECT COUNT(*) FROM games WHERE week_id = ?) > 0
	ORDER BY u.username ASC`

	rows, err := r.db.Query(query, weekID, weekID, weekID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []*User
	for rows.Next() {
		var u User
		var createdAtStr string
		var notifyKickoff sql.NullBool
		var notifyRecap sql.NullBool
		if err := rows.Scan(&u.ID, &u.Username, &u.Email, &u.PasswordHash, &u.Role, &createdAtStr, &u.NotifyEmail, &notifyKickoff, &notifyRecap); err != nil {
			return nil, err
		}
		u.CreatedAt = parseTimeSafe(createdAtStr)
		u.NotifyKickoff = true
		if notifyKickoff.Valid {
			u.NotifyKickoff = notifyKickoff.Bool
		}
		u.NotifyRecap = true
		if notifyRecap.Valid {
			u.NotifyRecap = notifyRecap.Bool
		}
		users = append(users, &u)
	}
	return users, nil
}

func (r *Repository) HasUserReceivedReminder(userID, weekID int64, reminderType string) (bool, error) {
	var count int
	err := r.db.QueryRow(`SELECT COUNT(*) FROM notification_logs WHERE user_id = ? AND week_id = ? AND reminder_type = ?`, userID, weekID, reminderType).Scan(&count)
	return count > 0, err
}

func (r *Repository) LogReminderSent(userID, weekID int64, reminderType string) error {
	query := `INSERT INTO notification_logs (user_id, week_id, reminder_type, sent_at) VALUES (?, ?, ?, CURRENT_TIMESTAMP)`
	_, err := r.db.Exec(query, userID, weekID, reminderType)
	return err
}

// ----------------------------------------------------
// In-App Notifications
// ----------------------------------------------------

func (r *Repository) CreateInAppNotification(userID int64, title, message, link, notifType string) (*InAppNotification, error) {
	query := `INSERT INTO in_app_notifications (user_id, title, message, link, type, is_read, created_at) VALUES (?, ?, ?, ?, ?, FALSE, CURRENT_TIMESTAMP)`
	res, err := r.db.Exec(query, userID, title, message, link, notifType)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil || id == 0 {
		_ = r.db.QueryRow(`SELECT id FROM in_app_notifications WHERE user_id = ? ORDER BY id DESC LIMIT 1`, userID).Scan(&id)
	}
	return &InAppNotification{
		ID:        id,
		UserID:    userID,
		Title:     title,
		Message:   message,
		Link:      link,
		Type:      notifType,
		IsRead:    false,
		CreatedAt: time.Now(),
	}, nil
}

func (r *Repository) ListUserNotifications(userID int64, limit int) ([]*InAppNotification, error) {
	if limit <= 0 {
		limit = 20
	}
	query := `
	SELECT id, user_id, title, message, link, type, is_read, created_at
	FROM in_app_notifications
	WHERE user_id = ?
	ORDER BY created_at DESC, id DESC
	LIMIT ?`

	rows, err := r.db.Query(query, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var notifs []*InAppNotification
	for rows.Next() {
		var n InAppNotification
		var createdAtStr string
		if err := rows.Scan(&n.ID, &n.UserID, &n.Title, &n.Message, &n.Link, &n.Type, &n.IsRead, &createdAtStr); err != nil {
			return nil, err
		}
		n.CreatedAt = parseTimeSafe(createdAtStr)
		notifs = append(notifs, &n)
	}
	return notifs, nil
}

func (r *Repository) GetUnreadNotificationsCount(userID int64) (int, error) {
	var count int
	err := r.db.QueryRow(`SELECT COUNT(*) FROM in_app_notifications WHERE user_id = ? AND is_read = FALSE`, userID).Scan(&count)
	return count, err
}

func (r *Repository) MarkNotificationAsRead(notifID, userID int64) error {
	query := `UPDATE in_app_notifications SET is_read = TRUE WHERE id = ? AND user_id = ?`
	_, err := r.db.Exec(query, notifID, userID)
	return err
}

func (r *Repository) MarkAllNotificationsAsRead(userID int64) error {
	query := `UPDATE in_app_notifications SET is_read = TRUE WHERE user_id = ? AND is_read = FALSE`
	_, err := r.db.Exec(query, userID)
	return err
}

// ----------------------------------------------------
// Web Push Subscriptions (RFC 8292 / VAPID)
// ----------------------------------------------------

func (r *Repository) SavePushSubscription(sub *PushSubscription) error {
	query := `
	INSERT INTO push_subscriptions (user_id, endpoint, p256dh, auth, user_agent, created_at)
	VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
	ON CONFLICT(endpoint) DO UPDATE SET
		user_id = excluded.user_id,
		p256dh = excluded.p256dh,
		auth = excluded.auth,
		user_agent = excluded.user_agent,
		created_at = CURRENT_TIMESTAMP;`
	_, err := r.db.Exec(query, sub.UserID, sub.Endpoint, sub.P256dh, sub.Auth, sub.UserAgent)
	return err
}

func (r *Repository) DeletePushSubscription(endpoint string) error {
	query := `DELETE FROM push_subscriptions WHERE endpoint = ?`
	_, err := r.db.Exec(query, endpoint)
	return err
}

func (r *Repository) DeleteUserPushSubscription(userID int64, endpoint string) error {
	query := `DELETE FROM push_subscriptions WHERE user_id = ? AND endpoint = ?`
	_, err := r.db.Exec(query, userID, endpoint)
	return err
}

func (r *Repository) GetUserPushSubscriptions(userID int64) ([]*PushSubscription, error) {
	query := `SELECT id, user_id, endpoint, p256dh, auth, user_agent, created_at FROM push_subscriptions WHERE user_id = ? ORDER BY created_at DESC`
	rows, err := r.db.Query(query, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var subs []*PushSubscription
	for rows.Next() {
		var s PushSubscription
		var createdAtStr string
		if err := rows.Scan(&s.ID, &s.UserID, &s.Endpoint, &s.P256dh, &s.Auth, &s.UserAgent, &createdAtStr); err != nil {
			return nil, err
		}
		s.CreatedAt = parseTimeSafe(createdAtStr)
		subs = append(subs, &s)
	}
	return subs, rows.Err()
}

func (r *Repository) GetAllPushSubscriptions() ([]*PushSubscription, error) {
	query := `SELECT id, user_id, endpoint, p256dh, auth, user_agent, created_at FROM push_subscriptions ORDER BY created_at DESC`
	rows, err := r.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var subs []*PushSubscription
	for rows.Next() {
		var s PushSubscription
		var createdAtStr string
		if err := rows.Scan(&s.ID, &s.UserID, &s.Endpoint, &s.P256dh, &s.Auth, &s.UserAgent, &createdAtStr); err != nil {
			return nil, err
		}
		s.CreatedAt = parseTimeSafe(createdAtStr)
		subs = append(subs, &s)
	}
	return subs, rows.Err()
}

func (r *Repository) GetUpcomingKickoffForWeek(weekID int64, now time.Time) (*time.Time, *Game, error) {
	games, err := r.ListGamesByWeek(weekID)
	if err != nil || len(games) == 0 {
		return nil, nil, err
	}

	var earliest *time.Time
	var earliestGame *Game
	for _, g := range games {
		if g.KickoffTime.After(now) {
			if earliest == nil || g.KickoffTime.Before(*earliest) {
				t := g.KickoffTime
				earliest = &t
				earliestGame = g
			}
		}
	}
	return earliest, earliestGame, nil
}

func (r *Repository) GetWeeklyRecapData(weekID int64, userID int64) (*WeeklyRecapData, error) {
	week, err := r.GetWeekByID(weekID)
	if err != nil {
		return nil, fmt.Errorf("week not found: %w", err)
	}

	lbEntries, err := r.GetWeeklyLeaderboard(weekID)
	if err != nil {
		return nil, fmt.Errorf("loading weekly leaderboard: %w", err)
	}

	seasonEntries, _ := r.GetSeasonLeaderboard(week.SeasonID)

	// Season rank lookup map
	seasonRankMap := make(map[int64]int)
	seasonPtsMap := make(map[int64]int)
	for _, se := range seasonEntries {
		seasonRankMap[se.UserID] = se.Rank
		seasonPtsMap[se.UserID] = se.TotalPoints
	}

	// Build podium (up to 3 distinct ranks / players)
	var podium []*PodiumEntry
	for i, entry := range lbEntries {
		if i >= 3 {
			break
		}
		teamCode := ""
		if entry.FavoriteTeam != nil {
			teamCode = entry.FavoriteTeam.Code
		}
		isBot := entry.IsAI()
		podium = append(podium, &PodiumEntry{
			Rank:             entry.Rank,
			UserID:           entry.UserID,
			Username:         entry.Username,
			AvatarURL:        entry.AvatarURL,
			FavoriteTeamCode: teamCode,
			TotalPoints:      entry.TotalPoints,
			CorrectPicks:     entry.CorrectPicks,
			TotalPicks:       entry.TotalPicks,
			TiebreakerError:  entry.TiebreakerError,
			IsBot:            isBot,
		})
	}

	// Build UserRecapStats for the requested user
	var userStats *UserRecapStats
	for _, entry := range lbEntries {
		if entry.UserID == userID {
			acc := 0
			if entry.TotalPicks > 0 {
				acc = int(math.Round(float64(entry.CorrectPicks) / float64(entry.TotalPicks) * 100))
			}
			userStats = &UserRecapStats{
				WeeklyRank:       entry.Rank,
				TotalPoints:      entry.TotalPoints,
				CorrectPicks:     entry.CorrectPicks,
				TotalGames:       entry.TotalPicks,
				AccuracyPercent:  acc,
				TiebreakerPoints: 0,
				HasTiebreaker:    entry.HasTiebreaker,
				SeasonRank:       seasonRankMap[userID],
				SeasonTotalPts:   seasonPtsMap[userID],
			}
			break
		}
	}

	// Look up Next Week info
	nextWeekNumber := week.WeekNumber + 1
	nextWeekName := fmt.Sprintf("Semana %d", nextWeekNumber)
	nextWeekKickoff := ""
	if nextWeek, err := r.GetWeekByNumber(week.SeasonID, nextWeekNumber); err == nil && nextWeek != nil {
		nextWeekName = nextWeek.Name
		nextGames, _ := r.ListGamesByWeek(nextWeek.ID)
		if len(nextGames) > 0 {
			earliest := nextGames[0].KickoffTime
			for _, ng := range nextGames[1:] {
				if ng.KickoffTime.Before(earliest) {
					earliest = ng.KickoffTime
				}
			}
			nextWeekKickoff = earliest.Format("Monday 02 Jan, 03:04 PM MST")
		}
	}

	return &WeeklyRecapData{
		WeekID:            weekID,
		WeekNumber:        week.WeekNumber,
		WeekName:          week.Name,
		Podium:            podium,
		TotalParticipants: len(lbEntries),
		UserRecap:         userStats,
		NextWeekNumber:    nextWeekNumber,
		NextWeekName:      nextWeekName,
		NextWeekKickoff:   nextWeekKickoff,
	}, nil
}

func (r *Repository) SetUserEmailVerified(userID int64, verified bool) error {
	v := verified
	query := `UPDATE users SET email_verified = ? WHERE id = ?`
	_, err := r.db.Exec(query, v, userID)
	return err
}

func (r *Repository) SetUserRole(userID int64, role string) error {
	if role != "admin" && role != "player" {
		return fmt.Errorf("invalid role: %s", role)
	}
	query := `UPDATE users SET role = ? WHERE id = ?`
	_, err := r.db.Exec(query, role, userID)
	return err
}

func (r *Repository) SetUserBetaTester(userID int64, isBeta bool) error {
	v := isBeta
	query := `UPDATE users SET is_beta_tester = ? WHERE id = ?`
	_, err := r.db.Exec(query, v, userID)
	return err
}

func (r *Repository) AdminUpdateUser(userID int64, username, email, role string, emailVerified, isBetaTester bool, favoriteTeamID *int64, bio string, newPasswordHash string) error {
	if role != "admin" && role != "player" {
		return fmt.Errorf("rol inválido: %s", role)
	}

	// Check if username or email is already taken by another account
	var count int
	err := r.db.QueryRow(`SELECT COUNT(*) FROM users WHERE (username = ? OR email = ?) AND id != ?`, username, email, userID).Scan(&count)
	if err != nil {
		return err
	}
	if count > 0 {
		return fmt.Errorf("el nombre de usuario o correo electrónico ya está en uso por otra cuenta")
	}

	verifVal := emailVerified
	betaVal := isBetaTester

	if newPasswordHash != "" {
		query := `UPDATE users SET username = ?, email = ?, role = ?, email_verified = ?, is_beta_tester = ?, favorite_team_id = ?, bio = ?, password_hash = ?, token_version = token_version + 1 WHERE id = ?`
		_, err = r.db.Exec(query, username, email, role, verifVal, betaVal, favoriteTeamID, bio, newPasswordHash, userID)
	} else {
		query := `UPDATE users SET username = ?, email = ?, role = ?, email_verified = ?, is_beta_tester = ?, favorite_team_id = ?, bio = ? WHERE id = ?`
		_, err = r.db.Exec(query, username, email, role, verifVal, betaVal, favoriteTeamID, bio, userID)
	}
	return err
}

func (r *Repository) AdminDeleteUser(userID int64) error {
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Safe transactional cascaded deletion across all user-related tables
	cleanupQueries := []string{
		`DELETE FROM in_app_notifications WHERE user_id = ?`,
		`DELETE FROM notification_logs WHERE user_id = ?`,
		`DELETE FROM user_achievements WHERE user_id = ?`,
		`DELETE FROM weekly_leaderboard WHERE user_id = ?`,
		`DELETE FROM picks WHERE user_id = ?`,
		`DELETE FROM users WHERE id = ?`,
	}

	for _, q := range cleanupQueries {
		if _, err := tx.Exec(q, userID); err != nil {
			return fmt.Errorf("executing %s: %w", q, err)
		}
	}

	return tx.Commit()
}

func (r *Repository) BulkSetUserVerification(userIDs []int64, verified bool) error {
	if len(userIDs) == 0 {
		return nil
	}
	v := verified
	placeholders := make([]string, len(userIDs))
	args := make([]interface{}, len(userIDs)+1)
	args[0] = v
	for i, id := range userIDs {
		placeholders[i] = "?"
		args[i+1] = id
	}
	query := fmt.Sprintf(`UPDATE users SET email_verified = ? WHERE id IN (%s)`, strings.Join(placeholders, ","))
	_, err := r.db.Exec(query, args...)
	return err
}

func (r *Repository) BulkSetUserBeta(userIDs []int64, isBeta bool) error {
	if len(userIDs) == 0 {
		return nil
	}
	v := isBeta
	placeholders := make([]string, len(userIDs))
	args := make([]interface{}, len(userIDs)+1)
	args[0] = v
	for i, id := range userIDs {
		placeholders[i] = "?"
		args[i+1] = id
	}
	query := fmt.Sprintf(`UPDATE users SET is_beta_tester = ? WHERE id IN (%s)`, strings.Join(placeholders, ","))
	_, err := r.db.Exec(query, args...)
	return err
}

func (r *Repository) BulkSetUserRole(userIDs []int64, role string) error {
	if role != "admin" && role != "player" {
		return fmt.Errorf("invalid role: %s", role)
	}
	if len(userIDs) == 0 {
		return nil
	}
	placeholders := make([]string, len(userIDs))
	args := make([]interface{}, len(userIDs)+1)
	args[0] = role
	for i, id := range userIDs {
		placeholders[i] = "?"
		args[i+1] = id
	}
	query := fmt.Sprintf(`UPDATE users SET role = ? WHERE id IN (%s)`, strings.Join(placeholders, ","))
	_, err := r.db.Exec(query, args...)
	return err
}

func (r *Repository) BulkDeleteUsers(userIDs []int64) error {
	if len(userIDs) == 0 {
		return nil
	}
	placeholders := make([]string, len(userIDs))
	args := make([]interface{}, len(userIDs))
	for i, id := range userIDs {
		placeholders[i] = "?"
		args[i] = id
	}
	inClause := strings.Join(placeholders, ",")

	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	cleanupQueries := []string{
		`DELETE FROM in_app_notifications WHERE user_id IN (%s)`,
		`DELETE FROM notification_logs WHERE user_id IN (%s)`,
		`DELETE FROM user_achievements WHERE user_id IN (%s)`,
		`DELETE FROM weekly_leaderboard WHERE user_id IN (%s)`,
		`DELETE FROM picks WHERE user_id IN (%s)`,
		`DELETE FROM users WHERE id IN (%s)`,
	}

	for _, qTemplate := range cleanupQueries {
		q := fmt.Sprintf(qTemplate, inClause)
		if _, err := tx.Exec(q, args...); err != nil {
			return fmt.Errorf("bulk delete executing %s: %w", q, err)
		}
	}

	return tx.Commit()
}

func (r *Repository) GetUsersByIDs(userIDs []int64) ([]*User, error) {
	if len(userIDs) == 0 {
		return []*User{}, nil
	}
	placeholders := make([]string, len(userIDs))
	args := make([]interface{}, len(userIDs))
	for i, id := range userIDs {
		placeholders[i] = "?"
		args[i] = id
	}
	query := fmt.Sprintf(`SELECT %s FROM users WHERE id IN (%s)`, userColumns, strings.Join(placeholders, ","))
	rows, err := r.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []*User
	for rows.Next() {
		u, err := scanUserRow(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	r.EnrichUsers(users)
	return users, nil
}

func (r *Repository) GetUserWeeklySummaries(weekID int64) ([]*UserWeeklySummary, error) {
	users, err := r.ListUsers()
	if err != nil {
		return nil, err
	}

	games, err := r.ListGamesByWeek(weekID)
	if err != nil {
		return nil, err
	}
	totalGames := len(games)

	var tiebreakerGameID int64
	for _, g := range games {
		if g.IsTiebreaker {
			tiebreakerGameID = g.ID
			break
		}
	}

	var summaries []*UserWeeklySummary
	for _, u := range users {
		if u.IsAdmin() {
			continue
		}
		picks, _ := r.GetUserPicksForWeek(u.ID, weekID)
		completed := 0
		hasTb := false
		totalPts := 0
		for _, p := range picks {
			if p.PickedTeamID != nil {
				completed++
			}
			if tiebreakerGameID > 0 && p.GameID == tiebreakerGameID {
				if p.PredictedHomeScore != nil && p.PredictedAwayScore != nil {
					hasTb = true
				}
			}
			totalPts += p.PointsEarned + p.BonusPoints
		}

		summaries = append(summaries, &UserWeeklySummary{
			User:           u,
			CompletedPicks: completed,
			TotalGames:     totalGames,
			HasTiebreaker:  hasTb,
			TotalPoints:    totalPts,
		})
	}

	return summaries, nil
}

func (r *Repository) GetPicksExportDataForWeek(weekID int64) ([]*PickExportRow, error) {
	query := `
	SELECT u.username, u.email, w.week_number,
	       at.code as away_code, ht.code as home_code,
	       COALESCE(pt.code, '') as picked_code,
	       p.predicted_away_score, p.predicted_home_score,
	       g.away_score, g.home_score,
	       COALESCE(p.points_earned, 0), COALESCE(p.bonus_points, 0),
	       g.status, COALESCE(p.updated_at, g.created_at)
	FROM users u
	CROSS JOIN games g
	JOIN weeks w ON g.week_id = w.id
	JOIN teams ht ON g.home_team_id = ht.id
	JOIN teams at ON g.away_team_id = at.id
	LEFT JOIN picks p ON p.user_id = u.id AND p.game_id = g.id
	LEFT JOIN teams pt ON p.picked_team_id = pt.id
	WHERE g.week_id = ? AND COALESCE(u.role, 'player') != 'admin'
	ORDER BY u.username ASC, g.kickoff_time ASC, g.id ASC`

	rows, err := r.db.Query(query, weekID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var exportRows []*PickExportRow
	for rows.Next() {
		var row PickExportRow
		var updatedAtStr string
		if err := rows.Scan(
			&row.Username, &row.Email, &row.WeekNumber,
			&row.AwayTeamCode, &row.HomeTeamCode,
			&row.PickedTeamCode,
			&row.PredictedAwayScore, &row.PredictedHomeScore,
			&row.ActualAwayScore, &row.ActualHomeScore,
			&row.PointsEarned, &row.BonusPoints,
			&row.GameStatus, &updatedAtStr,
		); err != nil {
			return nil, err
		}
		row.UpdatedAt = parseTimeSafe(updatedAtStr)
		exportRows = append(exportRows, &row)
	}
	return exportRows, nil
}

// GetFeaturedLiveGame returns the primary game to highlight in matchcast (live in_progress, tiebreaker, or upcoming)
func (r *Repository) GetFeaturedLiveGame(weekID int64) (*Game, error) {
	games, err := r.ListGamesByWeek(weekID)
	if err != nil || len(games) == 0 {
		return nil, err
	}
	// 1. Any in_progress game?
	for _, g := range games {
		if g.Status == "in_progress" {
			return g, nil
		}
	}
	// 2. Any tiebreaker game?
	for _, g := range games {
		if g.IsTiebreaker {
			return g, nil
		}
	}
	// 3. First game of week
	return games[0], nil
}

// GetUserRank returns user's rank in the overall standings and the total number of players
func (r *Repository) GetUserRank(userID int64, seasonID int64) (int, int, error) {
	entries, err := r.GetSeasonLeaderboard(seasonID)
	if err != nil {
		return 0, 0, err
	}
	total := len(entries)
	for _, e := range entries {
		if e.UserID == userID {
			return e.Rank, total, nil
		}
	}
	return 0, total, nil
}

// GetUserWeeklyBreakdown returns the historical performance per week for dashboard charts
func (r *Repository) GetUserWeeklyBreakdown(userID int64, seasonID int64) ([]*UserWeeklyPerformance, error) {
	query := `
	SELECT w.id, w.week_number, w.name,
	       COALESCE(wl.total_points, 0),
	       COALESCE(wl.correct_picks, 0),
	       COALESCE(wl.total_picks, 0),
	       COALESCE(wl.rank, 0)
	FROM weeks w
	LEFT JOIN weekly_leaderboard wl ON w.id = wl.week_id AND wl.user_id = ?
	WHERE w.season_id = ?
	ORDER BY w.week_number ASC`

	rows, err := r.db.Query(query, userID, seasonID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []*UserWeeklyPerformance
	for rows.Next() {
		var p UserWeeklyPerformance
		if err := rows.Scan(&p.WeekID, &p.WeekNumber, &p.WeekName, &p.Points, &p.CorrectPicks, &p.TotalGames, &p.Rank); err != nil {
			return nil, err
		}
		if p.TotalGames > 0 {
			p.AccuracyRate = (float64(p.CorrectPicks) / float64(p.TotalGames)) * 100.0
		}
		result = append(result, &p)
	}
	return result, nil
}

// ----------------------------------------------------
// Picks Matrix
// ----------------------------------------------------

// GetPicksMatrixForWeek compiles all participants and their picks across all games of a week
func (r *Repository) GetPicksMatrixForWeek(weekID int64, currentUserID int64) (*PicksMatrixData, error) {
	week, err := r.GetWeekByID(weekID)
	if err != nil || week == nil {
		return nil, fmt.Errorf("semana no encontrada")
	}

	games, err := r.ListGamesByWeek(weekID)
	if err != nil {
		return nil, err
	}

	scoringCfg, _ := r.GetScoringConfig()
	now := time.Now()

	var firstKickoff *time.Time
	for _, g := range games {
		if !g.KickoffTime.IsZero() {
			if firstKickoff == nil || g.KickoffTime.Before(*firstKickoff) {
				t := g.KickoffTime
				firstKickoff = &t
			}
		}
	}

	effectiveFirstKickoff := firstKickoff
	if week.WeekNumber == 1 && effectiveFirstKickoff != nil && effectiveFirstKickoff.Before(Week1GraceDeadline) && now.Before(Week1GraceDeadline) {
		effectiveFirstKickoff = &Week1GraceDeadline
	}

	isFullWeekLocked := false
	if scoringCfg.LockMode == "full_week" && effectiveFirstKickoff != nil {
		isFullWeekLocked = now.After(*effectiveFirstKickoff) || now.Equal(*effectiveFirstKickoff)
	}

	// Fetch players (excluding admin accounts)
	usersQuery := `
	SELECT id, username, email, COALESCE(avatar_url, ''), role, favorite_team_id, COALESCE(bio, ''), COALESCE(featured_badge_code, '')
	FROM users
	WHERE COALESCE(role, 'player') != 'admin'
	ORDER BY username ASC`
	uRows, err := r.db.Query(usersQuery)
	if err != nil {
		return nil, err
	}
	defer uRows.Close()

	var players []*User
	for uRows.Next() {
		var u User
		var favTeamID sql.NullInt64
		var bioStr, featBadgeStr sql.NullString
		if err := uRows.Scan(&u.ID, &u.Username, &u.Email, &u.AvatarURL, &u.Role, &favTeamID, &bioStr, &featBadgeStr); err != nil {
			return nil, err
		}
		if favTeamID.Valid && favTeamID.Int64 > 0 {
			tid := favTeamID.Int64
			u.FavoriteTeamID = &tid
		}
		if bioStr.Valid {
			u.Bio = bioStr.String
		}
		if featBadgeStr.Valid {
			u.FeaturedBadgeCode = featBadgeStr.String
		}
		players = append(players, &u)
	}
	r.EnrichUsers(players)

	// Fetch all picks for games in this week
	picksQuery := `
	SELECT p.id, p.user_id, p.game_id, p.picked_team_id, p.predicted_away_score, p.predicted_home_score,
	       p.points_earned, p.bonus_points, p.is_correct
	FROM picks p
	JOIN games g ON p.game_id = g.id
	WHERE g.week_id = ?`
	pRows, err := r.db.Query(picksQuery, weekID)
	if err != nil {
		return nil, err
	}
	defer pRows.Close()

	picksMap := make(map[int64]map[int64]*Pick)
	for pRows.Next() {
		var p Pick
		if err := pRows.Scan(&p.ID, &p.UserID, &p.GameID, &p.PickedTeamID, &p.PredictedAwayScore, &p.PredictedHomeScore,
			&p.PointsEarned, &p.BonusPoints, &p.IsCorrect); err != nil {
			return nil, err
		}
		if picksMap[p.UserID] == nil {
			picksMap[p.UserID] = make(map[int64]*Pick)
		}
		picksMap[p.UserID][p.GameID] = &p
	}

	var rows []*PicksMatrixRow
	for _, player := range players {
		if player.Username == "ia_quiniela" && len(picksMap[player.ID]) == 0 {
			continue
		}
		row := &PicksMatrixRow{
			User:      player,
			IsCurrent: currentUserID > 0 && currentUserID == player.ID,
			Cells:     make([]*PicksMatrixCell, 0, len(games)),
		}

		userPicks := picksMap[player.ID]
		for _, g := range games {
			isGameLocked := g.IsGameOrWeekLocked(now, scoringCfg.LockMode, firstKickoff)
			isRevealed := isGameLocked || isFullWeekLocked || (currentUserID > 0 && currentUserID == player.ID)

			cell := &PicksMatrixCell{
				GameID:       g.ID,
				IsTiebreaker: g.IsTiebreaker,
				IsRevealed:   isRevealed,
			}

			if userPicks != nil {
				if pick, ok := userPicks[g.ID]; ok {
					cell.HasPick = true
					pick.InferWinnerFromScores(g)

					if isRevealed {
						cell.PickedTeamID = pick.PickedTeamID
						if pick.PickedTeamID != nil {
							if *pick.PickedTeamID == g.HomeTeamID && g.HomeTeam != nil {
								cell.PickedTeamCode = g.HomeTeam.Code
								cell.PickedTeamLogo = g.HomeTeam.LogoURL
							} else if *pick.PickedTeamID == g.AwayTeamID && g.AwayTeam != nil {
								cell.PickedTeamCode = g.AwayTeam.Code
								cell.PickedTeamLogo = g.AwayTeam.LogoURL
							}
						}
						if g.IsTiebreaker {
							cell.AwayScore = pick.PredictedAwayScore
							cell.HomeScore = pick.PredictedHomeScore
						}
						cell.IsCorrect = pick.IsCorrect
						row.TotalPoints += pick.PointsEarned + pick.BonusPoints
						if pick.IsCorrect != nil && *pick.IsCorrect {
							row.TotalCorrect++
						}
					}
				}
			}
			row.Cells = append(row.Cells, cell)
		}
		rows = append(rows, row)
	}

	sort.Slice(rows, func(i, j int) bool {
		if rows[i].TotalPoints != rows[j].TotalPoints {
			return rows[i].TotalPoints > rows[j].TotalPoints
		}
		if rows[i].TotalCorrect != rows[j].TotalCorrect {
			return rows[i].TotalCorrect > rows[j].TotalCorrect
		}
		return rows[i].User.Username < rows[j].User.Username
	})

	var currentUserPts int = 0
	for idx, rRow := range rows {
		rRow.Rank = idx + 1
		if rRow.IsCurrent {
			currentUserPts = rRow.TotalPoints
		}
	}

	// Compute consensus for each game in the week
	consensusList := make([]*MatrixGameConsensus, 0, len(games))
	for _, g := range games {
		isGameLocked := g.IsGameOrWeekLocked(now, scoringCfg.LockMode, firstKickoff)
		isRevealed := isGameLocked || isFullWeekLocked

		mgc := &MatrixGameConsensus{
			GameID: g.ID,
		}

		if isRevealed {
			var awayPicks, homePicks int
			for _, rRow := range rows {
				for _, cell := range rRow.Cells {
					if cell.GameID == g.ID && cell.HasPick && cell.PickedTeamID != nil {
						if *cell.PickedTeamID == g.AwayTeamID {
							awayPicks++
						} else if *cell.PickedTeamID == g.HomeTeamID {
							homePicks++
						}
					}
				}
			}
			total := awayPicks + homePicks
			mgc.AwayPicks = awayPicks
			mgc.HomePicks = homePicks
			mgc.TotalPicks = total
			if total > 0 {
				mgc.AwayPct = int(math.Round(float64(awayPicks) / float64(total) * 100))
				mgc.HomePct = int(math.Round(float64(homePicks) / float64(total) * 100))
				if awayPicks >= homePicks && g.AwayTeam != nil {
					mgc.LeadingTeamCode = g.AwayTeam.Code
					mgc.LeadingPct = mgc.AwayPct
				} else if homePicks > awayPicks && g.HomeTeam != nil {
					mgc.LeadingTeamCode = g.HomeTeam.Code
					mgc.LeadingPct = mgc.HomePct
				}
			}
		}
		consensusList = append(consensusList, mgc)
	}

	weeks, _ := r.ListWeeks(week.SeasonID)

	return &PicksMatrixData{
		Week:             week,
		Weeks:            weeks,
		Games:            games,
		Rows:             rows,
		Consensus:        consensusList,
		TotalPlayers:     len(rows),
		IsFullWeekLocked: isFullWeekLocked,
		CurrentUserPts:   currentUserPts,
	}, nil
}

// ----------------------------------------------------
// Gamification & Achievements
// ----------------------------------------------------

// AwardAchievement grants an achievement to a user if not already earned
func (r *Repository) AwardAchievement(userID int64, badgeCode, badgeName, badgeDesc, icon string, weekNumber *int) (bool, error) {
	// Guard against duplicate awards for both weekly and seasonal badges
	var exists int
	var checkErr error
	if weekNumber == nil {
		checkErr = r.db.QueryRow(`
			SELECT 1 FROM user_achievements 
			WHERE user_id = ? AND badge_code = ? AND week_number IS NULL 
			LIMIT 1`, userID, badgeCode).Scan(&exists)
	} else {
		checkErr = r.db.QueryRow(`
			SELECT 1 FROM user_achievements 
			WHERE user_id = ? AND badge_code = ? AND week_number = ? 
			LIMIT 1`, userID, badgeCode, *weekNumber).Scan(&exists)
	}
	if checkErr == nil && exists == 1 {
		return false, nil // Already awarded
	}

	query := `
	INSERT INTO user_achievements (user_id, badge_code, badge_name, badge_desc, icon, week_number, unlocked_at)
	VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)`

	res, err := r.db.Exec(query, userID, badgeCode, badgeName, badgeDesc, icon, weekNumber)
	if err != nil {
		// Handle concurrent unique index conflicts gracefully
		return false, nil
	}
	affected, _ := res.RowsAffected()
	return affected > 0, nil
}

// GetUserAchievements returns all unlocked achievements for a specific user
func (r *Repository) GetUserAchievements(userID int64) ([]*UserAchievement, error) {
	query := `
	SELECT id, user_id, badge_code, badge_name, badge_desc, icon, week_number, unlocked_at
	FROM user_achievements
	WHERE user_id = ?
	ORDER BY unlocked_at DESC, id DESC`

	rows, err := r.db.Query(query, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var achievements []*UserAchievement
	for rows.Next() {
		var a UserAchievement
		var unlockedStr string
		if err := rows.Scan(&a.ID, &a.UserID, &a.BadgeCode, &a.BadgeName, &a.BadgeDesc, &a.Icon, &a.WeekNumber, &unlockedStr); err != nil {
			return nil, err
		}
		a.UnlockedAt = parseTimeSafe(unlockedStr)
		achievements = append(achievements, &a)
	}
	return achievements, nil
}

// GetAllUserAchievements returns a map of user_id -> slice of achievements
func (r *Repository) GetAllUserAchievements() (map[int64][]*UserAchievement, error) {
	query := `
	SELECT id, user_id, badge_code, badge_name, badge_desc, icon, week_number, unlocked_at
	FROM user_achievements
	ORDER BY unlocked_at DESC`

	rows, err := r.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make(map[int64][]*UserAchievement)
	for rows.Next() {
		var a UserAchievement
		var unlockedStr string
		if err := rows.Scan(&a.ID, &a.UserID, &a.BadgeCode, &a.BadgeName, &a.BadgeDesc, &a.Icon, &a.WeekNumber, &unlockedStr); err != nil {
			return nil, err
		}
		a.UnlockedAt = parseTimeSafe(unlockedStr)
		result[a.UserID] = append(result[a.UserID], &a)
	}
	return result, nil
}

// ----------------------------------------------------
// Head-to-Head Season History
// ----------------------------------------------------

// GetHeadToHeadSeasonHistory compiles head-to-head records across all finished weeks of a season
func (r *Repository) GetHeadToHeadSeasonHistory(userAID, userBID, seasonID int64) (*H2HSeasonHistory, error) {
	userA, err := r.GetUserByID(userAID)
	if err != nil || userA == nil {
		return nil, fmt.Errorf("usuario A no encontrado")
	}
	userB, err := r.GetUserByID(userBID)
	if err != nil || userB == nil {
		return nil, fmt.Errorf("usuario B no encontrado")
	}

	query := `
	SELECT w.week_number, w.name,
	       COALESCE(wlA.total_points, 0) as a_pts,
	       COALESCE(wlB.total_points, 0) as b_pts
	FROM weeks w
	LEFT JOIN weekly_leaderboard wlA ON w.id = wlA.week_id AND wlA.user_id = ?
	LEFT JOIN weekly_leaderboard wlB ON w.id = wlB.week_id AND wlB.user_id = ?
	WHERE w.season_id = ?
	  AND (wlA.user_id IS NOT NULL OR wlB.user_id IS NOT NULL)
	  AND (
	      w.status = 'final'
	      OR NOT EXISTS (SELECT 1 FROM games g WHERE g.week_id = w.id AND g.status NOT IN ('final', 'cancelled'))
	  )
	ORDER BY w.week_number ASC`

	rows, err := r.db.Query(query, userAID, userBID, seasonID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	history := &H2HSeasonHistory{
		UserA: userA,
		UserB: userB,
	}

	for rows.Next() {
		var res H2HWeekResult
		if err := rows.Scan(&res.WeekNumber, &res.WeekName, &res.UserAPoints, &res.UserBPoints); err != nil {
			return nil, err
		}
		history.UserATotalPoints += res.UserAPoints
		history.UserBTotalPoints += res.UserBPoints

		if res.UserAPoints > res.UserBPoints {
			res.Winner = "user_a"
			history.UserAWins++
		} else if res.UserBPoints > res.UserAPoints {
			res.Winner = "user_b"
			history.UserBWins++
		} else {
			res.Winner = "tie"
			history.Ties++
		}
		history.WeekResults = append(history.WeekResults, &res)
	}

	if history.UserAWins > history.UserBWins {
		history.LeaderStatus = "a_leads"
	} else if history.UserBWins > history.UserAWins {
		history.LeaderStatus = "b_leads"
	} else {
		history.LeaderStatus = "tied"
	}

	// Calculate streaks & max margin
	streakWinner := ""
	streakCount := 0
	maxMargin := 0
	maxMarginWeek := 0
	maxMarginWinner := ""

	for i := len(history.WeekResults) - 1; i >= 0; i-- {
		w := history.WeekResults[i]
		if w.Winner == "tie" {
			break
		}
		if streakWinner == "" {
			streakWinner = w.Winner
			streakCount = 1
		} else if streakWinner == w.Winner {
			streakCount++
		} else {
			break
		}
	}

	for _, w := range history.WeekResults {
		margin := w.UserAPoints - w.UserBPoints
		if margin < 0 {
			margin = -margin
		}
		if margin > maxMargin {
			maxMargin = margin
			maxMarginWeek = w.WeekNumber
			maxMarginWinner = w.Winner
		}
	}

	history.CurrentStreakWinner = streakWinner
	history.CurrentStreakCount = streakCount
	history.MaxMargin = maxMargin
	history.MaxMarginWeek = maxMarginWeek
	history.MaxMarginWinner = maxMarginWinner

	return history, nil
}

// ----------------------------------------------------
// AI Game Forecasts & Odds Consensus
// ----------------------------------------------------

func (r *Repository) SaveGameForecast(f *GameForecast) error {
	query := `
	INSERT INTO game_forecasts (
		game_id, elo_home_prob, elo_away_prob, elo_spread,
		proj_home_score, proj_away_score, predicted_winner_id,
		vegas_favorite_id, vegas_spread, consensus_level,
		espn_available, sources_summary, audit_notes, calculated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
	ON CONFLICT(game_id) DO UPDATE SET
		elo_home_prob = excluded.elo_home_prob,
		elo_away_prob = excluded.elo_away_prob,
		elo_spread = excluded.elo_spread,
		proj_home_score = excluded.proj_home_score,
		proj_away_score = excluded.proj_away_score,
		predicted_winner_id = excluded.predicted_winner_id,
		vegas_favorite_id = excluded.vegas_favorite_id,
		vegas_spread = excluded.vegas_spread,
		consensus_level = excluded.consensus_level,
		espn_available = excluded.espn_available,
		sources_summary = excluded.sources_summary,
		audit_notes = excluded.audit_notes,
		calculated_at = CURRENT_TIMESTAMP;`

	_, err := r.db.Exec(query,
		f.GameID, f.EloHomeProb, f.EloAwayProb, f.EloSpread,
		f.ProjHomeScore, f.ProjAwayScore, f.PredictedWinnerID,
		f.VegasFavoriteID, f.VegasSpread, f.ConsensusLevel,
		f.ESPNAvailable, f.SourcesSummary, f.AuditNotes,
	)
	return err
}

func (r *Repository) GetGameForecast(gameID int64) (*GameForecast, error) {
	query := `
	SELECT f.game_id, f.elo_home_prob, f.elo_away_prob, f.elo_spread,
	       f.proj_home_score, f.proj_away_score, f.predicted_winner_id,
	       f.vegas_favorite_id, f.vegas_spread, f.consensus_level,
	       f.espn_available, f.sources_summary, f.audit_notes, f.calculated_at,
	       t.id, t.name, t.city, t.code, t.primary_color, t.secondary_color, t.logo_url
	FROM game_forecasts f
	JOIN teams t ON f.predicted_winner_id = t.id
	WHERE f.game_id = ?`

	var f GameForecast
	var calcAtStr string
	var team Team
	err := r.db.QueryRow(query, gameID).Scan(
		&f.GameID, &f.EloHomeProb, &f.EloAwayProb, &f.EloSpread,
		&f.ProjHomeScore, &f.ProjAwayScore, &f.PredictedWinnerID,
		&f.VegasFavoriteID, &f.VegasSpread, &f.ConsensusLevel,
		&f.ESPNAvailable, &f.SourcesSummary, &f.AuditNotes, &calcAtStr,
		&team.ID, &team.Name, &team.City, &team.Code, &team.PrimaryColor, &team.SecondaryColor, &team.LogoURL,
	)
	if err != nil {
		return nil, err
	}
	f.CalculatedAt = parseTimeSafe(calcAtStr)
	f.PredictedWinner = &team
	return &f, nil
}

func (r *Repository) GetWeekForecasts(weekID int64) (map[int64]*GameForecast, error) {
	query := `
	SELECT f.game_id, f.elo_home_prob, f.elo_away_prob, f.elo_spread,
	       f.proj_home_score, f.proj_away_score, f.predicted_winner_id,
	       f.vegas_favorite_id, f.vegas_spread, f.consensus_level,
	       f.espn_available, f.sources_summary, f.audit_notes, f.calculated_at,
	       t.id, t.name, t.city, t.code, t.primary_color, t.secondary_color, t.logo_url
	FROM game_forecasts f
	JOIN games g ON f.game_id = g.id
	JOIN teams t ON f.predicted_winner_id = t.id
	WHERE g.week_id = ?`

	rows, err := r.db.Query(query, weekID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	forecasts := make(map[int64]*GameForecast)
	for rows.Next() {
		var f GameForecast
		var calcAtStr string
		var team Team
		if err := rows.Scan(
			&f.GameID, &f.EloHomeProb, &f.EloAwayProb, &f.EloSpread,
			&f.ProjHomeScore, &f.ProjAwayScore, &f.PredictedWinnerID,
			&f.VegasFavoriteID, &f.VegasSpread, &f.ConsensusLevel,
			&f.ESPNAvailable, &f.SourcesSummary, &f.AuditNotes, &calcAtStr,
			&team.ID, &team.Name, &team.City, &team.Code, &team.PrimaryColor, &team.SecondaryColor, &team.LogoURL,
		); err != nil {
			return nil, err
		}
		f.CalculatedAt = parseTimeSafe(calcAtStr)
		f.PredictedWinner = &team
		forecasts[f.GameID] = &f
	}
	return forecasts, nil
}

// ----------------------------------------------------
// Feature Flags
// ----------------------------------------------------

func (r *Repository) ListFeatureFlags() ([]*FeatureFlag, error) {
	query := `SELECT key, name, description, access_level, is_beta, updated_at FROM feature_flags ORDER BY key ASC`
	rows, err := r.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var flags []*FeatureFlag
	for rows.Next() {
		var f FeatureFlag
		var updatedAtStr string
		var isBetaVal bool
		if err := rows.Scan(&f.Key, &f.Name, &f.Description, &f.AccessLevel, &isBetaVal, &updatedAtStr); err != nil {
			return nil, err
		}
		f.IsBeta = isBetaVal
		f.UpdatedAt = parseTimeSafe(updatedAtStr)
		flags = append(flags, &f)
	}
	return flags, nil
}

func (r *Repository) GetFeatureFlagsMap() (map[string]*FeatureFlag, error) {
	flags, err := r.ListFeatureFlags()
	if err != nil {
		return nil, err
	}
	m := make(map[string]*FeatureFlag, len(flags))
	for _, f := range flags {
		m[f.Key] = f
	}
	return m, nil
}

func (r *Repository) GetFeatureFlag(key string) (*FeatureFlag, error) {
	query := `SELECT key, name, description, access_level, is_beta, updated_at FROM feature_flags WHERE key = ?`
	row := r.db.QueryRow(query, key)
	var f FeatureFlag
	var updatedAtStr string
	var isBetaVal bool
	if err := row.Scan(&f.Key, &f.Name, &f.Description, &f.AccessLevel, &isBetaVal, &updatedAtStr); err != nil {
		return nil, err
	}
	f.IsBeta = isBetaVal
	f.UpdatedAt = parseTimeSafe(updatedAtStr)
	return &f, nil
}

func (r *Repository) UpdateFeatureFlag(key string, accessLevel string, isBeta bool) error {
	betaVal := isBeta
	query := `UPDATE feature_flags SET access_level = ?, is_beta = ?, updated_at = CURRENT_TIMESTAMP WHERE key = ?`
	_, err := r.db.Exec(query, accessLevel, betaVal, key)
	return err
}

func (r *Repository) UpsertFeatureFlag(f *FeatureFlag) error {
	betaVal := f.IsBeta
	query := `
	INSERT INTO feature_flags (key, name, description, access_level, is_beta, updated_at)
	VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
	ON CONFLICT(key) DO UPDATE SET
		name = excluded.name,
		description = excluded.description,
		access_level = excluded.access_level,
		is_beta = excluded.is_beta,
		updated_at = CURRENT_TIMESTAMP
	`
	_, err := r.db.Exec(query, f.Key, f.Name, f.Description, f.AccessLevel, betaVal)
	return err
}

func (r *Repository) IsFeatureAccessible(key string, u *User) bool {
	f, err := r.GetFeatureFlag(key)
	if err != nil || f == nil {
		// Default to true if feature not in DB to avoid accidental lockout
		return true
	}
	return f.IsAccessibleTo(u)
}

// ----------------------------------------------------
// Team Seasonal Statistics & Standings
// ----------------------------------------------------

// CalculateLocalStandings calculates official NFL standings directly from SQLite games
func (r *Repository) CalculateLocalStandings(seasonYear int) (*SeasonStandings, error) {
	season, err := r.GetActiveSeason(seasonYear)
	if err != nil {
		return nil, err
	}

	teams, err := r.ListTeams()
	if err != nil {
		return nil, err
	}

	teamMap := make(map[int64]*TeamStanding)
	for _, t := range teams {
		teamMap[t.ID] = &TeamStanding{
			TeamID:         t.ID,
			TeamCode:       t.Code,
			TeamName:       t.Name,
			TeamCity:       t.City,
			LogoURL:        t.LogoURL,
			PrimaryColor:   t.PrimaryColor,
			SecondaryColor: t.SecondaryColor,
			Conference:     t.Conference,
			Division:       t.Division,
			Streak:         "-",
			GamesBehind:    "-",
		}
	}

	query := `
	SELECT g.home_team_id, g.away_team_id, g.home_score, g.away_score,
	       ht.conference, ht.division, at.conference, at.division
	FROM games g
	JOIN weeks w ON g.week_id = w.id
	JOIN teams ht ON g.home_team_id = ht.id
	JOIN teams at ON g.away_team_id = at.id
	WHERE w.season_id = ? AND g.status = 'final' AND g.home_score IS NOT NULL AND g.away_score IS NOT NULL
	ORDER BY w.week_number ASC, g.kickoff_time ASC`

	rows, err := r.db.Query(query, season.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type localTeamSplits struct {
		homeWins, homeLoss, homeTie int
		awayWins, awayLoss, awayTie int
		divWins, divLoss, divTie    int
		confWins, confLoss, confTie int
		history                     []string // "W", "L", "T"
	}
	splitsMap := make(map[int64]*localTeamSplits)
	for tID := range teamMap {
		splitsMap[tID] = &localTeamSplits{}
	}

	for rows.Next() {
		var hID, aID int64
		var hScore, aScore int
		var hConf, hDiv, aConf, aDiv string

		if err := rows.Scan(&hID, &aID, &hScore, &aScore, &hConf, &hDiv, &aConf, &aDiv); err != nil {
			return nil, err
		}

		hTeam, okH := teamMap[hID]
		aTeam, okA := teamMap[aID]
		if !okH || !okA {
			continue
		}

		hSplits := splitsMap[hID]
		aSplits := splitsMap[aID]

		hTeam.GamesPlayed++
		aTeam.GamesPlayed++
		hTeam.PointsFor += hScore
		hTeam.PointsAgainst += aScore
		aTeam.PointsFor += aScore
		aTeam.PointsAgainst += hScore

		isDiv := (hConf == aConf && hDiv == aDiv)
		isConf := (hConf == aConf)

		if hScore > aScore {
			hTeam.Wins++
			hSplits.homeWins++
			hSplits.history = append(hSplits.history, "W")

			aTeam.Losses++
			aSplits.awayLoss++
			aSplits.history = append(aSplits.history, "L")

			if isDiv {
				hSplits.divWins++
				aSplits.divLoss++
			}
			if isConf {
				hSplits.confWins++
				aSplits.confLoss++
			}
		} else if aScore > hScore {
			aTeam.Wins++
			aSplits.awayWins++
			aSplits.history = append(aSplits.history, "W")

			hTeam.Losses++
			hSplits.homeLoss++
			hSplits.history = append(hSplits.history, "L")

			if isDiv {
				aSplits.divWins++
				hSplits.divLoss++
			}
			if isConf {
				aSplits.confWins++
				hSplits.confLoss++
			}
		} else {
			hTeam.Ties++
			hSplits.homeTie++
			hSplits.history = append(hSplits.history, "T")

			aTeam.Ties++
			aSplits.awayTie++
			aSplits.history = append(aSplits.history, "T")

			if isDiv {
				hSplits.divTie++
				aSplits.divTie++
			}
			if isConf {
				hSplits.confTie++
				aSplits.confTie++
			}
		}
	}

	allTeams := make([]*TeamStanding, 0, len(teamMap))
	for tID, ts := range teamMap {
		ts.PointDiff = ts.PointsFor - ts.PointsAgainst
		totalDecisions := ts.Wins + ts.Losses + ts.Ties
		if totalDecisions > 0 {
			ts.WinPercent = (float64(ts.Wins) + 0.5*float64(ts.Ties)) / float64(totalDecisions)
			ts.OffensivePPG = float64(ts.PointsFor) / float64(totalDecisions)
			ts.DefensivePPG = float64(ts.PointsAgainst) / float64(totalDecisions)
		}
		ts.WinPercentFormatted = fmt.Sprintf("%.3f", ts.WinPercent)

		sp := splitsMap[tID]
		ts.HomeRecord = fmt.Sprintf("%d-%d", sp.homeWins, sp.homeLoss)
		if sp.homeTie > 0 {
			ts.HomeRecord += fmt.Sprintf("-%d", sp.homeTie)
		}
		ts.AwayRecord = fmt.Sprintf("%d-%d", sp.awayWins, sp.awayLoss)
		if sp.awayTie > 0 {
			ts.AwayRecord += fmt.Sprintf("-%d", sp.awayTie)
		}
		ts.DivisionRecord = fmt.Sprintf("%d-%d", sp.divWins, sp.divLoss)
		if sp.divTie > 0 {
			ts.DivisionRecord += fmt.Sprintf("-%d", sp.divTie)
		}
		ts.ConfRecord = fmt.Sprintf("%d-%d", sp.confWins, sp.confLoss)
		if sp.confTie > 0 {
			ts.ConfRecord += fmt.Sprintf("-%d", sp.confTie)
		}

		// Calculate streak
		if len(sp.history) > 0 {
			lastRes := sp.history[len(sp.history)-1]
			count := 0
			for i := len(sp.history) - 1; i >= 0; i-- {
				if sp.history[i] == lastRes {
					count++
				} else {
					break
				}
			}
			ts.Streak = fmt.Sprintf("%s%d", lastRes, count)
		}

		allTeams = append(allTeams, ts)
	}

	// Sort league
	sort.Slice(allTeams, func(i, j int) bool {
		if allTeams[i].WinPercent != allTeams[j].WinPercent {
			return allTeams[i].WinPercent > allTeams[j].WinPercent
		}
		if allTeams[i].Wins != allTeams[j].Wins {
			return allTeams[i].Wins > allTeams[j].Wins
		}
		return allTeams[i].PointDiff > allTeams[j].PointDiff
	})

	standings := &SeasonStandings{
		Year:        seasonYear,
		IsCurrent:   true,
		League:      allTeams,
		Conferences: make([]*ConferenceStandings, 0, 2),
		Divisions:   make([]*DivisionStandings, 0, 8),
	}

	// Group conferences
	for _, confCode := range []string{"AFC", "NFC"} {
		confName := "American Football Conference"
		if confCode == "NFC" {
			confName = "National Football Conference"
		}
		confGroup := &ConferenceStandings{
			Conference: confCode,
			Name:       confName,
			Teams:      make([]*TeamStanding, 0, 16),
		}
		for _, t := range allTeams {
			if t.Conference == confCode {
				confGroup.Teams = append(confGroup.Teams, t)
			}
		}
		for seedIdx, ct := range confGroup.Teams {
			ct.ConferenceSeed = seedIdx + 1
		}
		standings.Conferences = append(standings.Conferences, confGroup)
	}

	// Group divisions
	divNames := []struct{ conf, div, name string }{
		{"AFC", "East", "AFC Este"},
		{"AFC", "North", "AFC Norte"},
		{"AFC", "South", "AFC Sur"},
		{"AFC", "West", "AFC Oeste"},
		{"NFC", "East", "NFC Este"},
		{"NFC", "North", "NFC Norte"},
		{"NFC", "South", "NFC Sur"},
		{"NFC", "West", "NFC Oeste"},
	}
	for _, dInfo := range divNames {
		divGroup := &DivisionStandings{
			Name:       dInfo.name,
			Conference: dInfo.conf,
			Division:   dInfo.div,
			Teams:      make([]*TeamStanding, 0, 4),
		}
		for _, t := range allTeams {
			if t.Conference == dInfo.conf && t.Division == dInfo.div {
				divGroup.Teams = append(divGroup.Teams, t)
			}
		}
		for rIdx, dt := range divGroup.Teams {
			dt.Rank = rIdx + 1
		}
		standings.Divisions = append(standings.Divisions, divGroup)
	}

	// Summary
	if len(allTeams) > 0 {
		topRec := allTeams[0]
		topOff := allTeams[0]
		topDef := allTeams[0]
		bestStr := allTeams[0]
		for _, t := range allTeams {
			if t.PointsFor > topOff.PointsFor {
				topOff = t
			}
			if t.GamesPlayed > 0 && t.PointsAgainst < topDef.PointsAgainst {
				topDef = t
			}
			if strings.HasPrefix(t.Streak, "W") && (bestStr == nil || t.Wins > bestStr.Wins) {
				bestStr = t
			}
		}
		standings.Summary = &SeasonDashboardSummary{
			TopRecordTeam:  topRec,
			TopOffenseTeam: topOff,
			TopDefenseTeam: topDef,
			BestStreakTeam: bestStr,
		}
	}

	return standings, nil
}

// GetTeamCommunityStats fetches quiniela community fan affinity and pick accuracy for a team
func (r *Repository) GetTeamCommunityStats(teamID int64, seasonYear int) (*TeamCommunityStats, error) {
	team, err := r.GetTeamByID(teamID)
	if err != nil || team == nil {
		return nil, fmt.Errorf("equipo no encontrado")
	}

	// Favorite users
	favQuery := `
	SELECT id, username, email, avatar_url, role, bio
	FROM users
	WHERE favorite_team_id = ?
	ORDER BY username ASC`

	rows, err := r.db.Query(favQuery, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	stats := &TeamCommunityStats{
		TeamID:        teamID,
		TeamCode:      team.Code,
		FavoriteUsers: make([]*User, 0),
	}

	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.Email, &u.AvatarURL, &u.Role, &u.Bio); err != nil {
			return nil, err
		}
		stats.FavoriteUsers = append(stats.FavoriteUsers, &u)
	}

	// Quiniela pick record on games where this team was picked
	pickQuery := `
	SELECT COUNT(p.id) as total_picks,
	       COALESCE(SUM(CASE WHEN p.is_correct = TRUE THEN 1 ELSE 0 END), 0) as win_picks
	FROM picks p
	JOIN games g ON p.game_id = g.id
	JOIN weeks w ON g.week_id = w.id
	JOIN seasons s ON w.season_id = s.id
	WHERE s.year = ? AND p.picked_team_id = ? AND g.status = 'final'`

	var totalPicks, winPicks int
	_ = r.db.QueryRow(pickQuery, seasonYear, teamID).Scan(&totalPicks, &winPicks)

	stats.TotalPicksMade = totalPicks
	stats.WinningPicks = winPicks
	if totalPicks > 0 {
		stats.PickWinRate = int(float64(winPicks) / float64(totalPicks) * 100)
	}

	return stats, nil
}

// ListTeamGamesBySeason returns all games for a specific team in a season from SQLite
func (r *Repository) ListTeamGamesBySeason(teamCode string, seasonYear int) ([]*TeamScheduleItem, error) {
	team, err := r.GetTeamByCode(teamCode)
	if err != nil || team == nil {
		return nil, fmt.Errorf("equipo no encontrado")
	}

	query := `
	SELECT g.id, g.kickoff_time, g.home_score, g.away_score, g.status, g.status_detail,
	       COALESCE(g.broadcast, ''), w.week_number,
	       ht.id, ht.code, ht.name, ht.city, ht.logo_url,
	       at.id, at.code, at.name, at.city, at.logo_url
	FROM games g
	JOIN weeks w ON g.week_id = w.id
	JOIN seasons s ON w.season_id = s.id
	JOIN teams ht ON g.home_team_id = ht.id
	JOIN teams at ON g.away_team_id = at.id
	WHERE s.year = ? AND (g.home_team_id = ? OR g.away_team_id = ?)
	ORDER BY w.week_number ASC, g.kickoff_time ASC`

	rows, err := r.db.Query(query, seasonYear, team.ID, team.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]*TeamScheduleItem, 0)
	for rows.Next() {
		var gID int64
		var kickoffStr, status, statusDetail, broadcast string
		var weekNum int
		var hScore, aScore *int
		var htID, atID int64
		var htCode, htName, htCity, htLogo string
		var atCode, atName, atCity, atLogo string

		if err := rows.Scan(
			&gID, &kickoffStr, &hScore, &aScore, &status, &statusDetail,
			&broadcast, &weekNum,
			&htID, &htCode, &htName, &htCity, &htLogo,
			&atID, &atCode, &atName, &atCity, &atLogo,
		); err != nil {
			return nil, err
		}

		kickoff, _ := time.Parse(time.RFC3339, kickoffStr)
		if kickoff.IsZero() {
			kickoff, _ = time.Parse("2006-01-02 15:04:05", kickoffStr)
		}

		isHome := (htID == team.ID)
		var oppCode, oppName, oppCity, oppLogo string
		var teamScore, oppScore *int

		if isHome {
			oppCode = atCode
			oppName = atName
			oppCity = atCity
			oppLogo = atLogo
			teamScore = hScore
			oppScore = aScore
		} else {
			oppCode = htCode
			oppName = htName
			oppCity = htCity
			oppLogo = htLogo
			teamScore = aScore
			oppScore = hScore
		}

		result := "scheduled"
		if status == "final" && teamScore != nil && oppScore != nil {
			if *teamScore > *oppScore {
				result = "W"
			} else if *teamScore < *oppScore {
				result = "L"
			} else {
				result = "T"
			}
		} else if status == "in_progress" {
			result = "in_progress"
		}

		items = append(items, &TeamScheduleItem{
			WeekNumber:       weekNum,
			KickoffTime:      kickoff,
			KickoffFormatted: kickoff.Format("02/01 15:04"),
			OpponentCode:     oppCode,
			OpponentName:     oppName,
			OpponentCity:     oppCity,
			OpponentLogo:     oppLogo,
			IsHome:           isHome,
			HomeScore:        hScore,
			AwayScore:        aScore,
			TeamScore:        teamScore,
			OpponentScore:    oppScore,
			Result:           result,
			StatusDetail:     statusDetail,
			Broadcast:        broadcast,
		})
	}

	return items, nil
}

// GetTeamH2HComparison retrieves all head-to-head games between two teams across seasons and returns record counts
func (r *Repository) GetTeamH2HComparison(teamCodeA, teamCodeB string) ([]*TeamScheduleItem, int, int, int, error) {
	teamA, errA := r.GetTeamByCode(teamCodeA)
	teamB, errB := r.GetTeamByCode(teamCodeB)
	if errA != nil || teamA == nil || errB != nil || teamB == nil {
		return nil, 0, 0, 0, fmt.Errorf("uno o ambos equipos no encontrados")
	}

	query := `
	SELECT g.id, g.kickoff_time, g.home_score, g.away_score, g.status, g.status_detail,
	       COALESCE(g.broadcast, ''), w.week_number,
	       ht.id, ht.code, ht.name, ht.city, ht.logo_url,
	       at.id, at.code, at.name, at.city, at.logo_url
	FROM games g
	JOIN weeks w ON g.week_id = w.id
	JOIN seasons s ON w.season_id = s.id
	JOIN teams ht ON g.home_team_id = ht.id
	JOIN teams at ON g.away_team_id = at.id
	WHERE (g.home_team_id = ? AND g.away_team_id = ?) OR (g.home_team_id = ? AND g.away_team_id = ?)
	ORDER BY g.kickoff_time DESC`

	rows, err := r.db.Query(query, teamA.ID, teamB.ID, teamB.ID, teamA.ID)
	if err != nil {
		return nil, 0, 0, 0, err
	}
	defer rows.Close()

	items := make([]*TeamScheduleItem, 0)
	winsA, winsB, ties := 0, 0, 0

	for rows.Next() {
		var gID int64
		var kickoffStr, status, statusDetail, broadcast string
		var weekNum int
		var hScore, aScore *int
		var htID, atID int64
		var htCode, htName, htCity, htLogo string
		var atCode, atName, atCity, atLogo string

		if err := rows.Scan(
			&gID, &kickoffStr, &hScore, &aScore, &status, &statusDetail,
			&broadcast, &weekNum,
			&htID, &htCode, &htName, &htCity, &htLogo,
			&atID, &atCode, &atName, &atCity, &atLogo,
		); err != nil {
			return nil, 0, 0, 0, err
		}

		kickoff, _ := time.Parse(time.RFC3339, kickoffStr)
		if kickoff.IsZero() {
			kickoff, _ = time.Parse("2006-01-02 15:04:05", kickoffStr)
		}

		isTeamAHome := (htID == teamA.ID)
		var teamScore, oppScore *int
		if isTeamAHome {
			teamScore = hScore
			oppScore = aScore
		} else {
			teamScore = aScore
			oppScore = hScore
		}

		result := "scheduled"
		if status == "final" && teamScore != nil && oppScore != nil {
			if *teamScore > *oppScore {
				result = "W"
				winsA++
			} else if *teamScore < *oppScore {
				result = "L"
				winsB++
			} else {
				result = "T"
				ties++
			}
		} else if status == "in_progress" {
			result = "in_progress"
		}

		oppCode := teamCodeB
		oppName := teamB.Name
		oppCity := teamB.City
		oppLogo := teamB.LogoURL
		if !isTeamAHome {
			oppCode = teamB.Code
		}

		items = append(items, &TeamScheduleItem{
			WeekNumber:       weekNum,
			KickoffTime:      kickoff,
			KickoffFormatted: kickoff.Format("02/01/2006"),
			OpponentCode:     oppCode,
			OpponentName:     oppName,
			OpponentCity:     oppCity,
			OpponentLogo:     oppLogo,
			IsHome:           isTeamAHome,
			HomeScore:        hScore,
			AwayScore:        aScore,
			TeamScore:        teamScore,
			OpponentScore:    oppScore,
			Result:           result,
			StatusDetail:     statusDetail,
			Broadcast:        broadcast,
		})
	}

	return items, winsA, winsB, ties, nil
}

// ----------------------------------------------------
// Team Season Standings & Schedules Persistence
// ----------------------------------------------------

// SuperBowlInfo stores official historical Super Bowl results
type SuperBowlInfo struct {
	TeamCode string
	Edition  string
	Score    string
}

var knownSuperBowlChampions = map[int]SuperBowlInfo{
	2022: {TeamCode: "KC", Edition: "Super Bowl LVII", Score: "38-35 vs PHI"},
	2023: {TeamCode: "KC", Edition: "Super Bowl LVIII", Score: "25-22 vs SF"},
	2024: {TeamCode: "PHI", Edition: "Super Bowl LIX", Score: "40-22 vs KC"},
	2025: {TeamCode: "SEA", Edition: "Super Bowl LX", Score: "29-13 vs NE"},
}

// GetSuperBowlChampion returns Super Bowl info for a given season year
func GetSuperBowlChampion(year int) (SuperBowlInfo, bool) {
	info, ok := knownSuperBowlChampions[year]
	return info, ok
}

// SaveSeasonStandings persists all 32 team standing records for a season inside a transaction
func (r *Repository) SaveSeasonStandings(standings *SeasonStandings) error {
	if standings == nil || len(standings.League) == 0 {
		return nil
	}

	// Preload team IDs before starting tx to avoid connection pool exhaustion/deadlock in SQLite
	teamMap := make(map[string]int64)
	if rows, err := r.db.Query("SELECT code, id FROM teams"); err == nil {
		for rows.Next() {
			var code string
			var id int64
			if err := rows.Scan(&code, &id); err == nil {
				teamMap[code] = id
			}
		}
		rows.Close()
	}

	tx, err := r.db.Begin()
	if err != nil {
		return fmt.Errorf("starting transaction to save standings: %w", err)
	}
	defer tx.Rollback()

	query := `
	INSERT INTO team_season_standings (
		season_year, team_id, team_code, team_name, team_city, logo_url,
		primary_color, secondary_color, conference, division, wins, losses, ties,
		win_percent, win_percent_formatted, games_played, points_for, points_against,
		point_diff, offensive_ppg, defensive_ppg, streak, home_record, away_record,
		division_record, conf_record, games_behind, division_rank, conference_seed,
		is_super_bowl_champion, super_bowl_title, is_final, updated_at
	) VALUES (
		?, ?, ?, ?, ?, ?,
		?, ?, ?, ?, ?, ?, ?,
		?, ?, ?, ?, ?,
		?, ?, ?, ?, ?, ?,
		?, ?, ?, ?, ?,
		?, ?, ?, CURRENT_TIMESTAMP
	)
	ON CONFLICT(season_year, team_code) DO UPDATE SET
		team_id = excluded.team_id,
		team_name = excluded.team_name,
		team_city = excluded.team_city,
		logo_url = excluded.logo_url,
		primary_color = excluded.primary_color,
		secondary_color = excluded.secondary_color,
		conference = excluded.conference,
		division = excluded.division,
		wins = excluded.wins,
		losses = excluded.losses,
		ties = excluded.ties,
		win_percent = excluded.win_percent,
		win_percent_formatted = excluded.win_percent_formatted,
		games_played = excluded.games_played,
		points_for = excluded.points_for,
		points_against = excluded.points_against,
		point_diff = excluded.point_diff,
		offensive_ppg = excluded.offensive_ppg,
		defensive_ppg = excluded.defensive_ppg,
		streak = excluded.streak,
		home_record = excluded.home_record,
		away_record = excluded.away_record,
		division_record = excluded.division_record,
		conf_record = excluded.conf_record,
		games_behind = excluded.games_behind,
		division_rank = excluded.division_rank,
		conference_seed = excluded.conference_seed,
		is_super_bowl_champion = excluded.is_super_bowl_champion,
		super_bowl_title = excluded.super_bowl_title,
		is_final = excluded.is_final,
		updated_at = CURRENT_TIMESTAMP;`

	stmt, err := tx.Prepare(query)
	if err != nil {
		return fmt.Errorf("preparing save standings query: %w", err)
	}
	defer stmt.Close()

	sbInfo, hasSB := knownSuperBowlChampions[standings.Year]
	isFinal := (standings.Year < 2026)

	for _, t := range standings.League {
		isSB := false
		sbTitle := ""
		if hasSB && t.TeamCode == sbInfo.TeamCode {
			isSB = true
			sbTitle = fmt.Sprintf("%s (%s)", sbInfo.Edition, sbInfo.Score)
			t.IsSuperBowlChampion = true
			t.SuperBowlTitle = sbTitle
		}

		if t.TeamID == 0 {
			if id, ok := teamMap[t.TeamCode]; ok {
				t.TeamID = id
			}
		}
		var teamIDVal interface{}
		if t.TeamID > 0 {
			teamIDVal = t.TeamID
		} else {
			teamIDVal = nil
		}

		_, err := stmt.Exec(
			standings.Year, teamIDVal, t.TeamCode, t.TeamName, t.TeamCity, t.LogoURL,
			t.PrimaryColor, t.SecondaryColor, t.Conference, t.Division, t.Wins, t.Losses, t.Ties,
			t.WinPercent, t.WinPercentFormatted, t.GamesPlayed, t.PointsFor, t.PointsAgainst,
			t.PointDiff, t.OffensivePPG, t.DefensivePPG, t.Streak, t.HomeRecord, t.AwayRecord,
			t.DivisionRecord, t.ConfRecord, t.GamesBehind, t.Rank, t.ConferenceSeed,
			isSB, sbTitle, isFinal,
		)
		if err != nil {
			return fmt.Errorf("executing save standings for %s: %w", t.TeamCode, err)
		}
	}

	return tx.Commit()
}

// GetSeasonStandings retrieves and reconstructs complete SeasonStandings from the database
func (r *Repository) GetSeasonStandings(seasonYear int) (*SeasonStandings, error) {
	query := `
	SELECT
		team_id, team_code, team_name, team_city, logo_url,
		primary_color, secondary_color, conference, division, wins, losses, ties,
		win_percent, win_percent_formatted, games_played, points_for, points_against,
		point_diff, offensive_ppg, defensive_ppg, streak, home_record, away_record,
		division_record, conf_record, games_behind, division_rank, conference_seed,
		is_super_bowl_champion, super_bowl_title
	FROM team_season_standings
	WHERE season_year = ?
	ORDER BY conference_seed ASC, win_percent DESC, point_diff DESC`

	rows, err := r.db.Query(query, seasonYear)
	if err != nil {
		return nil, fmt.Errorf("querying team season standings: %w", err)
	}
	defer rows.Close()

	var allTeams []*TeamStanding
	for rows.Next() {
		var ts TeamStanding
		var teamID sql.NullInt64
		err := rows.Scan(
			&teamID, &ts.TeamCode, &ts.TeamName, &ts.TeamCity, &ts.LogoURL,
			&ts.PrimaryColor, &ts.SecondaryColor, &ts.Conference, &ts.Division, &ts.Wins, &ts.Losses, &ts.Ties,
			&ts.WinPercent, &ts.WinPercentFormatted, &ts.GamesPlayed, &ts.PointsFor, &ts.PointsAgainst,
			&ts.PointDiff, &ts.OffensivePPG, &ts.DefensivePPG, &ts.Streak, &ts.HomeRecord, &ts.AwayRecord,
			&ts.DivisionRecord, &ts.ConfRecord, &ts.GamesBehind, &ts.Rank, &ts.ConferenceSeed,
			&ts.IsSuperBowlChampion, &ts.SuperBowlTitle,
		)
		if err != nil {
			return nil, fmt.Errorf("scanning team standing row: %w", err)
		}
		if teamID.Valid {
			ts.TeamID = teamID.Int64
		}
		allTeams = append(allTeams, &ts)
	}

	if len(allTeams) == 0 {
		return nil, nil
	}

	// Reconstruct Conferences, Divisions, and Summary
	standings := &SeasonStandings{
		Year:        seasonYear,
		IsCurrent:   (seasonYear == 2026),
		League:      allTeams,
		Conferences: make([]*ConferenceStandings, 0, 2),
		Divisions:   make([]*DivisionStandings, 0, 8),
	}

	// Conferences
	for _, conf := range []struct {
		code string
		name string
	}{
		{"AFC", "American Football Conference"},
		{"NFC", "National Football Conference"},
	} {
		cg := &ConferenceStandings{
			Conference: conf.code,
			Name:       conf.name,
			Teams:      make([]*TeamStanding, 0, 16),
		}
		for _, t := range allTeams {
			if strings.EqualFold(t.Conference, conf.code) {
				cg.Teams = append(cg.Teams, t)
			}
		}
		sort.Slice(cg.Teams, func(i, j int) bool {
			if cg.Teams[i].ConferenceSeed != cg.Teams[j].ConferenceSeed {
				if cg.Teams[i].ConferenceSeed == 0 {
					return false
				}
				if cg.Teams[j].ConferenceSeed == 0 {
					return true
				}
				return cg.Teams[i].ConferenceSeed < cg.Teams[j].ConferenceSeed
			}
			return cg.Teams[i].WinPercent > cg.Teams[j].WinPercent
		})
		standings.Conferences = append(standings.Conferences, cg)
	}

	// Divisions
	divisionsList := []struct {
		conf string
		div  string
		name string
	}{
		{"AFC", "East", "AFC Este"},
		{"AFC", "North", "AFC Norte"},
		{"AFC", "South", "AFC Sur"},
		{"AFC", "West", "AFC Oeste"},
		{"NFC", "East", "NFC Este"},
		{"NFC", "North", "NFC Norte"},
		{"NFC", "South", "NFC Sur"},
		{"NFC", "West", "NFC Oeste"},
	}

	for _, dInfo := range divisionsList {
		dg := &DivisionStandings{
			Name:       dInfo.name,
			Conference: dInfo.conf,
			Division:   dInfo.div,
			Teams:      make([]*TeamStanding, 0, 4),
		}
		for _, t := range allTeams {
			if strings.EqualFold(t.Conference, dInfo.conf) && strings.EqualFold(t.Division, dInfo.div) {
				dg.Teams = append(dg.Teams, t)
			}
		}
		sort.Slice(dg.Teams, func(i, j int) bool {
			if dg.Teams[i].Rank > 0 && dg.Teams[j].Rank > 0 && dg.Teams[i].Rank != dg.Teams[j].Rank {
				return dg.Teams[i].Rank < dg.Teams[j].Rank
			}
			if dg.Teams[i].WinPercent != dg.Teams[j].WinPercent {
				return dg.Teams[i].WinPercent > dg.Teams[j].WinPercent
			}
			return dg.Teams[i].PointDiff > dg.Teams[j].PointDiff
		})
		for idx, t := range dg.Teams {
			if t.Rank == 0 {
				t.Rank = idx + 1
			}
		}
		standings.Divisions = append(standings.Divisions, dg)
	}

	// Summary
	summary := &SeasonDashboardSummary{
		TopRecordTeam:  allTeams[0],
		TopOffenseTeam: allTeams[0],
		TopDefenseTeam: allTeams[0],
		BestStreakTeam: allTeams[0],
	}
	maxPF := -1
	minPA := 99999
	bestStreakWins := -1

	for _, t := range allTeams {
		if t.IsSuperBowlChampion {
			summary.SuperBowlChampion = t
		}
		if t.PointsFor > maxPF {
			maxPF = t.PointsFor
			summary.TopOffenseTeam = t
		}
		if t.GamesPlayed > 0 && t.PointsAgainst < minPA {
			minPA = t.PointsAgainst
			summary.TopDefenseTeam = t
		}
		if strings.HasPrefix(t.Streak, "W") {
			if sWins, err := strconv.Atoi(strings.TrimPrefix(t.Streak, "W")); err == nil && sWins > bestStreakWins {
				bestStreakWins = sWins
				summary.BestStreakTeam = t
			}
		}
	}
	standings.Summary = summary

	return standings, nil
}

// HasSeasonStandings checks if standings records already exist in the database for a given year
func (r *Repository) HasSeasonStandings(seasonYear int) (bool, error) {
	var count int
	err := r.db.QueryRow("SELECT COUNT(1) FROM team_season_standings WHERE season_year = ?", seasonYear).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// SaveTeamSchedule saves the serialized schedule items for a team in a season
func (r *Repository) SaveTeamSchedule(teamCode string, seasonYear int, schedule []*TeamScheduleItem) error {
	if len(schedule) == 0 {
		return nil
	}
	b, err := json.Marshal(schedule)
	if err != nil {
		return fmt.Errorf("marshaling team schedule: %w", err)
	}

	query := `
	INSERT INTO team_season_schedules (season_year, team_code, schedule_json, updated_at)
	VALUES (?, ?, ?, CURRENT_TIMESTAMP)
	ON CONFLICT(season_year, team_code) DO UPDATE SET
		schedule_json = excluded.schedule_json,
		updated_at = CURRENT_TIMESTAMP;`

	_, err = r.db.Exec(query, seasonYear, strings.ToUpper(teamCode), string(b))
	return err
}

// GetTeamSchedule loads the saved schedule for a team in a season from the database
func (r *Repository) GetTeamSchedule(teamCode string, seasonYear int) ([]*TeamScheduleItem, error) {
	var jsonStr string
	err := r.db.QueryRow(
		"SELECT schedule_json FROM team_season_schedules WHERE season_year = ? AND team_code = ?",
		seasonYear, strings.ToUpper(teamCode),
	).Scan(&jsonStr)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var items []*TeamScheduleItem
	if err := json.Unmarshal([]byte(jsonStr), &items); err != nil {
		return nil, fmt.Errorf("unmarshaling team schedule: %w", err)
	}
	return items, nil
}

// SavePowerRankings persists weekly power rankings for teams inside a transaction
func (r *Repository) SavePowerRankings(rankings []*TeamPowerRanking) error {
	if len(rankings) == 0 {
		return nil
	}

	teamMap := make(map[string]*Team)
	if rows, err := r.db.Query("SELECT id, code, name, city, logo_url, primary_color, conference, division FROM teams"); err == nil {
		for rows.Next() {
			var t Team
			if err := rows.Scan(&t.ID, &t.Code, &t.Name, &t.City, &t.LogoURL, &t.PrimaryColor, &t.Conference, &t.Division); err == nil {
				teamMap[t.Code] = &t
			}
		}
		rows.Close()
	}

	tx, err := r.db.Begin()
	if err != nil {
		return fmt.Errorf("starting transaction to save power rankings: %w", err)
	}
	defer tx.Rollback()

	query := `
	INSERT INTO team_power_rankings (
		season_year, week_number, team_id, team_code,
		team_name, team_city, logo_url, primary_color, conference, division,
		rank, previous_rank, rank_change, record, analysis, author, updated_at
	) VALUES (
		?, ?, ?, ?,
		?, ?, ?, ?, ?, ?,
		?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP
	)
	ON CONFLICT(season_year, week_number, team_code) DO UPDATE SET
		team_id = excluded.team_id,
		team_name = excluded.team_name,
		team_city = excluded.team_city,
		logo_url = excluded.logo_url,
		primary_color = excluded.primary_color,
		conference = excluded.conference,
		division = excluded.division,
		rank = excluded.rank,
		previous_rank = excluded.previous_rank,
		rank_change = excluded.rank_change,
		record = excluded.record,
		analysis = excluded.analysis,
		author = excluded.author,
		updated_at = CURRENT_TIMESTAMP;`

	stmt, err := tx.Prepare(query)
	if err != nil {
		return fmt.Errorf("preparing power rankings statement: %w", err)
	}
	defer stmt.Close()

	for _, pr := range rankings {
		var teamIDVal interface{}
		tName := pr.TeamName
		tCity := pr.TeamCity
		tLogo := pr.LogoURL
		tColor := pr.PrimaryColor
		tConf := pr.Conference
		tDiv := pr.Division

		if matched, ok := teamMap[pr.TeamCode]; ok {
			teamIDVal = matched.ID
			if tName == "" {
				tName = matched.Name
			}
			if tCity == "" {
				tCity = matched.City
			}
			if tLogo == "" {
				tLogo = matched.LogoURL
			}
			if tColor == "" {
				tColor = matched.PrimaryColor
			}
			if tConf == "" {
				tConf = matched.Conference
			}
			if tDiv == "" {
				tDiv = matched.Division
			}
		} else if pr.TeamID > 0 {
			teamIDVal = pr.TeamID
		}

		change := pr.PreviousRank - pr.Rank
		if pr.RankChange != 0 {
			change = pr.RankChange
		}
		author := pr.Author
		if author == "" {
			author = "ESPN"
		}

		if _, err := stmt.Exec(
			pr.SeasonYear, pr.WeekNumber, teamIDVal, pr.TeamCode,
			tName, tCity, tLogo, tColor, tConf, tDiv,
			pr.Rank, pr.PreviousRank, change, pr.Record, pr.Analysis, author,
		); err != nil {
			return fmt.Errorf("executing power ranking insert for %s: %w", pr.TeamCode, err)
		}
	}

	return tx.Commit()
}

// GetPowerRankings retrieves power rankings for a specific season and week, ordered by rank ascending
func (r *Repository) GetPowerRankings(seasonYear, weekNumber int) ([]*TeamPowerRanking, error) {
	query := `
	SELECT 
		pr.id, pr.season_year, pr.week_number, pr.team_id, pr.team_code,
		COALESCE(t.name, pr.team_name, ''),
		COALESCE(t.city, pr.team_city, ''),
		COALESCE(t.logo_url, pr.logo_url, ''),
		COALESCE(t.primary_color, pr.primary_color, '#000000'),
		COALESCE(t.conference, pr.conference, ''),
		COALESCE(t.division, pr.division, ''),
		pr.rank, pr.previous_rank, pr.rank_change, pr.record, pr.analysis, pr.author, pr.updated_at
	FROM team_power_rankings pr
	LEFT JOIN teams t ON (t.code = pr.team_code OR t.id = pr.team_id)
	WHERE pr.season_year = ? AND pr.week_number = ?
	ORDER BY pr.rank ASC;`

	rows, err := r.db.Query(query, seasonYear, weekNumber)
	if err != nil {
		return nil, fmt.Errorf("querying power rankings: %w", err)
	}
	defer rows.Close()

	var result []*TeamPowerRanking
	for rows.Next() {
		var pr TeamPowerRanking
		var teamID sql.NullInt64
		var updatedAt time.Time
		if err := rows.Scan(
			&pr.ID, &pr.SeasonYear, &pr.WeekNumber, &teamID, &pr.TeamCode,
			&pr.TeamName, &pr.TeamCity, &pr.LogoURL, &pr.PrimaryColor, &pr.Conference, &pr.Division,
			&pr.Rank, &pr.PreviousRank, &pr.RankChange, &pr.Record, &pr.Analysis, &pr.Author, &updatedAt,
		); err != nil {
			return nil, fmt.Errorf("scanning power ranking: %w", err)
		}
		if teamID.Valid {
			pr.TeamID = teamID.Int64
		}
		pr.UpdatedAt = updatedAt
		result = append(result, &pr)
	}
	return result, nil
}

// GetLatestPowerRankings finds the most recent available week of power rankings for a season
func (r *Repository) GetLatestPowerRankings(seasonYear int) (int, []*TeamPowerRanking, error) {
	var maxWeek int
	err := r.db.QueryRow("SELECT COALESCE(MAX(week_number), 0) FROM team_power_rankings WHERE season_year = ?", seasonYear).Scan(&maxWeek)
	if err != nil || maxWeek == 0 {
		return 0, nil, err
	}
	rankings, err := r.GetPowerRankings(seasonYear, maxWeek)
	return maxWeek, rankings, err
}

// SavePlayoffProbabilities persists weekly FPI playoff probabilities inside a transaction
func (r *Repository) SavePlayoffProbabilities(probs []*TeamPlayoffProbability) error {
	if len(probs) == 0 {
		return nil
	}

	teamMap := make(map[string]*Team)
	if rows, err := r.db.Query("SELECT id, code, name, city, logo_url, conference, division FROM teams"); err == nil {
		for rows.Next() {
			var t Team
			if err := rows.Scan(&t.ID, &t.Code, &t.Name, &t.City, &t.LogoURL, &t.Conference, &t.Division); err == nil {
				teamMap[t.Code] = &t
			}
		}
		rows.Close()
	}

	tx, err := r.db.Begin()
	if err != nil {
		return fmt.Errorf("starting transaction to save playoff probabilities: %w", err)
	}
	defer tx.Rollback()

	query := `
	INSERT INTO team_playoff_probabilities (
		season_year, week_number, team_id, team_code,
		team_name, team_city, logo_url, conference, division,
		make_playoffs_pct, clinch_division_pct, clinch_first_seed_pct, wild_card_pct,
		next_opponent_code, win_proj_pct, playoff_pct_with_win, playoff_pct_with_loss,
		is_favorite, updated_at
	) VALUES (
		?, ?, ?, ?,
		?, ?, ?, ?, ?,
		?, ?, ?, ?,
		?, ?, ?, ?,
		?, CURRENT_TIMESTAMP
	)
	ON CONFLICT(season_year, week_number, team_code) DO UPDATE SET
		team_id = excluded.team_id,
		team_name = excluded.team_name,
		team_city = excluded.team_city,
		logo_url = excluded.logo_url,
		conference = excluded.conference,
		division = excluded.division,
		make_playoffs_pct = excluded.make_playoffs_pct,
		clinch_division_pct = excluded.clinch_division_pct,
		clinch_first_seed_pct = excluded.clinch_first_seed_pct,
		wild_card_pct = excluded.wild_card_pct,
		next_opponent_code = excluded.next_opponent_code,
		win_proj_pct = excluded.win_proj_pct,
		playoff_pct_with_win = excluded.playoff_pct_with_win,
		playoff_pct_with_loss = excluded.playoff_pct_with_loss,
		is_favorite = excluded.is_favorite,
		updated_at = CURRENT_TIMESTAMP;`

	stmt, err := tx.Prepare(query)
	if err != nil {
		return fmt.Errorf("preparing playoff probabilities statement: %w", err)
	}
	defer stmt.Close()

	for _, p := range probs {
		var teamIDVal interface{}
		tName := p.TeamName
		tCity := p.TeamCity
		tLogo := p.LogoURL
		tConf := p.Conference
		tDiv := p.Division

		if matched, ok := teamMap[p.TeamCode]; ok {
			teamIDVal = matched.ID
			if tName == "" {
				tName = matched.Name
			}
			if tCity == "" {
				tCity = matched.City
			}
			if tLogo == "" {
				tLogo = matched.LogoURL
			}
			if tConf == "" {
				tConf = matched.Conference
			}
			if tDiv == "" {
				tDiv = matched.Division
			}
		} else if p.TeamID > 0 {
			teamIDVal = p.TeamID
		}

		isFav := p.IsFavorite

		if _, err := stmt.Exec(
			p.SeasonYear, p.WeekNumber, teamIDVal, p.TeamCode,
			tName, tCity, tLogo, tConf, tDiv,
			p.MakePlayoffsPct, p.ClinchDivisionPct, p.ClinchFirstSeedPct, p.WildCardPct,
			p.NextOpponentCode, p.WinProjPct, p.PlayoffPctWithWin, p.PlayoffPctWithLoss,
			isFav,
		); err != nil {
			return fmt.Errorf("executing playoff prob insert for %s: %w", p.TeamCode, err)
		}
	}

	return tx.Commit()
}

// GetPlayoffProbabilities retrieves FPI playoff probabilities for a season and week, ordered by playoff % descending
func (r *Repository) GetPlayoffProbabilities(seasonYear, weekNumber int) ([]*TeamPlayoffProbability, error) {
	query := `
	SELECT 
		pp.id, pp.season_year, pp.week_number, pp.team_id, pp.team_code,
		COALESCE(t.name, pp.team_name, ''),
		COALESCE(t.city, pp.team_city, ''),
		COALESCE(t.logo_url, pp.logo_url, ''),
		COALESCE(t.conference, pp.conference, ''),
		COALESCE(t.division, pp.division, ''),
		pp.make_playoffs_pct, pp.clinch_division_pct, pp.clinch_first_seed_pct, pp.wild_card_pct,
		pp.next_opponent_code,
		COALESCE(opp.logo_url, ''),
		pp.win_proj_pct, pp.playoff_pct_with_win, pp.playoff_pct_with_loss,
		pp.is_favorite, pp.updated_at
	FROM team_playoff_probabilities pp
	LEFT JOIN teams t ON (t.code = pp.team_code OR t.id = pp.team_id)
	LEFT JOIN teams opp ON opp.code = pp.next_opponent_code
	WHERE pp.season_year = ? AND pp.week_number = ?
	ORDER BY pp.make_playoffs_pct DESC, pp.clinch_division_pct DESC;`

	rows, err := r.db.Query(query, seasonYear, weekNumber)
	if err != nil {
		return nil, fmt.Errorf("querying playoff probabilities: %w", err)
	}
	defer rows.Close()

	var result []*TeamPlayoffProbability
	for rows.Next() {
		var p TeamPlayoffProbability
		var teamID sql.NullInt64
		var isFav bool
		var updatedAt time.Time
		if err := rows.Scan(
			&p.ID, &p.SeasonYear, &p.WeekNumber, &teamID, &p.TeamCode,
			&p.TeamName, &p.TeamCity, &p.LogoURL, &p.Conference, &p.Division,
			&p.MakePlayoffsPct, &p.ClinchDivisionPct, &p.ClinchFirstSeedPct, &p.WildCardPct,
			&p.NextOpponentCode, &p.NextOpponentLogo,
			&p.WinProjPct, &p.PlayoffPctWithWin, &p.PlayoffPctWithLoss,
			&isFav, &updatedAt,
		); err != nil {
			return nil, fmt.Errorf("scanning playoff probability: %w", err)
		}
		if teamID.Valid {
			p.TeamID = teamID.Int64
		}
		p.IsFavorite = isFav
		p.UpdatedAt = updatedAt
		p.PlayoffLeverage = math.Round((p.PlayoffPctWithWin-p.PlayoffPctWithLoss)*1000) / 1000
		result = append(result, &p)
	}
	return result, nil
}

// GetLatestPlayoffProbabilities finds the most recent available week of FPI playoff probabilities for a season
func (r *Repository) GetLatestPlayoffProbabilities(seasonYear int) (int, []*TeamPlayoffProbability, error) {
	var maxWeek int
	err := r.db.QueryRow("SELECT COALESCE(MAX(week_number), 0) FROM team_playoff_probabilities WHERE season_year = ?", seasonYear).Scan(&maxWeek)
	if err != nil || maxWeek == 0 {
		return 0, nil, err
	}
	probs, err := r.GetPlayoffProbabilities(seasonYear, maxWeek)
	return maxWeek, probs, err
}

// SaveTeamInjuries persists or updates player injuries for a team inside a transaction.
// It purges previously stored injuries for the franchise to cleanly remove healed players.
func (r *Repository) SaveTeamInjuries(teamCode string, injuries []*TeamInjury) error {
	tx, err := r.db.Begin()
	if err != nil {
		return fmt.Errorf("starting transaction to save injuries for %s: %w", teamCode, err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec("DELETE FROM team_injuries WHERE team_code = ?", teamCode); err != nil {
		return fmt.Errorf("purging previous injuries for %s: %w", teamCode, err)
	}

	if len(injuries) == 0 {
		return tx.Commit()
	}

	query := `
	INSERT INTO team_injuries (
		team_code, athlete_espn_id, athlete_name, position, jersey,
		headshot_url, status, comment, injury_date, updated_at
	) VALUES (
		?, ?, ?, ?, ?,
		?, ?, ?, ?, CURRENT_TIMESTAMP
	)
	ON CONFLICT(team_code, athlete_name) DO UPDATE SET
		athlete_espn_id = excluded.athlete_espn_id,
		position = excluded.position,
		jersey = excluded.jersey,
		headshot_url = excluded.headshot_url,
		status = excluded.status,
		comment = excluded.comment,
		injury_date = excluded.injury_date,
		updated_at = CURRENT_TIMESTAMP;`

	stmt, err := tx.Prepare(query)
	if err != nil {
		return fmt.Errorf("preparing injuries upsert query: %w", err)
	}
	defer stmt.Close()

	for _, inj := range injuries {
		if _, err := stmt.Exec(
			teamCode, inj.AthleteESPNID, inj.AthleteName, inj.Position, inj.Jersey,
			inj.HeadshotURL, inj.Status, inj.Comment, inj.InjuryDate,
		); err != nil {
			return fmt.Errorf("executing injury upsert for %s (%s): %w", inj.AthleteName, teamCode, err)
		}
	}

	return tx.Commit()
}

// GetTeamInjuries retrieves the injury report for a single franchise
func (r *Repository) GetTeamInjuries(teamCode string) ([]*TeamInjury, error) {
	query := `
	SELECT id, team_code, athlete_espn_id, athlete_name, position, jersey,
	       headshot_url, status, comment, injury_date, updated_at
	FROM team_injuries
	WHERE team_code = ?
	ORDER BY 
		CASE status 
			WHEN 'Out' THEN 1 
			WHEN 'Doubtful' THEN 2 
			WHEN 'Questionable' THEN 3 
			WHEN 'Injured Reserve' THEN 4 
			ELSE 5 
		END, 
		athlete_name ASC`

	rows, err := r.db.Query(query, teamCode)
	if err != nil {
		return nil, fmt.Errorf("querying team injuries for %s: %w", teamCode, err)
	}
	defer rows.Close()

	var result []*TeamInjury
	for rows.Next() {
		var inj TeamInjury
		if err := rows.Scan(
			&inj.ID, &inj.TeamCode, &inj.AthleteESPNID, &inj.AthleteName, &inj.Position, &inj.Jersey,
			&inj.HeadshotURL, &inj.Status, &inj.Comment, &inj.InjuryDate, &inj.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scanning injury row: %w", err)
		}
		result = append(result, &inj)
	}
	return result, nil
}

// GetAllInjuries returns the complete injury report across all 32 franchises
func (r *Repository) GetAllInjuries() ([]*TeamInjury, error) {
	query := `
	SELECT id, team_code, athlete_espn_id, athlete_name, position, jersey,
	       headshot_url, status, comment, injury_date, updated_at
	FROM team_injuries
	ORDER BY 
		CASE status 
			WHEN 'Out' THEN 1 
			WHEN 'Doubtful' THEN 2 
			WHEN 'Questionable' THEN 3 
			WHEN 'Injured Reserve' THEN 4 
			ELSE 5 
		END,
		team_code ASC, athlete_name ASC`

	rows, err := r.db.Query(query)
	if err != nil {
		return nil, fmt.Errorf("querying all injuries: %w", err)
	}
	defer rows.Close()

	var result []*TeamInjury
	for rows.Next() {
		var inj TeamInjury
		if err := rows.Scan(
			&inj.ID, &inj.TeamCode, &inj.AthleteESPNID, &inj.AthleteName, &inj.Position, &inj.Jersey,
			&inj.HeadshotURL, &inj.Status, &inj.Comment, &inj.InjuryDate, &inj.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scanning injury row: %w", err)
		}
		result = append(result, &inj)
	}
	return result, nil
}

// SaveTeamDepthChart persists depth chart positions and player rankings for a franchise.
// It purges previous depth chart entries for the franchise to cleanly remove orphaned records.
func (r *Repository) SaveTeamDepthChart(teamCode string, slots []*TeamDepthChartSlot) error {
	tx, err := r.db.Begin()
	if err != nil {
		return fmt.Errorf("starting transaction to save depth chart for %s: %w", teamCode, err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec("DELETE FROM team_depth_charts WHERE team_code = ?", teamCode); err != nil {
		return fmt.Errorf("purging previous depth chart for %s: %w", teamCode, err)
	}

	if len(slots) == 0 {
		return tx.Commit()
	}

	query := `
	INSERT INTO team_depth_charts (
		team_code, formation_group, position_code, position_name,
		depth_rank, athlete_espn_id, athlete_name, jersey, headshot_url, updated_at
	) VALUES (
		?, ?, ?, ?,
		?, ?, ?, ?, ?, CURRENT_TIMESTAMP
	)
	ON CONFLICT(team_code, position_code, depth_rank) DO UPDATE SET
		formation_group = excluded.formation_group,
		position_name = excluded.position_name,
		athlete_espn_id = excluded.athlete_espn_id,
		athlete_name = excluded.athlete_name,
		jersey = excluded.jersey,
		headshot_url = excluded.headshot_url,
		updated_at = CURRENT_TIMESTAMP;`

	stmt, err := tx.Prepare(query)
	if err != nil {
		return fmt.Errorf("preparing depth chart statement: %w", err)
	}
	defer stmt.Close()

	for _, slot := range slots {
		if _, err := stmt.Exec(
			teamCode, slot.FormationGroup, slot.PositionCode, slot.PositionName,
			slot.DepthRank, slot.AthleteESPNID, slot.AthleteName, slot.Jersey, slot.HeadshotURL,
		); err != nil {
			return fmt.Errorf("executing depth chart upsert for %s (%s rank %d): %w", teamCode, slot.PositionCode, slot.DepthRank, err)
		}
	}

	return tx.Commit()
}

// GetTeamDepthChart retrieves all depth chart slots for a team ordered by group, position, and rank
func (r *Repository) GetTeamDepthChart(teamCode string) ([]*TeamDepthChartSlot, error) {
	query := `
	SELECT id, team_code, formation_group, position_code, position_name,
	       depth_rank, athlete_espn_id, athlete_name, jersey, headshot_url, updated_at
	FROM team_depth_charts
	WHERE team_code = ?
	ORDER BY 
		CASE formation_group 
			WHEN 'Ofensiva' THEN 1 
			WHEN 'Defensiva' THEN 2 
			ELSE 3 
		END,
		position_code ASC, depth_rank ASC`

	rows, err := r.db.Query(query, teamCode)
	if err != nil {
		return nil, fmt.Errorf("querying depth chart for %s: %w", teamCode, err)
	}
	defer rows.Close()

	var result []*TeamDepthChartSlot
	for rows.Next() {
		var slot TeamDepthChartSlot
		if err := rows.Scan(
			&slot.ID, &slot.TeamCode, &slot.FormationGroup, &slot.PositionCode, &slot.PositionName,
			&slot.DepthRank, &slot.AthleteESPNID, &slot.AthleteName, &slot.Jersey, &slot.HeadshotURL,
			&slot.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scanning depth chart slot: %w", err)
		}
		result = append(result, &slot)
	}
	return result, nil
}

// GetInjuriesLastUpdated returns the timestamp of the most recent injury report update
func (r *Repository) GetInjuriesLastUpdated() (time.Time, error) {
	var maxUpdated sql.NullString
	query := `SELECT MAX(updated_at) FROM team_injuries`
	err := r.db.QueryRow(query).Scan(&maxUpdated)
	if err != nil || !maxUpdated.Valid || maxUpdated.String == "" {
		return time.Time{}, err
	}
	return parseFlexibleTime(maxUpdated.String), nil
}

// GetDepthChartLastUpdated returns the timestamp of the depth chart update for a team
func (r *Repository) GetDepthChartLastUpdated(teamCode string) (time.Time, error) {
	var maxUpdated sql.NullString
	query := `SELECT MAX(updated_at) FROM team_depth_charts WHERE team_code = ?`
	err := r.db.QueryRow(query, teamCode).Scan(&maxUpdated)
	if err != nil || !maxUpdated.Valid || maxUpdated.String == "" {
		return time.Time{}, err
	}
	return parseFlexibleTime(maxUpdated.String), nil
}

// GetStandingsLastUpdated returns the timestamp of the standings update for a season
func (r *Repository) GetStandingsLastUpdated(seasonYear int) (time.Time, error) {
	var maxUpdated sql.NullString
	query := `SELECT MAX(updated_at) FROM team_season_standings WHERE season_year = ?`
	err := r.db.QueryRow(query, seasonYear).Scan(&maxUpdated)
	if err != nil || !maxUpdated.Valid || maxUpdated.String == "" {
		return time.Time{}, err
	}
	return parseFlexibleTime(maxUpdated.String), nil
}

func parseFlexibleTime(s string) time.Time {
	formats := []string{
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05Z",
		"2006-01-02T15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999-07:00",
	}
	for _, f := range formats {
		if t, err := time.Parse(f, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// ----------------------------------------------------
// Playoff Bracket Repository Methods
// ----------------------------------------------------

// SaveUserPlayoffBracket inserts or updates a user's playoff bracket simulation
func (r *Repository) SaveUserPlayoffBracket(bracket *UserPlayoffBracket) error {
	query := `
	INSERT INTO user_playoff_brackets (
		user_id, season_year, wild_card_picks, divisional_picks, conference_picks, super_bowl_pick, tiebreaker_points, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
	ON CONFLICT(user_id, season_year) DO UPDATE SET
		wild_card_picks = excluded.wild_card_picks,
		divisional_picks = excluded.divisional_picks,
		conference_picks = excluded.conference_picks,
		super_bowl_pick = excluded.super_bowl_pick,
		tiebreaker_points = excluded.tiebreaker_points,
		updated_at = CURRENT_TIMESTAMP;`

	_, err := r.db.Exec(query,
		bracket.UserID, bracket.SeasonYear,
		bracket.WildCardPicks, bracket.DivisionalPicks,
		bracket.ConferencePicks, bracket.SuperBowlPick,
		bracket.TiebreakerPoints,
	)
	return err
}

// GetUserPlayoffBracket retrieves a user's playoff bracket prediction for a season
func (r *Repository) GetUserPlayoffBracket(userID int64, seasonYear int) (*UserPlayoffBracket, error) {
	query := `
	SELECT id, user_id, season_year, wild_card_picks, divisional_picks, conference_picks, super_bowl_pick, tiebreaker_points, created_at, updated_at
	FROM user_playoff_brackets
	WHERE user_id = ? AND season_year = ?`

	var b UserPlayoffBracket
	var createdStr, updatedStr string
	err := r.db.QueryRow(query, userID, seasonYear).Scan(
		&b.ID, &b.UserID, &b.SeasonYear,
		&b.WildCardPicks, &b.DivisionalPicks,
		&b.ConferencePicks, &b.SuperBowlPick,
		&b.TiebreakerPoints, &createdStr, &updatedStr,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	b.CreatedAt = parseFlexibleTime(createdStr)
	b.UpdatedAt = parseFlexibleTime(updatedStr)
	return &b, nil
}

// ----------------------------------------------------
// Advanced Analytics & Trends Repository Methods
// ----------------------------------------------------

// GetLeaderboardEvolution returns weekly rank & points trajectories for all players in a season
func (r *Repository) GetLeaderboardEvolution(seasonYear int) ([]*LeaderboardTrajectory, error) {
	weeksQuery := `
	SELECT w.week_number
	FROM weeks w
	JOIN seasons s ON w.season_id = s.id
	WHERE s.year = ? AND w.status = 'completed'
	ORDER BY w.week_number ASC`
	rows, err := r.db.Query(weeksQuery, seasonYear)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var weekNums []int
	for rows.Next() {
		var wn int
		if err := rows.Scan(&wn); err == nil {
			weekNums = append(weekNums, wn)
		}
	}

	if len(weekNums) == 0 {
		return nil, nil
	}

	trajMap := make(map[int64]*LeaderboardTrajectory)
	userOrder := make([]int64, 0)

	query := `
	SELECT wl.user_id, u.username, COALESCE(u.avatar_url, ''),
	       w.week_number, wl.rank, wl.total_points
	FROM weekly_leaderboard wl
	JOIN users u ON wl.user_id = u.id
	JOIN weeks w ON wl.week_id = w.id
	JOIN seasons s ON w.season_id = s.id
	WHERE s.year = ? AND w.status = 'completed'
	ORDER BY w.week_number ASC, wl.rank ASC`

	lRows, err := r.db.Query(query, seasonYear)
	if err != nil {
		return nil, err
	}
	defer lRows.Close()

	for lRows.Next() {
		var uid int64
		var uname, avatar string
		var wn, rank, pts int
		if err := lRows.Scan(&uid, &uname, &avatar, &wn, &rank, &pts); err != nil {
			continue
		}
		traj, exists := trajMap[uid]
		if !exists {
			traj = &LeaderboardTrajectory{
				UserID:        uid,
				Username:      uname,
				DisplayName:   uname,
				AvatarURL:     avatar,
				PointsHistory: make([]int, len(weekNums)),
				RanksHistory:  make([]int, len(weekNums)),
				Weeks:         weekNums,
			}
			trajMap[uid] = traj
			userOrder = append(userOrder, uid)
		}
		for i, w := range weekNums {
			if w == wn {
				traj.PointsHistory[i] = pts
				traj.RanksHistory[i] = rank
				break
			}
		}
	}

	trajectories := make([]*LeaderboardTrajectory, 0, len(userOrder))
	for _, uid := range userOrder {
		trajectories = append(trajectories, trajMap[uid])
	}

	return trajectories, nil
}

// GetUserAnalytics compiles deep performance metrics for a specific user in a season
func (r *Repository) GetUserAnalytics(userID int64, seasonYear int) (*UserAnalytics, error) {
	user, err := r.GetUserByID(userID)
	if err != nil {
		return nil, fmt.Errorf("loading user: %w", err)
	}
	if user == nil {
		return nil, fmt.Errorf("user not found")
	}

	teams, err := r.ListTeams()
	if err != nil {
		return nil, fmt.Errorf("loading teams: %w", err)
	}
	teamMap := make(map[int64]*Team, len(teams))
	for _, t := range teams {
		teamMap[t.ID] = t
	}

	loc, err := time.LoadLocation("America/Mexico_City")
	if err != nil {
		loc = time.FixedZone("CST", -6*3600)
	}

	query := `
	SELECT p.id, p.game_id, p.picked_team_id, p.is_correct, p.points_earned,
	       g.kickoff_time, g.home_team_id, g.away_team_id, g.home_score, g.away_score, g.status,
	       w.week_number,
	       COALESCE(gf.predicted_winner_id, 0),
	       COALESCE(gf.vegas_favorite_id, 0)
	FROM picks p
	JOIN games g ON p.game_id = g.id
	JOIN weeks w ON g.week_id = w.id
	JOIN seasons s ON w.season_id = s.id
	LEFT JOIN game_forecasts gf ON g.id = gf.game_id
	WHERE p.user_id = ? AND s.year = ? AND g.status = 'final' AND p.is_correct IS NOT NULL
	ORDER BY g.kickoff_time ASC`

	rows, err := r.db.Query(query, userID, seasonYear)
	if err != nil {
		return nil, fmt.Errorf("querying user picks: %w", err)
	}

	type teamTally struct {
		team    *Team
		picks   int
		correct int
	}
	teamStats := make(map[int64]*teamTally)

	timeSlotCounts := map[string]*TimeSlotStat{
		"TNF (Jueves)":        {Slot: "TNF (Jueves)"},
		"Domingo Mediodía":    {Slot: "Domingo Mediodía"},
		"Domingo Tarde":       {Slot: "Domingo Tarde"},
		"SNF (Domingo Noche)": {Slot: "SNF (Domingo Noche)"},
		"MNF (Lunes)":         {Slot: "MNF (Lunes)"},
		"Otros / Playoffs":    {Slot: "Otros / Playoffs"},
	}

	totalPicks := 0
	totalCorrect := 0
	favPicks, favCorrect := 0, 0
	dogPicks, dogCorrect := 0, 0
	contrarianPicks, contrarianCorrect, contrarianPts := 0, 0, 0

	gamePicksCount := make(map[int64]map[int64]int)
	gameTotalPicks := make(map[int64]int)

	type userPickRecord struct {
		gameID       int64
		pickedTeamID *int64
		isCorrect    bool
		pointsEarned int
		kickoffTime  time.Time
		weekNum      int
		predWinnerID int64
		vegasFavID   int64
	}
	var pickRecords []userPickRecord

	for rows.Next() {
		var pID, gID int64
		var pickedID *int64
		var isCorrect *bool
		var pts int
		var koStr string
		var hID, aID int64
		var hScore, aScore *int
		var status string
		var wNum int
		var predWinID, vegFavID int64

		if err := rows.Scan(
			&pID, &gID, &pickedID, &isCorrect, &pts,
			&koStr, &hID, &aID, &hScore, &aScore, &status,
			&wNum, &predWinID, &vegFavID,
		); err != nil {
			continue
		}

		corr := isCorrect != nil && *isCorrect
		pickRecords = append(pickRecords, userPickRecord{
			gameID:       gID,
			pickedTeamID: pickedID,
			isCorrect:    corr,
			pointsEarned: pts,
			kickoffTime:  parseFlexibleTime(koStr),
			weekNum:      wNum,
			predWinnerID: predWinID,
			vegasFavID:   vegFavID,
		})
	}
	rows.Close()

	if len(pickRecords) > 0 {
		cQuery := `
		SELECT p.game_id, p.picked_team_id, COUNT(*)
		FROM picks p
		JOIN games g ON p.game_id = g.id
		JOIN weeks w ON g.week_id = w.id
		JOIN seasons s ON w.season_id = s.id
		WHERE s.year = ? AND p.picked_team_id IS NOT NULL
		GROUP BY p.game_id, p.picked_team_id`
		cRows, err := r.db.Query(cQuery, seasonYear)
		if err == nil {
			defer cRows.Close()
			for cRows.Next() {
				var gID, tID int64
				var cnt int
				if err := cRows.Scan(&gID, &tID, &cnt); err == nil {
					if gamePicksCount[gID] == nil {
						gamePicksCount[gID] = make(map[int64]int)
					}
					gamePicksCount[gID][tID] = cnt
					gameTotalPicks[gID] += cnt
				}
			}
		}
	}

	for _, pr := range pickRecords {
		totalPicks++
		if pr.isCorrect {
			totalCorrect++
		}

		if pr.pickedTeamID != nil {
			tid := *pr.pickedTeamID
			if t, ok := teamMap[tid]; ok {
				tally, exists := teamStats[tid]
				if !exists {
					tally = &teamTally{team: t}
					teamStats[tid] = tally
				}
				tally.picks++
				if pr.isCorrect {
					tally.correct++
				}
			}
		}

		// Time Slot breakdown in local Mexico City time
		localKO := pr.kickoffTime.In(loc)
		var slotKey string
		if pr.weekNum >= 19 {
			slotKey = "Otros / Playoffs"
		} else {
			switch localKO.Weekday() {
			case time.Thursday:
				slotKey = "TNF (Jueves)"
			case time.Sunday:
				hr := localKO.Hour()
				if hr < 14 {
					slotKey = "Domingo Mediodía"
				} else if hr >= 14 && hr < 18 {
					slotKey = "Domingo Tarde"
				} else {
					slotKey = "SNF (Domingo Noche)"
				}
			case time.Monday:
				slotKey = "MNF (Lunes)"
			default:
				slotKey = "Otros / Playoffs"
			}
		}

		if ts, ok := timeSlotCounts[slotKey]; ok {
			ts.TotalPicks++
			if pr.isCorrect {
				ts.CorrectPicks++
			}
		}

		// Favorite vs Underdog
		favoriteID := pr.vegasFavID
		if favoriteID == 0 {
			favoriteID = pr.predWinnerID
		}
		if favoriteID > 0 && pr.pickedTeamID != nil {
			if *pr.pickedTeamID == favoriteID {
				favPicks++
				if pr.isCorrect {
					favCorrect++
				}
			} else {
				dogPicks++
				if pr.isCorrect {
					dogCorrect++
				}
			}
		}

		// Contrarian pick (<= 35% of community on this team)
		if pr.pickedTeamID != nil && gameTotalPicks[pr.gameID] > 0 {
			teamPicks := gamePicksCount[pr.gameID][*pr.pickedTeamID]
			pct := float64(teamPicks) / float64(gameTotalPicks[pr.gameID])
			if pct <= 0.35 {
				contrarianPicks++
				if pr.isCorrect {
					contrarianCorrect++
					contrarianPts += pr.pointsEarned
				}
			}
		}
	}

	orderedSlots := []string{
		"TNF (Jueves)", "Domingo Mediodía", "Domingo Tarde", "SNF (Domingo Noche)", "MNF (Lunes)", "Otros / Playoffs",
	}
	var timeSlots []TimeSlotStat
	for _, k := range orderedSlots {
		ts := timeSlotCounts[k]
		if ts.TotalPicks > 0 {
			ts.AccuracyPct = math.Round((float64(ts.CorrectPicks)/float64(ts.TotalPicks))*1000) / 10
		}
		timeSlots = append(timeSlots, *ts)
	}

	var talisman *TeamPickStat
	var nemesis *TeamPickStat

	var candidateTallies []*teamTally
	for _, t := range teamStats {
		candidateTallies = append(candidateTallies, t)
	}

	sort.Slice(candidateTallies, func(i, j int) bool {
		rI := float64(candidateTallies[i].correct) / float64(candidateTallies[i].picks)
		rJ := float64(candidateTallies[j].correct) / float64(candidateTallies[j].picks)
		if rI != rJ {
			return rI > rJ
		}
		return candidateTallies[i].picks > candidateTallies[j].picks
	})

	for _, cand := range candidateTallies {
		if cand.picks >= 2 && cand.correct > 0 {
			acc := math.Round((float64(cand.correct)/float64(cand.picks))*1000) / 10
			talisman = &TeamPickStat{
				TeamID:       cand.team.ID,
				TeamCode:     cand.team.Code,
				TeamName:     cand.team.Name,
				TeamCity:     cand.team.City,
				LogoURL:      cand.team.LogoURL,
				PrimaryColor: cand.team.PrimaryColor,
				TotalPicks:   cand.picks,
				CorrectPicks: cand.correct,
				AccuracyPct:  acc,
			}
			break
		}
	}

	for i := len(candidateTallies) - 1; i >= 0; i-- {
		cand := candidateTallies[i]
		if cand.picks >= 2 && cand.correct < cand.picks {
			acc := math.Round((float64(cand.correct)/float64(cand.picks))*1000) / 10
			nemesis = &TeamPickStat{
				TeamID:       cand.team.ID,
				TeamCode:     cand.team.Code,
				TeamName:     cand.team.Name,
				TeamCity:     cand.team.City,
				LogoURL:      cand.team.LogoURL,
				PrimaryColor: cand.team.PrimaryColor,
				TotalPicks:   cand.picks,
				CorrectPicks: cand.correct,
				AccuracyPct:  acc,
			}
			break
		}
	}

	overallAcc := 0.0
	if totalPicks > 0 {
		overallAcc = math.Round((float64(totalCorrect)/float64(totalPicks))*1000) / 10
	}

	favAcc := 0.0
	if favPicks > 0 {
		favAcc = math.Round((float64(favCorrect)/float64(favPicks))*1000) / 10
	}

	dogAcc := 0.0
	if dogPicks > 0 {
		dogAcc = math.Round((float64(dogCorrect)/float64(dogPicks))*1000) / 10
	}

	contrarianRate := 0.0
	if totalPicks > 0 {
		contrarianRate = math.Round((float64(contrarianPicks)/float64(totalPicks))*1000) / 10
	}

	return &UserAnalytics{
		UserID:                 user.ID,
		Username:               user.Username,
		DisplayName:            user.Username,
		AvatarURL:              user.AvatarURL,
		SeasonYear:             seasonYear,
		TotalPicks:             totalPicks,
		TotalCorrect:           totalCorrect,
		OverallAccuracy:        overallAcc,
		TalismanTeam:           talisman,
		NemesisTeam:            nemesis,
		TimeSlots:              timeSlots,
		FavoritePicks:          favPicks,
		FavoriteCorrect:        favCorrect,
		FavoriteAccuracy:       favAcc,
		UnderdogPicks:          dogPicks,
		UnderdogCorrect:        dogCorrect,
		UnderdogAccuracy:       dogAcc,
		ContrarianPicks:        contrarianPicks,
		ContrarianCorrect:      contrarianCorrect,
		ContrarianPointsEarned: contrarianPts,
		ContrarianRate:         contrarianRate,
	}, nil
}

// GetTeamATSTrends computes Against-The-Spread and Over/Under records for all 32 franchises
func (r *Repository) GetTeamATSTrends(seasonYear int) ([]*TeamATSRecord, error) {
	teams, err := r.ListTeams()
	if err != nil {
		return nil, fmt.Errorf("listing teams: %w", err)
	}

	type teamAccumulator struct {
		rec                              *TeamATSRecord
		homeWins, homeLosses, homePushes int
		awayWins, awayLosses, awayPushes int
		favWins, favLosses, favPushes    int
		dogWins, dogLosses, dogPushes    int
	}

	accum := make(map[string]*teamAccumulator, len(teams))
	for _, t := range teams {
		accum[t.Code] = &teamAccumulator{
			rec: &TeamATSRecord{
				TeamID:       t.ID,
				TeamCode:     t.Code,
				TeamName:     t.Name,
				TeamCity:     t.City,
				LogoURL:      t.LogoURL,
				PrimaryColor: t.PrimaryColor,
				Conference:   t.Conference,
				Division:     t.Division,
			},
		}
	}

	query := `
	SELECT g.home_team_id, g.away_team_id, g.home_score, g.away_score,
	       COALESCE(gf.vegas_spread, gf.elo_spread),
	       COALESCE(gf.proj_home_score, 0),
	       COALESCE(gf.proj_away_score, 0)
	FROM games g
	JOIN weeks w ON g.week_id = w.id
	JOIN seasons s ON w.season_id = s.id
	LEFT JOIN game_forecasts gf ON g.id = gf.game_id
	WHERE s.year = ? AND g.status = 'final' AND g.home_score IS NOT NULL AND g.away_score IS NOT NULL`

	rows, err := r.db.Query(query, seasonYear)
	if err != nil {
		return nil, fmt.Errorf("querying completed games for ATS: %w", err)
	}
	defer rows.Close()

	teamIDToCode := make(map[int64]string, len(teams))
	for _, t := range teams {
		teamIDToCode[t.ID] = t.Code
	}

	for rows.Next() {
		var hID, aID int64
		var hScore, aScore int
		var spread float64
		var pHome, pAway int

		if err := rows.Scan(&hID, &aID, &hScore, &aScore, &spread, &pHome, &pAway); err != nil {
			continue
		}

		hCode, hOk := teamIDToCode[hID]
		aCode, aOk := teamIDToCode[aID]
		if !hOk || !aOk {
			continue
		}

		hAcc, hAccOk := accum[hCode]
		aAcc, aAccOk := accum[aCode]
		if !hAccOk || !aAccOk {
			continue
		}

		hAcc.rec.TotalGames++
		aAcc.rec.TotalGames++

		// Home covers if (hScore + spread) > aScore
		hAdjusted := float64(hScore) + spread
		aDiff := float64(aScore)

		var hATSResult, aATSResult string
		if hAdjusted > aDiff {
			hATSResult = "W"
			aATSResult = "L"
		} else if hAdjusted < aDiff {
			hATSResult = "L"
			aATSResult = "W"
		} else {
			hATSResult = "P"
			aATSResult = "P"
		}

		if hATSResult == "W" {
			hAcc.rec.ATSWins++
			hAcc.homeWins++
		} else if hATSResult == "L" {
			hAcc.rec.ATSLosses++
			hAcc.homeLosses++
		} else {
			hAcc.rec.ATSPushes++
			hAcc.homePushes++
		}

		if aATSResult == "W" {
			aAcc.rec.ATSWins++
			aAcc.awayWins++
		} else if aATSResult == "L" {
			aAcc.rec.ATSLosses++
			aAcc.awayLosses++
		} else {
			aAcc.rec.ATSPushes++
			aAcc.awayPushes++
		}

		if spread < 0 {
			if hATSResult == "W" {
				hAcc.favWins++
			} else if hATSResult == "L" {
				hAcc.favLosses++
			} else {
				hAcc.favPushes++
			}

			if aATSResult == "W" {
				aAcc.dogWins++
			} else if aATSResult == "L" {
				aAcc.dogLosses++
			} else {
				aAcc.dogPushes++
			}
		} else if spread > 0 {
			if aATSResult == "W" {
				aAcc.favWins++
			} else if aATSResult == "L" {
				aAcc.favLosses++
			} else {
				aAcc.favPushes++
			}

			if hATSResult == "W" {
				hAcc.dogWins++
			} else if hATSResult == "L" {
				hAcc.dogLosses++
			} else {
				hAcc.dogPushes++
			}
		}

		totalPts := float64(hScore + aScore)
		line := float64(pHome + pAway)
		if line <= 0 {
			line = 44.5
		}

		if totalPts > line {
			hAcc.rec.OverCount++
			aAcc.rec.OverCount++
		} else if totalPts < line {
			hAcc.rec.UnderCount++
			aAcc.rec.UnderCount++
		} else {
			hAcc.rec.PushCount++
			aAcc.rec.PushCount++
		}
	}

	result := make([]*TeamATSRecord, 0, len(teams))
	for _, a := range accum {
		rec := a.rec
		if rec.ATSWins+rec.ATSLosses > 0 {
			rec.ATSPct = math.Round((float64(rec.ATSWins)/float64(rec.ATSWins+rec.ATSLosses))*1000) / 10
		}
		if rec.OverCount+rec.UnderCount > 0 {
			rec.OverPct = math.Round((float64(rec.OverCount)/float64(rec.OverCount+rec.UnderCount))*1000) / 10
		}
		rec.HomeATSRecord = fmt.Sprintf("%d-%d-%d", a.homeWins, a.homeLosses, a.homePushes)
		rec.AwayATSRecord = fmt.Sprintf("%d-%d-%d", a.awayWins, a.awayLosses, a.awayPushes)
		rec.FavoriteATSRecord = fmt.Sprintf("%d-%d-%d", a.favWins, a.favLosses, a.favPushes)
		rec.UnderdogATSRecord = fmt.Sprintf("%d-%d-%d", a.dogWins, a.dogLosses, a.dogPushes)

		result = append(result, rec)
	}

	sort.Slice(result, func(i, j int) bool {
		if result[i].ATSPct != result[j].ATSPct {
			return result[i].ATSPct > result[j].ATSPct
		}
		return result[i].ATSWins > result[j].ATSWins
	})

	return result, nil
}

// GetMatchupIntel provides comparative analytics for a given game
func (r *Repository) GetMatchupIntel(gameID int64) (*MatchupIntel, error) {
	game, err := r.GetGameByID(gameID)
	if err != nil {
		return nil, fmt.Errorf("loading game: %w", err)
	}
	if game == nil {
		return nil, fmt.Errorf("game not found")
	}

	var seasonYear int
	sQuery := `SELECT s.year FROM weeks w JOIN seasons s ON w.season_id = s.id WHERE w.id = ? LIMIT 1`
	if err := r.db.QueryRow(sQuery, game.WeekID).Scan(&seasonYear); err != nil {
		seasonYear = 2026
	}

	forecast, _ := r.GetGameForecast(gameID)

	standings, _ := r.GetSeasonStandings(seasonYear)
	var homeStanding, awayStanding *TeamStanding
	if standings != nil {
		for _, s := range standings.League {
			if s.TeamCode == game.HomeTeam.Code {
				homeStanding = s
			}
			if s.TeamCode == game.AwayTeam.Code {
				awayStanding = s
			}
		}
	}

	atsTrends, _ := r.GetTeamATSTrends(seasonYear)
	var homeATS, awayATS *TeamATSRecord
	for _, ats := range atsTrends {
		if ats.TeamCode == game.HomeTeam.Code {
			homeATS = ats
		}
		if ats.TeamCode == game.AwayTeam.Code {
			awayATS = ats
		}
	}

	teams, _ := r.ListTeams()
	teamMap := make(map[int64]*Team, len(teams))
	for _, t := range teams {
		teamMap[t.ID] = t
	}

	// Recent head-to-head encounters between these two franchises
	h2hQuery := `
	SELECT id, week_id, espn_game_id, home_team_id, away_team_id, kickoff_time,
	       home_score, away_score, status, status_detail, broadcast, situation,
	       linescores, stats_json, is_tiebreaker, is_locked, created_at
	FROM games
	WHERE ((home_team_id = ? AND away_team_id = ?) OR (home_team_id = ? AND away_team_id = ?))
	  AND status = 'final' AND id != ?
	ORDER BY kickoff_time DESC
	LIMIT 5`

	hRows, err := r.db.Query(h2hQuery, game.HomeTeamID, game.AwayTeamID, game.AwayTeamID, game.HomeTeamID, game.ID)
	var recentGames []*Game
	if err == nil {
		defer hRows.Close()
		for hRows.Next() {
			var g Game
			var hScore, aScore *int
			var linescores, statsJSON sql.NullString
			var createdStr string
			if err := hRows.Scan(
				&g.ID, &g.WeekID, &g.ESPNGameID, &g.HomeTeamID, &g.AwayTeamID, &g.KickoffTime,
				&hScore, &aScore, &g.Status, &g.StatusDetail, &g.Broadcast, &g.Situation,
				&linescores, &statsJSON, &g.IsTiebreaker, &g.IsLocked, &createdStr,
			); err == nil {
				g.HomeScore = hScore
				g.AwayScore = aScore
				g.HomeTeam = teamMap[g.HomeTeamID]
				g.AwayTeam = teamMap[g.AwayTeamID]
				recentGames = append(recentGames, &g)
			}
		}
	}

	// Community pick percentages
	cQuery := `
	SELECT picked_team_id, COUNT(*)
	FROM picks
	WHERE game_id = ? AND picked_team_id IS NOT NULL
	GROUP BY picked_team_id`

	cRows, err := r.db.Query(cQuery, gameID)
	homePickCnt, awayPickCnt, totalPickCnt := 0, 0, 0
	if err == nil {
		defer cRows.Close()
		for cRows.Next() {
			var tid int64
			var cnt int
			if err := cRows.Scan(&tid, &cnt); err == nil {
				totalPickCnt += cnt
				if tid == game.HomeTeamID {
					homePickCnt += cnt
				} else if tid == game.AwayTeamID {
					awayPickCnt += cnt
				}
			}
		}
	}

	homeCommunityPct, awayCommunityPct := 50.0, 50.0
	if totalPickCnt > 0 {
		homeCommunityPct = math.Round((float64(homePickCnt)/float64(totalPickCnt))*1000) / 10
		awayCommunityPct = math.Round((float64(awayPickCnt)/float64(totalPickCnt))*1000) / 10
	}

	homeInjuries, _ := r.GetTeamInjuries(game.HomeTeam.Code)
	awayInjuries, _ := r.GetTeamInjuries(game.AwayTeam.Code)

	var keyHomeInjuries, keyAwayInjuries []*TeamInjury
	for _, inj := range homeInjuries {
		if inj.Status == "Out" || inj.Status == "Doubtful" || inj.Status == "Questionable" || inj.Status == "Injured Reserve" {
			keyHomeInjuries = append(keyHomeInjuries, inj)
			if len(keyHomeInjuries) >= 5 {
				break
			}
		}
	}
	for _, inj := range awayInjuries {
		if inj.Status == "Out" || inj.Status == "Doubtful" || inj.Status == "Questionable" || inj.Status == "Injured Reserve" {
			keyAwayInjuries = append(keyAwayInjuries, inj)
			if len(keyAwayInjuries) >= 5 {
				break
			}
		}
	}

	return r.assembleMatchupIntel(
		game,
		homeStanding,
		awayStanding,
		homeATS,
		awayATS,
		forecast,
		recentGames,
		homeCommunityPct,
		awayCommunityPct,
		keyHomeInjuries,
		keyAwayInjuries,
	), nil
}

// GetWeekMatchupIntel batch-loads and constructs MatchupIntel for every game in a week
func (r *Repository) GetWeekMatchupIntel(weekID int64, seasonYear int) (map[int64]*MatchupIntel, error) {
	games, err := r.ListGamesByWeek(weekID)
	if err != nil {
		return nil, fmt.Errorf("listing games for week %d: %w", weekID, err)
	}
	if len(games) == 0 {
		return make(map[int64]*MatchupIntel), nil
	}

	// 1. Season Standings (All 32 teams)
	standings, _ := r.GetSeasonStandings(seasonYear)
	standingsMap := make(map[string]*TeamStanding)
	if standings != nil {
		for _, s := range standings.League {
			standingsMap[s.TeamCode] = s
		}
	}

	// 2. ATS Trends (All 32 teams)
	atsTrends, _ := r.GetTeamATSTrends(seasonYear)
	atsMap := make(map[string]*TeamATSRecord)
	for _, ats := range atsTrends {
		atsMap[ats.TeamCode] = ats
	}

	// 3. AI Forecasts for the week
	forecasts, _ := r.GetWeekForecasts(weekID)

	// 4. Community picks stats for the week
	communityStats, _ := r.GetWeekCommunityStats(weekID)

	// 5. Injuries across league
	allInjuries, _ := r.GetAllInjuries()
	injuriesByTeam := make(map[string][]*TeamInjury)
	for _, inj := range allInjuries {
		if inj.Status == "Out" || inj.Status == "Doubtful" || inj.Status == "Questionable" || inj.Status == "Injured Reserve" {
			if len(injuriesByTeam[inj.TeamCode]) < 5 {
				injuriesByTeam[inj.TeamCode] = append(injuriesByTeam[inj.TeamCode], inj)
			}
		}
	}

	// 6. Recent H2H encounters between teams in this week
	teams, _ := r.ListTeams()
	teamMap := make(map[int64]*Team, len(teams))
	for _, t := range teams {
		teamMap[t.ID] = t
	}

	h2hQuery := `
	SELECT id, week_id, espn_game_id, home_team_id, away_team_id, kickoff_time,
	       home_score, away_score, status, status_detail, broadcast, situation,
	       linescores, stats_json, is_tiebreaker, is_locked, created_at
	FROM games
	WHERE status = 'final'
	ORDER BY kickoff_time DESC
	LIMIT 300`

	recentGamesByPair := make(map[string][]*Game)
	if hRows, err := r.db.Query(h2hQuery); err == nil {
		defer hRows.Close()
		for hRows.Next() {
			var g Game
			var hScore, aScore *int
			var linescores, statsJSON sql.NullString
			var createdStr string
			if err := hRows.Scan(
				&g.ID, &g.WeekID, &g.ESPNGameID, &g.HomeTeamID, &g.AwayTeamID, &g.KickoffTime,
				&hScore, &aScore, &g.Status, &g.StatusDetail, &g.Broadcast, &g.Situation,
				&linescores, &statsJSON, &g.IsTiebreaker, &g.IsLocked, &createdStr,
			); err == nil {
				g.HomeScore = hScore
				g.AwayScore = aScore
				g.HomeTeam = teamMap[g.HomeTeamID]
				g.AwayTeam = teamMap[g.AwayTeamID]

				pairKey1 := fmt.Sprintf("%d_%d", g.HomeTeamID, g.AwayTeamID)
				pairKey2 := fmt.Sprintf("%d_%d", g.AwayTeamID, g.HomeTeamID)

				if len(recentGamesByPair[pairKey1]) < 5 {
					recentGamesByPair[pairKey1] = append(recentGamesByPair[pairKey1], &g)
				}
				if len(recentGamesByPair[pairKey2]) < 5 {
					recentGamesByPair[pairKey2] = append(recentGamesByPair[pairKey2], &g)
				}
			}
		}
	}

	result := make(map[int64]*MatchupIntel, len(games))
	for _, g := range games {
		if g.HomeTeam == nil || g.AwayTeam == nil {
			continue
		}

		homeStanding := standingsMap[g.HomeTeam.Code]
		awayStanding := standingsMap[g.AwayTeam.Code]
		homeATS := atsMap[g.HomeTeam.Code]
		awayATS := atsMap[g.AwayTeam.Code]

		var fcast *GameForecast
		if forecasts != nil {
			fcast = forecasts[g.ID]
		}

		homeCommPct, awayCommPct := 50.0, 50.0
		if communityStats != nil {
			if cs, ok := communityStats[g.ID]; ok && cs != nil && cs.TotalPicks > 0 {
				homeCommPct = math.Round((float64(cs.HomePicksCount)/float64(cs.TotalPicks))*1000) / 10
				awayCommPct = math.Round((float64(cs.AwayPicksCount)/float64(cs.TotalPicks))*1000) / 10
			}
		}

		pairKey := fmt.Sprintf("%d_%d", g.HomeTeamID, g.AwayTeamID)
		h2hGames := recentGamesByPair[pairKey]

		intel := r.assembleMatchupIntel(
			g,
			homeStanding,
			awayStanding,
			homeATS,
			awayATS,
			fcast,
			h2hGames,
			homeCommPct,
			awayCommPct,
			injuriesByTeam[g.HomeTeam.Code],
			injuriesByTeam[g.AwayTeam.Code],
		)
		result[g.ID] = intel
	}

	return result, nil
}

func (r *Repository) assembleMatchupIntel(
	game *Game,
	homeStanding, awayStanding *TeamStanding,
	homeATS, awayATS *TeamATSRecord,
	forecast *GameForecast,
	recentGames []*Game,
	homeCommPct, awayCommPct float64,
	homeInjuries, awayInjuries []*TeamInjury,
) *MatchupIntel {
	h2hHomeWins, h2hAwayWins, h2hTies := 0, 0, 0
	for _, h2h := range recentGames {
		if h2h.HomeScore != nil && h2h.AwayScore != nil {
			if *h2h.HomeScore == *h2h.AwayScore {
				h2hTies++
			} else {
				var winnerID int64
				if *h2h.HomeScore > *h2h.AwayScore {
					winnerID = h2h.HomeTeamID
				} else {
					winnerID = h2h.AwayTeamID
				}
				if winnerID == game.HomeTeamID {
					h2hHomeWins++
				} else if winnerID == game.AwayTeamID {
					h2hAwayWins++
				}
			}
		}
	}

	var h2hSummary string
	if len(recentGames) == 0 {
		h2hSummary = "Sin duelos recientes registrados"
	} else if h2hAwayWins > h2hHomeWins {
		h2hSummary = fmt.Sprintf("%s lidera %d-%d en últimos %d", game.AwayTeam.Code, h2hAwayWins, h2hHomeWins, len(recentGames))
	} else if h2hHomeWins > h2hAwayWins {
		h2hSummary = fmt.Sprintf("%s lidera %d-%d en últimos %d", game.HomeTeam.Code, h2hHomeWins, h2hAwayWins, len(recentGames))
	} else {
		h2hSummary = fmt.Sprintf("Serie empatada %d-%d en últimos %d", h2hAwayWins, h2hHomeWins, len(recentGames))
	}

	homeWinProbPct, awayWinProbPct := 50, 50
	specialistConsensusText := "Pick parejo (50/50)"
	if forecast != nil {
		if forecast.EloHomeProb > 0 || forecast.EloAwayProb > 0 {
			homeWinProbPct = int(math.Round(forecast.EloHomeProb * 100))
			awayWinProbPct = 100 - homeWinProbPct
		}
		if forecast.VegasSpread != nil && *forecast.VegasSpread != 0 {
			spread := *forecast.VegasSpread
			favCode := ""
			if forecast.VegasFavoriteID != nil {
				if *forecast.VegasFavoriteID == game.HomeTeamID {
					favCode = game.HomeTeam.Code
				} else if *forecast.VegasFavoriteID == game.AwayTeamID {
					favCode = game.AwayTeam.Code
				}
			}
			if favCode != "" {
				specialistConsensusText = fmt.Sprintf("%s -%.1f pts", favCode, math.Abs(spread))
			} else if spread < 0 {
				specialistConsensusText = fmt.Sprintf("%s -%.1f pts", game.HomeTeam.Code, math.Abs(spread))
			} else {
				specialistConsensusText = fmt.Sprintf("%s -%.1f pts", game.AwayTeam.Code, spread)
			}
		} else if forecast.EloSpread != 0 {
			if forecast.EloSpread < 0 {
				specialistConsensusText = fmt.Sprintf("%s por %.1f pts (Elo)", game.HomeTeam.Code, math.Abs(forecast.EloSpread))
			} else {
				specialistConsensusText = fmt.Sprintf("%s por %.1f pts (Elo)", game.AwayTeam.Code, forecast.EloSpread)
			}
		}
	}

	var insights []string
	if homeStanding != nil && awayStanding != nil {
		if homeStanding.Streak != "" && strings.HasPrefix(homeStanding.Streak, "W") {
			insights = append(insights, fmt.Sprintf("%s llega encendido con racha de %s.", game.HomeTeam.Name, homeStanding.Streak))
		} else if awayStanding.Streak != "" && strings.HasPrefix(awayStanding.Streak, "W") {
			insights = append(insights, fmt.Sprintf("%s llega encendido con racha de %s.", game.AwayTeam.Name, awayStanding.Streak))
		}

		if homeStanding.OffensivePPG > 0 && awayStanding.DefensivePPG > 0 {
			if homeStanding.OffensivePPG > awayStanding.DefensivePPG+4.0 {
				insights = append(insights, fmt.Sprintf("Ventaja ofensiva para %s (%.1f PPG anotados vs %.1f permitidos de %s).", game.HomeTeam.Code, homeStanding.OffensivePPG, awayStanding.DefensivePPG, game.AwayTeam.Code))
			}
		}
		if homeStanding.HomeRecord != "" {
			insights = append(insights, fmt.Sprintf("%s tiene récord de %s en casa.", game.HomeTeam.Code, homeStanding.HomeRecord))
		}
		if awayStanding.AwayRecord != "" {
			insights = append(insights, fmt.Sprintf("%s tiene récord de %s de visita.", game.AwayTeam.Code, awayStanding.AwayRecord))
		}
	}

	if homeATS != nil && homeATS.ATSPct >= 60.0 {
		insights = append(insights, fmt.Sprintf("%s cubre el spread con alta efectividad (%.1f%% ATS).", game.HomeTeam.Code, homeATS.ATSPct))
	} else if awayATS != nil && awayATS.ATSPct >= 60.0 {
		insights = append(insights, fmt.Sprintf("%s cubre el spread con alta efectividad (%.1f%% ATS).", game.AwayTeam.Code, awayATS.ATSPct))
	}

	if len(recentGames) > 0 && h2hSummary != "" {
		insights = append(insights, fmt.Sprintf("Cara a Cara: %s.", h2hSummary))
	}

	return &MatchupIntel{
		GameID:                  game.ID,
		HomeTeam:                game.HomeTeam,
		AwayTeam:                game.AwayTeam,
		HomeStanding:            homeStanding,
		AwayStanding:            awayStanding,
		HomeATS:                 homeATS,
		AwayATS:                 awayATS,
		Forecast:                forecast,
		HeadToHeadRecent:        recentGames,
		CommunityHomePct:        homeCommPct,
		CommunityAwayPct:        awayCommPct,
		H2HSummary:              h2hSummary,
		H2HHomeWins:             h2hHomeWins,
		H2HAwayWins:             h2hAwayWins,
		H2HTies:                 h2hTies,
		HomeInjuries:            homeInjuries,
		AwayInjuries:            awayInjuries,
		KeyInsights:             insights,
		HomeWinProbPct:          homeWinProbPct,
		AwayWinProbPct:          awayWinProbPct,
		SpecialistConsensusText: specialistConsensusText,
	}
}
