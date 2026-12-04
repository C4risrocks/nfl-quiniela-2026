package main

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"nfl-quiniela-2026/config"
	"nfl-quiniela-2026/db"
	"nfl-quiniela-2026/handlers"
	"nfl-quiniela-2026/services/auth"
	"nfl-quiniela-2026/services/espn"
	"nfl-quiniela-2026/services/events"
	"nfl-quiniela-2026/services/forecasting"
	"nfl-quiniela-2026/services/notifications"
	"nfl-quiniela-2026/services/scoring"
	"nfl-quiniela-2026/services/security"
)

//go:embed templates/* templates/layouts/* templates/pages/* templates/partials/*
var templatesFS embed.FS

//go:embed static/* static/css/* static/js/* static/images/* static/icons/*
var staticFS embed.FS

func main() {
	log.Println("==========================================")
	log.Println("🏈 NFL Quiniela 2026 - Starting Server...")
	log.Println("==========================================")

	// 1. Configuration
	cfg := config.LoadConfig()

	// 2. Database Initialization
	var dsn string
	if cfg.DBType == "postgres" && cfg.DatabaseURL != "" {
		dsn = cfg.DatabaseURL
	} else {
		dsn = cfg.DBPath
	}

	database, err := db.InitDB(cfg.DBType, dsn)
	if err != nil {
		log.Fatalf("Fatal: Database initialization failed: %v", err)
	}
	defer database.Close()

	repo := db.NewRepository(database)

	// 3. Database Seeds
	if err := db.SeedDatabase(repo, cfg.AdminUsername, cfg.AdminEmail, cfg.AdminPassword, cfg.CurrentSeasonYear); err != nil {
		log.Printf("Warning: Seed database error: %v", err)
	}

	// Seed official verified ESPN editorial power rankings for Weeks 1 to 8 (guarantees authentic journalists in all deployments)
	_ = db.SeedOfficialPowerRankings(repo, cfg.CurrentSeasonYear, espn.Verified2026EditorialPowerRankings)

	// Ensure official AI bot picks for past weeks
	if season, err := repo.GetActiveSeason(cfg.CurrentSeasonYear); err == nil && season != nil {
		botWorker := forecasting.NewBotWorker(repo)
		botWorker.SeedHistoricalWeeks(season.ID)
	}

	// 4. Core Services & Real-time Event Broker
	authService := auth.NewAuthService(repo, cfg.SessionSecret)
	calculator := scoring.NewCalculator(repo)
	broker := events.NewBroker()
	espnClient := espn.NewClient()
	syncer := espn.NewSyncer(espnClient, repo, calculator, broker, cfg.CurrentSeasonYear)

	// Notifications & Reminder Worker
	emailSender := notifications.NewEmailSender(cfg.SMTPHost, cfg.SMTPPort, cfg.SMTPUser, cfg.SMTPPass, cfg.SMTPFrom, cfg.AppBaseURL)
	pushService := notifications.NewPushService(repo, cfg.VAPIDPublicKey, cfg.VAPIDPrivateKey, cfg.VAPIDSubject)
	reminderWorker := notifications.NewReminderWorker(repo, emailSender, cfg.CurrentSeasonYear, pushService)

	// 5. Background Tasks (Sync, Heartbeat, Reminders)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	broker.StartHeartbeat(ctx, 25*time.Second)

	if cfg.EnableBackgroundSync {
		syncer.StartBackgroundSync(ctx, time.Duration(cfg.ESPNSyncIntervalMins)*time.Minute)
	}

	if cfg.EnableReminders {
		reminderWorker.Start(ctx, 15*time.Minute)
	}

	// Trigger initial sync and full season schedule ingestion
	go func() {
		// 1. Immediately reconcile weeks up to current active week
		currentWeek := syncer.FetchCurrentWeekNumber()
		if currentWeek < 1 {
			currentWeek = 1
		}
		log.Printf("[Syncer] Performing initial startup sync up to Week %d...", currentWeek)
		for w := 1; w <= currentWeek; w++ {
			if count, err := syncer.SyncWeek(w); err != nil {
				log.Printf("[Syncer] Initial sync note for Week %d: %v", w, err)
			} else {
				log.Printf("[Syncer] Initial sync completed: %d games ready for Week %d.", count, w)
			}
		}

		// 2. Pre-seed remaining regular season weeks so no scheduled week remains with 0 games
		_, _ = syncer.SyncFullSeasonSchedule(cfg.CurrentSeasonYear)

		// 3. Backfill official ESPN Power Rankings for all weeks up to active week
		log.Printf("[Syncer] Performing initial Power Rankings sync for weeks 1 through %d...", currentWeek)
		if syncedWks, err := syncer.SyncAllPowerRankings(cfg.CurrentSeasonYear, currentWeek); err != nil {
			log.Printf("[Syncer] Error during startup Power Rankings sync: %v", err)
		} else {
			log.Printf("[Syncer] Initial Power Rankings sync complete: %d weeks synced.", syncedWks)
		}
	}()

	// Pre-warm / ensure historical season standings (2022-2025) are persisted in DB
	go func() {
		time.Sleep(2 * time.Second)
		teams, err := repo.ListTeams()
		if err != nil {
			return
		}
		teamMap := make(map[string]*db.Team, len(teams))
		for _, t := range teams {
			teamMap[t.Code] = t
		}
		for _, year := range []int{2025, 2024, 2023, 2022} {
			has, err := repo.HasSeasonStandings(year)
			if err == nil && has {
				continue
			}
			log.Printf("[Teams] Pre-warming historical standings for season %d from ESPN...", year)
			standings, err := espnClient.FetchNFLStandings(year, cfg.CurrentSeasonYear, teamMap)
			if err == nil && standings != nil && len(standings.League) >= 30 {
				if err := repo.SaveSeasonStandings(standings); err == nil {
					log.Printf("[Teams] Season %d standings successfully persisted to DB (%d teams, Super Bowl: %s)",
						year, len(standings.League), standings.League[0].SuperBowlTitle)
				}
			}
		}
	}()

	// 6. Template Renderer
	subTemplatesFS, err := fs.Sub(templatesFS, "templates")
	if err != nil {
		log.Fatalf("Fatal: Failed to load templates filesystem: %v", err)
	}
	renderer := handlers.NewRenderer(subTemplatesFS, repo)

	// 7. HTTP Handlers
	authHandler := handlers.NewAuthHandler(authService, repo, emailSender, renderer)
	profileHandler := handlers.NewProfileHandler(repo, authService, renderer, cfg.UploadDir, cfg.CurrentSeasonYear)
	picksHandler := handlers.NewPicksHandler(repo, renderer, syncer, cfg.CurrentSeasonYear)
	leaderboardHandler := handlers.NewLeaderboardHandler(repo, renderer, cfg.CurrentSeasonYear)
	rulesHandler := handlers.NewRulesHandler(repo, renderer)
	adminHandler := handlers.NewAdminHandler(repo, renderer, syncer, calculator, broker, reminderWorker, cfg.CurrentSeasonYear)
	liveHandler := handlers.NewLiveHandler(repo, renderer, syncer, cfg.CurrentSeasonYear)
	eventsHandler := handlers.NewEventsHandler(broker)
	notificationHandler := handlers.NewNotificationHandler(repo, renderer)
	teamStatsHandler := handlers.NewTeamStatsHandler(repo, renderer, espnClient, cfg.CurrentSeasonYear)
	pushHandler := handlers.NewPushHandler(repo, pushService)
	playoffsHandler := handlers.NewPlayoffsHandler(repo, renderer, cfg.CurrentSeasonYear)
	statsHandler := handlers.NewStatsHandler(repo, renderer, cfg.CurrentSeasonYear)

	// 8. Security Services (Safe Client IP, Rate Limiters & CSRF Protection)
	ipResolver := security.NewClientIPResolver(cfg.TrustedProxies, cfg.BehindProxy)
	globalLimiter := security.NewIPRateLimiter(cfg.RateLimitGlobalPerMin, cfg.RateLimitGlobalPerMin/3)
	authLimiter := security.NewIPRateLimiter(cfg.RateLimitAuthPerMin, cfg.RateLimitAuthPerMin/2)

	// 9. Router Setup
	r := chi.NewRouter()

	// Global Middleware
	r.Use(middleware.RequestID)
	r.Use(ipResolver.Middleware) // Replaces deprecated middleware.RealIP vulnerable to IP spoofing
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(middleware.Compress(5))
	r.Use(security.GlobalRateLimitMiddleware(globalLimiter))
	r.Use(security.CSRFProtectionMiddleware(cfg.AppBaseURL))
	r.Use(authService.AuthMiddleware)

	// Static Files (/static/*)
	subStaticFS, err := fs.Sub(staticFS, "static")
	if err != nil {
		log.Fatalf("Fatal: Failed to load static filesystem: %v", err)
	}
	r.Handle("/static/*", http.StripPrefix("/static/", http.FileServer(http.FS(subStaticFS))))

	// Favicon and Robots.txt for Browsers and Search Engine Crawlers
	r.Get("/favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		http.ServeFileFS(w, r, subStaticFS, "favicon.ico")
	})
	r.Get("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		http.ServeFileFS(w, r, subStaticFS, "robots.txt")
	})

	// Service Worker served at root with Service-Worker-Allowed header for global scope
	r.Get("/sw.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Service-Worker-Allowed", "/")
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		http.ServeFileFS(w, r, subStaticFS, "sw.js")
	})

	// Uploaded User Media (/uploads/*)
	avatarsDir := filepath.Join(cfg.UploadDir, "avatars")
	if err := os.MkdirAll(avatarsDir, 0755); err != nil {
		log.Printf("Warning: Failed to create avatars directory %s: %v", avatarsDir, err)
	}
	r.Handle("/uploads/*", http.StripPrefix("/uploads/", http.FileServer(http.Dir(cfg.UploadDir))))

	// Public Routes
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		dbStatus := "connected"
		status := "ok"
		statusCode := http.StatusOK
		if err := database.Ping(); err != nil {
			dbStatus = "error: " + err.Error()
			status = "degraded"
			statusCode = http.StatusServiceUnavailable
		} else if database.DriverName == "sqlite" {
			var checkResult string
			if err := database.QueryRow("PRAGMA quick_check").Scan(&checkResult); err != nil || checkResult != "ok" {
				dbStatus = "integrity check note: " + checkResult
			}
		}
		isWritable := database.IsStorageWritable()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(statusCode)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":           status,
			"database":         dbStatus,
			"driver":           database.DriverName,
			"storage_writable": isWritable,
			"season":           cfg.CurrentSeasonYear,
			"timestamp":        time.Now().UTC().Format(time.RFC3339),
		})
	})

	r.Get("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/picks", http.StatusSeeOther)
	})
	r.Get("/offline", func(w http.ResponseWriter, r *http.Request) {
		renderer.RenderPage(w, "offline.html", map[string]interface{}{
			"ActiveNav": "offline",
			"Title":     "Sin Conexión",
		})
	})
	r.Get("/login", authHandler.ShowLogin)
	r.Get("/register", authHandler.ShowRegister)
	r.Post("/logout", authHandler.HandleLogout)

	// Email Verification & Password Reset GET pages
	r.Get("/verify-email", authHandler.HandleVerifyEmail)
	r.Get("/verify-email-pending", authHandler.ShowVerifyEmailPending)
	r.Get("/forgot-password", authHandler.ShowForgotPassword)
	r.Get("/reset-password", authHandler.ShowResetPassword)

	// Sensitive Authentication & Recovery POST Routes (Strict Rate Limiting)
	r.Group(func(authRouter chi.Router) {
		authRouter.Use(security.AuthRateLimitMiddleware(authLimiter))
		authRouter.Post("/login", authHandler.HandleLogin)
		authRouter.Post("/register", authHandler.HandleRegister)
		authRouter.Post("/verify-email/resend", authHandler.HandleResendVerification)
		authRouter.Post("/forgot-password", authHandler.HandleForgotPassword)
		authRouter.Post("/reset-password", authHandler.HandleResetPassword)
	})

	r.Get("/rules", rulesHandler.ShowRules)
	r.Get("/leaderboard", leaderboardHandler.ShowLeaderboard)
	r.Get("/leaderboard/table", leaderboardHandler.LeaderboardTable)
	r.Get("/teams", teamStatsHandler.ShowTeams)
	r.Get("/teams/table", teamStatsHandler.TeamsTablePartial)
	r.Get("/teams/compare", teamStatsHandler.CompareTeams)
	r.Get("/teams/{code}", teamStatsHandler.ShowTeamDetail)
	r.Get("/teams/{code}/modal", teamStatsHandler.TeamDetailModal)
	r.Get("/live", liveHandler.ShowLive)
	r.Get("/live/content", liveHandler.LiveContent)
	r.Get("/games/{gameId}/stats", liveHandler.GameStatsModal)
	r.Get("/games/{gameId}/intel", statsHandler.MatchupIntelModal)
	r.Get("/picks/community/{gameId}", picksHandler.CommunityPicks)
	r.Get("/events/live", eventsHandler.StreamLiveEvents)

	// Playoffs & Postseason
	r.Get("/playoffs", playoffsHandler.ShowPlayoffs)
	r.Get("/playoffs/bracket", playoffsHandler.PlayoffsBracketPartial)

	// Advanced Analytics & Trends
	r.Get("/stats", statsHandler.ShowStats)
	r.Get("/stats/user", statsHandler.UserStatsPartial)
	r.Get("/stats/user/{id}", statsHandler.UserStatsPartial)

	// Web Push VAPID Public Key (Client registration)
	r.Get("/api/push/vapid-public-key", pushHandler.GetVAPIDPublicKey)

	// Authenticated Player Routes (Requires Active Verified Account)
	r.Group(func(player chi.Router) {
		player.Use(authService.RequireAuth)
		player.Use(authService.RequireVerifiedEmail)

		player.Get("/picks", picksHandler.ShowPicks)
		player.Post("/picks/save", picksHandler.SavePick)
		player.Post("/picks/save-score", picksHandler.SaveScore)
		player.Post("/picks/save-all", picksHandler.SaveAll)
		player.Get("/picks/advisor", picksHandler.ShowPicksAdvisor)
		player.Post("/picks/advisor/apply", picksHandler.ApplyAdvisorPicks)
		player.Get("/picks/compare", picksHandler.ComparePicks)
		player.Get("/picks/matrix", picksHandler.ShowPicksMatrix)
		player.Get("/picks/readiness", picksHandler.PicksReadinessModal)
		player.Post("/playoffs/bracket/save", playoffsHandler.SaveBracketPrediction)

		// Profile & Preferences
		player.Get("/profile", profileHandler.ShowProfile)
		player.Post("/profile/preferences", profileHandler.HandleUpdatePreferences)
		player.Post("/profile/avatar/upload", profileHandler.HandleUploadAvatar)
		player.Post("/profile/password", profileHandler.HandleChangePassword)

		// Notifications Center & Web Push API
		player.Get("/notifications", notificationHandler.GetNotifications)
		player.Get("/notifications/badge", notificationHandler.GetUnreadBadge)
		player.Post("/notifications/{id}/read", notificationHandler.MarkAsRead)
		player.Post("/notifications/read-all", notificationHandler.MarkAllAsRead)
		player.Get("/api/push/status", pushHandler.GetStatus)
		player.Post("/api/push/subscribe", pushHandler.Subscribe)
		player.Post("/api/push/unsubscribe", pushHandler.Unsubscribe)
		player.Post("/api/push/test", pushHandler.SendTest)
	})

	// Admin Protected Routes
	r.Group(func(admin chi.Router) {
		admin.Use(authService.RequireAuth)
		admin.Use(authService.RequireAdmin)

		admin.Get("/admin", adminHandler.ShowAdmin)
		admin.Post("/admin/settings/save", adminHandler.SaveSettings)
		admin.Post("/admin/settings/toggle-registration", adminHandler.ToggleRegistration)
		admin.Post("/admin/sync-espn", adminHandler.SyncESPN)
		admin.Post("/admin/sync/teams", adminHandler.SyncTeams)
		admin.Post("/admin/sync/power-rankings", adminHandler.SyncPowerRankings)
		admin.Post("/admin/sync/injuries", adminHandler.SyncInjuries)
		admin.Post("/admin/recalculate", adminHandler.RecalculateScores)
		admin.Post("/admin/games/save-score", adminHandler.SaveGameScore)
		admin.Post("/admin/games/toggle-lock", adminHandler.ToggleGameLock)
		admin.Post("/admin/games/toggle-tiebreaker", adminHandler.ToggleTiebreaker)
		admin.Post("/admin/reminders/send", adminHandler.SendReminders)
		admin.Post("/admin/reminders/weekly-recap", adminHandler.SendWeeklyRecap)

		// User Management & Pick Override
		admin.Get("/admin/users/{userId}/picks", adminHandler.ShowUserPicks)
		admin.Post("/admin/users/{userId}/picks/save", adminHandler.SaveUserPicks)
		admin.Get("/admin/users/{userId}/edit", adminHandler.ShowEditUserModal)
		admin.Post("/admin/users/{userId}/edit", adminHandler.UpdateUser)
		admin.Post("/admin/users/{userId}/delete", adminHandler.DeleteUser)
		admin.Post("/admin/users/{userId}/verify-email", adminHandler.VerifyUserEmail)
		admin.Post("/admin/users/{userId}/toggle-verify", adminHandler.ToggleUserVerification)
		admin.Post("/admin/users/{userId}/resend-verification", adminHandler.AdminResendVerificationEmail)
		admin.Post("/admin/users/{userId}/toggle-role", adminHandler.ToggleUserRole)
		admin.Post("/admin/users/{userId}/toggle-beta", adminHandler.ToggleUserBeta)
		admin.Post("/admin/users/bulk-action", adminHandler.BulkUserAction)
		admin.Post("/admin/features/save", adminHandler.SaveFeatureFlags)
		admin.Get("/admin/picks/export", adminHandler.ExportWeekPicksCSV)
	})

	// 9. HTTP Server & Graceful Shutdown
	server := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           r,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		log.Printf("🚀 Server listening on http://localhost:%s", cfg.Port)
		log.Printf("🔑 Admin account configured -> User: %s", cfg.AdminUsername)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Server ListenAndServe error: %v", err)
		}
	}()

	// Graceful shutdown listener
	stopChan := make(chan os.Signal, 1)
	signal.Notify(stopChan, os.Interrupt, syscall.SIGTERM)
	<-stopChan

	log.Println("Shutting down server gracefully...")
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()

	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Printf("Server shutdown error: %v", err)
	}

	globalLimiter.Stop()
	authLimiter.Stop()

	// For SQLite, perform WAL checkpoint to flush all journals into the main database file
	if database.DriverName == "sqlite" {
		log.Println("[DB] Checkpointing SQLite WAL log to main database before termination...")
		if err := database.CheckpointWAL(); err != nil {
			log.Printf("[DB] Note on WAL checkpoint: %v", err)
		} else {
			log.Println("[DB] SQLite WAL checkpoint completed successfully.")
		}
	}

	log.Println("Server stopped.")
}
