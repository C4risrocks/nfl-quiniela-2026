package forecasting

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"nfl-quiniela-2026/db"
)

// OddsInput represents external betting line data (e.g. from ESPN / DraftKings).
type OddsInput struct {
	Details          string  // e.g. "KC -6.5" or "EVEN"
	OverUnder        float64 // e.g. 44.5
	Spread           float64 // e.g. -6.5
	Provider         string  // e.g. "DraftKings"
	FavoriteTeamCode string  // e.g. "KC"
}

// ESPN sometimes supplies the magnitude and the favorite separately.
func marketLine(o *OddsInput, home, away string) *float64 {
	if o == nil {
		return nil
	}
	fields := strings.Fields(strings.ToUpper(o.Details))
	fav := strings.ToUpper(o.FavoriteTeamCode)
	line := o.Spread
	if len(fields) > 0 && fav == "" {
		fav = fields[0]
	}
	if len(fields) > 1 && line == 0 {
		line, _ = strconv.ParseFloat(fields[1], 64)
	}
	if fav == "WAS" {
		fav = "WSH"
	}
	if math.IsNaN(line) || math.IsInf(line, 0) || math.Abs(line) > 50 {
		return nil
	}
	if fav == "EVEN" || fav == "PK" {
		line = 0
	} else if line == 0 {
		return nil
	} else if fav == home {
		line = -math.Abs(line)
	} else if fav == away {
		line = math.Abs(line)
	} else if fav != "" {
		return nil
	}
	return &line
}

// PredictGame computes the full AI forecast, score projections, and audit trace for a matchup.
func (p *Predictor) PredictGame(game *db.Game, homeTeam, awayTeam *db.Team, odds *OddsInput) *db.GameForecast {
	homeRating := p.team(homeTeam.Code).rating
	awayRating := p.team(awayTeam.Code).rating

	line := marketLine(odds, homeTeam.Code, awayTeam.Code)
	homeProb := math.Round(1000*p.probability(game, homeTeam.Code, awayTeam.Code, line)) / 1000
	awayProb := 1 - homeProb
	eloSpread := EloSpread(homeRating, awayRating)

	overUnder := DefaultNFLTotalPoints
	if odds != nil && odds.OverUnder > 0 {
		overUnder = odds.OverUnder
	}

	// Invert the probability curve so the score and pick always agree.
	effectiveSpread := 16 * math.Log10(awayProb/homeProb)
	if effectiveSpread == 0 {
		effectiveSpread = -.001
	}
	projHome, projAway := ProjectedScores(effectiveSpread, overUnder)

	// Determine predicted winner
	var predWinnerID int64
	var predWinnerCode string
	if homeProb >= awayProb {
		predWinnerID = homeTeam.ID
		predWinnerCode = homeTeam.Code
	} else {
		predWinnerID = awayTeam.ID
		predWinnerCode = awayTeam.Code
	}

	forecast := &db.GameForecast{
		GameID:            game.ID,
		EloHomeProb:       math.Round(homeProb*1000) / 1000,
		EloAwayProb:       math.Round(awayProb*1000) / 1000,
		EloSpread:         math.Round(eloSpread*10) / 10,
		ProjHomeScore:     projHome,
		ProjAwayScore:     projAway,
		PredictedWinnerID: predWinnerID,
		PredictedWinner:   homeTeam,
		CalculatedAt:      time.Now(),
	}
	if predWinnerID == awayTeam.ID {
		forecast.PredictedWinner = awayTeam
	}

	// Fallback vs Hybrid Consensus evaluation with Audit Traceability
	if line == nil {
		// CASE A: ESPN / Vegas Odds NOT available (Graceful Degradation)
		forecast.ESPNAvailable = false
		forecast.ConsensusLevel = "elo_pure"
		forecast.SourcesSummary = fmt.Sprintf("%s · Elo dinámico, forma y puntos · %s %.0f vs %s %.0f", ModelVersion, homeTeam.Code, homeRating, awayTeam.Code, awayRating)
		forecast.AuditNotes = "Cuotas de ESPN no disponibles para elegir ganador. Se usó el modelo de temporada."
	} else {
		// CASE B: Hybrid Consensus Available
		forecast.ESPNAvailable = true
		provider := odds.Provider
		if provider == "" {
			provider = "ESPN"
		}

		forecast.VegasSpread = line
		vegasFavCode := ""
		if *line < 0 {
			forecast.VegasFavoriteID = &homeTeam.ID
			vegasFavCode = homeTeam.Code
		} else if *line > 0 {
			forecast.VegasFavoriteID = &awayTeam.ID
			vegasFavCode = awayTeam.Code
		}
		forecast.SourcesSummary = fmt.Sprintf("%s · Elo dinámico + %s · línea local %+.1f", ModelVersion, provider, *line)
		if vegasFavCode != "" && !strings.EqualFold(vegasFavCode, predWinnerCode) {
			forecast.ConsensusLevel = "upset_alert"
			forecast.AuditNotes = fmt.Sprintf("⚡ Alerta Sorpresa: Modelo matemático proyecta victoria de %s (%d%%), pero %s favorece a %s (%s).",
				predWinnerCode, forecast.WinProbabilityPct(), provider, vegasFavCode, odds.Details)
		} else {
			if vegasFavCode != "" && math.Abs(*line) >= 4 {
				forecast.ConsensusLevel = "high"
				forecast.AuditNotes = fmt.Sprintf("Consenso Fuerte: Modelo estadístico y línea de %s coinciden con ventaja clara para %s.", provider, predWinnerCode)
			} else {
				forecast.ConsensusLevel = "moderate"
				forecast.AuditNotes = fmt.Sprintf("Consenso Moderado: Partido cerrado con margen proyectado de %.1f pts.", math.Abs(effectiveSpread))
			}
		}
	}

	forecast.SourcesSummary += fmt.Sprintf(" · calibración %.2f", p.slope())
	return forecast
}
