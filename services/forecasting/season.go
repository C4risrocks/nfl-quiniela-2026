package forecasting

import (
	"math"
	"time"

	"nfl-quiniela-2026/db"
)

const ModelVersion = "Q2.0"

type teamState struct {
	rating                          float64
	recent                          []float64
	pointsFor, pointsAgainst, games int
	last                            time.Time
}

type Predictor struct {
	teams    map[string]*teamState
	absences map[string]float64
	// Regularized slope for the non-market forecast, fitted on past weeks only.
	covariance, variance float64
}

func NewPredictor() *Predictor {
	return &Predictor{teams: map[string]*teamState{}, absences: map[string]float64{}}
}

func (p *Predictor) team(code string) *teamState {
	if p.teams[code] == nil {
		return &teamState{rating: GetTeamRating(code)}
	}
	return p.teams[code]
}

func (t *teamState) record(at time.Time, forPts, against int, result, change float64) {
	t.rating += change
	t.recent = append(t.recent, result)
	if len(t.recent) > 5 {
		t.recent = t.recent[1:]
	}
	t.pointsFor += forPts
	t.pointsAgainst += against
	t.games++
	t.last = at
}

func (t *teamState) form() float64 {
	var wins float64
	for _, r := range t.recent {
		wins += r
	}
	return (wins + 1) / (float64(len(t.recent)) + 2)
}

func (t *teamState) margin() float64 {
	return float64(t.pointsFor-t.pointsAgainst) / float64(t.games+3)
}

func clamp(x, lo, hi float64) float64   { return math.Max(lo, math.Min(hi, x)) }
func spreadProb(spread float64) float64 { return 1 / (1 + math.Pow(10, spread*25/400)) }

func (p *Predictor) base(at time.Time, h, a *teamState) float64 {
	// Local advantage is accounted for separately from neutral Elo.
	sum, weight := 25*spreadProb((a.rating-h.rating)/25), 25.0
	rest := 0.0
	if h.games > 0 && a.games > 0 {
		sum += 15*(.5+(h.form()-a.form())/2) + 10*spreadProb((a.margin()-h.margin())/2)
		weight += 25
		if at.After(h.last) && at.After(a.last) {
			rest = clamp(a.last.Sub(h.last).Hours()/24, -4, 4)
		}
	}
	sum += 5 * spreadProb(-(HomeFieldAdvantage/25 + rest*.5))
	return sum / (weight + 5)
}

func (p *Predictor) slope() float64 {
	return clamp((1+p.covariance)/(1+p.variance), .5, 1.5)
}

// ObserveWeek updates ratings only after every prediction in that week has been evaluated.
func (p *Predictor) ObserveWeek(games []*db.Game) {
	for _, g := range games {
		if g.Status != "final" || g.HomeScore == nil || g.AwayScore == nil || g.KickoffTime.IsZero() {
			continue
		}
		h, a := p.team(g.HomeTeam.Code), p.team(g.AwayTeam.Code)
		p.teams[g.HomeTeam.Code], p.teams[g.AwayTeam.Code] = h, a
		result := .5
		if *g.HomeScore > *g.AwayScore {
			result = 1
		} else if *g.HomeScore < *g.AwayScore {
			result = 0
		}
		x := p.base(g.KickoffTime, h, a) - .5
		p.covariance += x * (result - .5)
		p.variance += x * x
		expected, _ := EloWinProbability(h.rating, a.rating)
		change := 32 * (result - expected)
		h.record(g.KickoffTime, *g.HomeScore, *g.AwayScore, result, change)
		a.record(g.KickoffTime, *g.AwayScore, *g.HomeScore, 1-result, -change)
	}
}

func (p *Predictor) probability(g *db.Game, home, away string, market *float64) float64 {
	h, a := p.team(home), p.team(away)
	base := .5 + (p.base(g.KickoffTime, h, a)-.5)*p.slope()
	sum, weight := 55*base, 55.0
	if market != nil {
		sum += 35 * spreadProb(*market)
		weight += 35
	}
	if g.KickoffTime.After(time.Now()) && time.Until(g.KickoffTime) <= 7*24*time.Hour {
		if delta := p.absences[away] - p.absences[home]; delta != 0 {
			sum += 10 * clamp(.5+delta, 0, 1)
			weight += 10
		}
	}
	return clamp(sum/weight, .05, .95)
}
