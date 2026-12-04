package espn

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"nfl-quiniela-2026/db"
)

// ESPNSiteAPIHost is the base host for ESPN's public site API.
// site.api.espn.com started answering 403 (Akamai "Access Denied") to every request,
// which froze score syncing; site.web.api.espn.com serves the same payloads.
const ESPNSiteAPIHost = "https://site.web.api.espn.com"

const ESPNScoreboardURL = ESPNSiteAPIHost + "/apis/site/v2/sports/football/nfl/scoreboard"

type Client struct {
	httpClient   *http.Client
	baseURL      string
	standingsURL string
	scheduleURL  string
}

func NewClient() *Client {
	return &Client{
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
		baseURL:      ESPNScoreboardURL,
		standingsURL: ESPNSiteAPIHost + "/apis/v2/sports/football/nfl/standings",
		scheduleURL:  ESPNSiteAPIHost + "/apis/site/v2/sports/football/nfl/teams/%s/schedule",
	}
}

// NewClientWithCustomURL creates a Client pointing to custom URLs (useful for unit tests and offline testing)
func NewClientWithCustomURL(standingsURL, scheduleURL string) *Client {
	return &Client{
		httpClient: &http.Client{
			Timeout: 2 * time.Second,
		},
		baseURL:      ESPNScoreboardURL,
		standingsURL: standingsURL,
		scheduleURL:  scheduleURL,
	}
}

// MapQuinielaWeekToESPNWeek maps quiniela week numbers (1 to 22) to ESPN API parameters (espnWeek, seasonType).
// Regular season: weeks 1-18 -> seasontype=2, week=1-18.
// Postseason:
//   - week 19 (Wild Card) -> seasontype=3, week=1
//   - week 20 (Divisional) -> seasontype=3, week=2
//   - week 21 (Conference Championship) -> seasontype=3, week=3
//   - week 22 (Super Bowl) -> seasontype=3, week=5 (skips ESPN week 4 Pro Bowl)
func MapQuinielaWeekToESPNWeek(weekNum int) (espnWeek int, seasonType int) {
	if weekNum <= 18 {
		return weekNum, 2
	}
	switch weekNum {
	case 19:
		return 1, 3
	case 20:
		return 2, 3
	case 21:
		return 3, 3
	case 22:
		return 5, 3
	default:
		return 1, 3
	}
}

// FetchWeekScoreboard fetches games for a specific season, week, and seasonType (2 = regular season, 3 = postseason)
func (c *Client) FetchWeekScoreboard(year, weekNum, seasonType int) (*ESPNScoreboardResponse, error) {
	url := fmt.Sprintf("%s?dates=%d&seasontype=%d&week=%d", c.baseURL, year, seasonType, weekNum)

	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("creating espn request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetching espn scoreboard: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("espn api returned status: %d", resp.StatusCode)
	}

	var sb ESPNScoreboardResponse
	if err := json.NewDecoder(resp.Body).Decode(&sb); err != nil {
		return nil, fmt.Errorf("decoding espn response: %w", err)
	}

	return &sb, nil
}

// FetchCurrentScoreboard fetches the currently active NFL scoreboard from ESPN without query parameters
func (c *Client) FetchCurrentScoreboard() (*ESPNScoreboardResponse, error) {
	req, err := http.NewRequest(http.MethodGet, c.baseURL, nil)
	if err != nil {
		return nil, fmt.Errorf("creating espn current request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetching espn current scoreboard: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("espn api returned status: %d", resp.StatusCode)
	}

	var sb ESPNScoreboardResponse
	if err := json.NewDecoder(resp.Body).Decode(&sb); err != nil {
		return nil, fmt.Errorf("decoding espn current response: %w", err)
	}

	return &sb, nil
}

// NormalizeTeamCode handles team abbreviation differences between ESPN and standard codes
func NormalizeTeamCode(code string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	switch code {
	case "WAS", "WSH":
		return "WSH"
	case "JAC", "JAX":
		return "JAX"
	case "LA", "LAR":
		return "LAR"
	default:
		return code
	}
}

// MapESPNEventToGame maps an ESPN Event to our DB Game model
func MapESPNEventToGame(event *ESPNEvent, weekID int64, teamMap map[string]*db.Team) (*db.Game, error) {
	if len(event.Competitions) == 0 || len(event.Competitions[0].Competitors) < 2 {
		return nil, fmt.Errorf("invalid competition data for event: %s", event.ID)
	}

	comp := event.Competitions[0]
	var homeComp, awayComp *ESPNCompetitor
	for i := range comp.Competitors {
		c := &comp.Competitors[i]
		if c.HomeAway == "home" {
			homeComp = c
		} else {
			awayComp = c
		}
	}

	if homeComp == nil || awayComp == nil {
		return nil, fmt.Errorf("missing home or away competitor for event: %s", event.ID)
	}

	homeCode := NormalizeTeamCode(homeComp.Team.Abbreviation)
	awayCode := NormalizeTeamCode(awayComp.Team.Abbreviation)

	homeTeam, existsHome := teamMap[homeCode]
	awayTeam, existsAway := teamMap[awayCode]

	if !existsHome {
		return nil, fmt.Errorf("unknown home team code: %s", homeCode)
	}
	if !existsAway {
		return nil, fmt.Errorf("unknown away team code: %s", awayCode)
	}

	kickoffTime, err := ParseKickoffTime(event.Date)
	if err != nil {
		kickoffTime = time.Now()
	}

	status := "scheduled"
	state := strings.ToLower(event.Status.Type.State)
	if event.Status.Type.Completed || state == "post" {
		status = "final"
	} else if state == "in" {
		status = "in_progress"
	}

	var homeScore, awayScore *int
	if homeComp.Score != "" {
		if s, err := strconv.Atoi(homeComp.Score); err == nil {
			homeScore = &s
		}
	}
	if awayComp.Score != "" {
		if s, err := strconv.Atoi(awayComp.Score); err == nil {
			awayScore = &s
		}
	}

	statusDetail := event.Status.Type.ShortDetail
	if statusDetail == "" {
		statusDetail = event.Status.Type.Detail
	}

	// Broadcast channel detection
	broadcast := comp.Broadcast
	if broadcast == "" && len(comp.GeoBroadcasts) > 0 {
		broadcast = comp.GeoBroadcasts[0].Media.ShortName
	}

	// Game situation / Down & Distance & Possession
	situation := ""
	if comp.Situation != nil {
		downDist := comp.Situation.DownDistanceText
		if downDist == "" {
			downDist = comp.Situation.ShortDownDistanceText
		}
		lastPlay := comp.Situation.LastPlay.Text
		possessionCode := ""
		if comp.Situation.Possession != "" {
			if homeComp.ID == comp.Situation.Possession || homeComp.Team.ID == comp.Situation.Possession {
				possessionCode = homeCode
			} else if awayComp.ID == comp.Situation.Possession || awayComp.Team.ID == comp.Situation.Possession {
				possessionCode = awayCode
			}
		}

		sitObj := db.GameSituation{
			DownDistanceText: downDist,
			LastPlay:         lastPlay,
			PossessionCode:   possessionCode,
			IsRedZone:        comp.Situation.IsRedZone,
		}
		if b, err := json.Marshal(sitObj); err == nil {
			situation = string(b)
		} else if downDist != "" {
			situation = downDist
		} else if lastPlay != "" {
			situation = lastPlay
		}
	}

	// Quarter linescores
	linescoresJSON := ""
	if len(awayComp.Linescores) > 0 || len(homeComp.Linescores) > 0 {
		matrix := struct {
			Away []string `json:"away"`
			Home []string `json:"home"`
		}{
			Away: make([]string, len(awayComp.Linescores)),
			Home: make([]string, len(homeComp.Linescores)),
		}
		for i, ls := range awayComp.Linescores {
			matrix.Away[i] = fmt.Sprintf("%.0f", ls.Value)
		}
		for i, ls := range homeComp.Linescores {
			matrix.Home[i] = fmt.Sprintf("%.0f", ls.Value)
		}
		if b, err := json.Marshal(matrix); err == nil {
			linescoresJSON = string(b)
		}
	}

	return &db.Game{
		WeekID:       weekID,
		ESPNGameID:   event.ID,
		HomeTeamID:   homeTeam.ID,
		AwayTeamID:   awayTeam.ID,
		HomeTeam:     homeTeam,
		AwayTeam:     awayTeam,
		KickoffTime:  kickoffTime,
		HomeScore:    homeScore,
		AwayScore:    awayScore,
		Status:       status,
		StatusDetail: statusDetail,
		Broadcast:    broadcast,
		Situation:    situation,
		Linescores:   linescoresJSON,
	}, nil
}

// ParseKickoffTime parses ISO8601 strings from ESPN which may omit seconds (e.g. 2026-09-10T00:20Z)
func ParseKickoffTime(dateStr string) (time.Time, error) {
	formats := []string{
		"2006-01-02T15:04Z",
		"2006-01-02T15:04:05Z",
		time.RFC3339,
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02",
	}
	for _, layout := range formats {
		if t, err := time.Parse(layout, dateStr); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unable to parse kickoff date: %s", dateStr)
}

type summaryCacheEntry struct {
	data      *db.GameDetailedSummary
	expiresAt time.Time
}

var (
	summaryCache   = make(map[string]summaryCacheEntry)
	summaryCacheMu sync.Mutex
)

// FetchGameSummary fetches detailed boxscore team statistics and scoring plays for an ESPN event
func (c *Client) FetchGameSummary(espnGameID string) (*db.GameDetailedSummary, error) {
	if espnGameID == "" {
		return nil, nil
	}

	summaryCacheMu.Lock()
	if entry, found := summaryCache[espnGameID]; found && time.Now().Before(entry.expiresAt) {
		summaryCacheMu.Unlock()
		return entry.data, nil
	}
	summaryCacheMu.Unlock()

	url := fmt.Sprintf(ESPNSiteAPIHost + "/apis/site/v2/sports/football/nfl/summary?event=%s", espnGameID)
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "NFL-Quiniela-2026/1.0")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetching espn game summary: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("espn summary api returned status: %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading espn summary response: %w", err)
	}

	var espnResp ESPNSummaryResponse
	if err := json.Unmarshal(body, &espnResp); err != nil {
		return nil, fmt.Errorf("parsing espn summary json: %w", err)
	}

	result := &db.GameDetailedSummary{
		Source:       db.StatsSourceESPN,
		ScoringPlays: make([]db.ScoringPlayItem, 0, len(espnResp.ScoringPlays)),
	}

	for _, sp := range espnResp.ScoringPlays {
		result.ScoringPlays = append(result.ScoringPlays, db.ScoringPlayItem{
			Quarter:     sp.Period.Number,
			Clock:       sp.Clock.DisplayValue,
			Text:        sp.Text,
			AwayScore:   sp.AwayScore,
			HomeScore:   sp.HomeScore,
			TeamCode:    NormalizeTeamCode(sp.Team.Abbreviation),
			TeamLogoURL: sp.Team.Logo,
		})
	}

	// Extract away and home codes, scores, linescores, and status detail from header competitors if available
	var awayCode, homeCode string
	var awayScore, homeScore *int
	var statusDetail string
	var linescoresJSON string
	isLive := false
	isFinal := false

	if len(espnResp.Header.Competitions) > 0 {
		comp := espnResp.Header.Competitions[0]
		state := strings.ToLower(comp.Status.Type.State)
		if comp.Status.Type.Completed || state == "post" {
			isFinal = true
		} else if state == "in" {
			isLive = true
		}
		statusDetail = comp.Status.Type.Detail

		var awayLS, homeLS []ESPNLinescore
		for _, c := range comp.Competitors {
			if strings.EqualFold(c.HomeAway, "away") {
				awayCode = NormalizeTeamCode(c.Team.Abbreviation)
				if c.Score != "" {
					if s, err := strconv.Atoi(c.Score); err == nil {
						val := s
						awayScore = &val
					}
				}
				awayLS = c.Linescores
			} else if strings.EqualFold(c.HomeAway, "home") {
				homeCode = NormalizeTeamCode(c.Team.Abbreviation)
				if c.Score != "" {
					if s, err := strconv.Atoi(c.Score); err == nil {
						val := s
						homeScore = &val
					}
				}
				homeLS = c.Linescores
			}
		}

		if len(awayLS) > 0 || len(homeLS) > 0 {
			matrix := struct {
				Away []string `json:"away"`
				Home []string `json:"home"`
			}{
				Away: make([]string, len(awayLS)),
				Home: make([]string, len(homeLS)),
			}
			for i, ls := range awayLS {
				matrix.Away[i] = ls.FormattedValue()
			}
			for i, ls := range homeLS {
				matrix.Home[i] = ls.FormattedValue()
			}
			if b, err := json.Marshal(matrix); err == nil {
				linescoresJSON = string(b)
			}
		}
	}

	// Parse team boxscore stats
	for idx, t := range espnResp.Boxscore.Teams {
		if len(t.Statistics) == 0 {
			continue
		}

		statsMap := make(map[string]string)
		for _, s := range t.Statistics {
			if s.Name != "" {
				statsMap[s.Name] = s.DisplayValue
			}
			if s.Label != "" {
				statsMap[s.Label] = s.DisplayValue
			}
		}

		tbStats := &db.TeamBoxscoreStats{
			TeamCode:        NormalizeTeamCode(t.Team.Abbreviation),
			TeamName:        t.Team.DisplayName,
			TeamLogoURL:     t.Team.Logo,
			FirstDowns:      statsMap["firstDowns"],
			ThirdDownEff:    statsMap["thirdDownEff"],
			FourthDownEff:   statsMap["fourthDownEff"],
			TotalPlays:      statsMap["totalPlays"],
			TotalYards:      statsMap["totalYards"],
			YardsPerPlay:    statsMap["yardsPerPlay"],
			PassingYards:    statsMap["netPassingYards"],
			CompAtt:         statsMap["completionAttempts"],
			RushingYards:    statsMap["rushingYards"],
			RushingAttempts: statsMap["rushingAttempts"],
			Turnovers:       statsMap["turnovers"],
			Penalties:       statsMap["totalPenaltiesYards"],
			PossessionTime:  statsMap["possessionTime"],
		}

		if tbStats.FirstDowns == "" {
			tbStats.FirstDowns = "0"
		}
		if tbStats.ThirdDownEff == "" {
			tbStats.ThirdDownEff = "0-0"
		}
		if tbStats.FourthDownEff == "" {
			tbStats.FourthDownEff = "0-0"
		}
		if tbStats.TotalYards == "" {
			tbStats.TotalYards = "0"
		}
		if tbStats.PassingYards == "" {
			tbStats.PassingYards = "0"
		}
		if tbStats.CompAtt == "" {
			tbStats.CompAtt = "0/0"
		}
		if tbStats.RushingYards == "" {
			tbStats.RushingYards = "0"
		}
		if tbStats.Turnovers == "" {
			tbStats.Turnovers = "0"
		}
		if tbStats.Penalties == "" {
			tbStats.Penalties = "0-0"
		}
		if tbStats.PossessionTime == "" {
			tbStats.PossessionTime = "00:00"
		}

		tCode := NormalizeTeamCode(t.Team.Abbreviation)
		if awayCode != "" && tCode == awayCode {
			result.AwayStats = tbStats
		} else if homeCode != "" && tCode == homeCode {
			result.HomeStats = tbStats
		} else if idx == 0 && result.AwayStats == nil {
			result.AwayStats = tbStats
		} else if result.HomeStats == nil {
			result.HomeStats = tbStats
		}
	}

	hasAwayStats := result.AwayStats != nil
	hasHomeStats := result.HomeStats != nil
	result.HasStats = hasAwayStats && hasHomeStats

	// Parse individual player statistics (Passing, Rushing, Receiving, Defense)
	if len(espnResp.Boxscore.Players) > 0 {
		for _, pItem := range espnResp.Boxscore.Players {
			tStats := parseTeamPlayerStats(pItem)
			if tStats != nil && len(tStats.Categories) > 0 {
				code := NormalizeTeamCode(pItem.Team.Abbreviation)
				if (awayCode != "" && code == awayCode) || (result.AwayStats != nil && code == result.AwayStats.TeamCode) {
					result.AwayPlayerStats = tStats
				} else if (homeCode != "" && code == homeCode) || (result.HomeStats != nil && code == result.HomeStats.TeamCode) {
					result.HomePlayerStats = tStats
				} else if result.AwayPlayerStats == nil {
					result.AwayPlayerStats = tStats
				} else {
					result.HomePlayerStats = tStats
				}
			}
		}
		result.HasPlayerStats = (result.AwayPlayerStats != nil && len(result.AwayPlayerStats.Categories) > 0) ||
			(result.HomePlayerStats != nil && len(result.HomePlayerStats.Categories) > 0)
	}

	// Parse offensive drives (Drive Chart & Play-by-Play)
	allDrives := make([]db.DriveItem, 0, len(espnResp.Drives.Previous)+1)
	for _, drv := range espnResp.Drives.Previous {
		if drv.Team.Abbreviation != "" || drv.Description != "" || len(drv.Plays) > 0 {
			allDrives = append(allDrives, parseESPNDrive(drv, false))
		}
	}
	if espnResp.Drives.Current != nil && (espnResp.Drives.Current.Team.Abbreviation != "" || len(espnResp.Drives.Current.Plays) > 0) {
		allDrives = append(allDrives, parseESPNDrive(*espnResp.Drives.Current, true))
	}
	result.Drives = allDrives
	result.HasDrives = len(allDrives) > 0

	// Build play lookup map for winprobability enrichment
	playMap := make(map[string]ESPNDrivePlay)
	for _, drv := range espnResp.Drives.Previous {
		for _, p := range drv.Plays {
			playMap[p.ID] = p
		}
	}
	if espnResp.Drives.Current != nil {
		for _, p := range espnResp.Drives.Current.Plays {
			playMap[p.ID] = p
		}
	}

	// Parse ESPN win probability data
	if len(espnResp.WinProbability) > 0 {
		winPoints := make([]db.WinProbabilityPoint, 0, len(espnResp.WinProbability))
		var prevHomePct float64
		for i, wp := range espnResp.WinProbability {
			awayPct := 1.0 - wp.HomeWinPercentage - wp.TiePercentage
			if awayPct < 0 {
				awayPct = 0
			}

			pt := db.WinProbabilityPoint{
				PlayID:            wp.PlayID,
				HomeWinPercentage: wp.HomeWinPercentage,
				AwayWinPercentage: awayPct,
				TiePercentage:     wp.TiePercentage,
			}

			if p, ok := playMap[wp.PlayID]; ok {
				pt.Quarter = p.Period.Number
				pt.Clock = p.Clock.DisplayValue
				pt.Text = p.Text
				pt.HomeScore = p.HomeScore
				pt.AwayScore = p.AwayScore
			}

			if i == 0 {
				prevHomePct = wp.HomeWinPercentage
				pt.SwingDelta = 0
			} else {
				pt.SwingDelta = wp.HomeWinPercentage - prevHomePct
				prevHomePct = wp.HomeWinPercentage
			}

			winPoints = append(winPoints, pt)
		}

		result.WinProbability = winPoints
		result.HasWinProb = len(winPoints) > 0
		if len(winPoints) > 0 {
			lastPt := winPoints[len(winPoints)-1]
			result.CurrentHomeWinPct = int(math.Round(lastPt.HomeWinPercentage * 100))
			result.CurrentAwayWinPct = int(math.Round(lastPt.AwayWinPercentage * 100))
			if result.CurrentHomeWinPct == 0 && result.CurrentAwayWinPct == 0 {
				result.CurrentHomeWinPct = 50
				result.CurrentAwayWinPct = 50
			}
		}
	}

	// Parse GameInfo (Venue, Weather, Officials)
	if espnResp.GameInfo.Venue.FullName != "" {
		vInfo := &db.GameVenueInfo{
			VenueName:  espnResp.GameInfo.Venue.FullName,
			City:       espnResp.GameInfo.Venue.Address.City,
			State:      espnResp.GameInfo.Venue.Address.State,
			Attendance: espnResp.GameInfo.Attendance,
		}
		if espnResp.GameInfo.Venue.Grass {
			vInfo.Surface = "Pasto Natural"
		} else {
			vInfo.Surface = "Pasto Artificial"
		}
		if espnResp.GameInfo.Weather != nil {
			vInfo.WeatherTemp = espnResp.GameInfo.Weather.DisplayValue
			if vInfo.WeatherTemp == "" && espnResp.GameInfo.Weather.Temperature > 0 {
				vInfo.WeatherTemp = fmt.Sprintf("%d°F", espnResp.GameInfo.Weather.Temperature)
			}
			if espnResp.GameInfo.Weather.Gust > 0 {
				vInfo.WeatherWind = fmt.Sprintf("%d mph", espnResp.GameInfo.Weather.Gust)
			}
		}
		for _, off := range espnResp.GameInfo.Officials {
			if strings.EqualFold(off.Position.Name, "Referee") {
				vInfo.Referee = off.FullName
				break
			}
		}
		result.VenueInfo = vInfo
	}

	// Parse Game Leaders (Passing, Rushing, Receiving)
	if len(espnResp.Leaders) > 0 {
		var leaderItems []db.GameLeaderItem
		for _, grp := range espnResp.Leaders {
			tCode := NormalizeTeamCode(grp.Team.Abbreviation)
			tLogo := grp.Team.Logo
			for _, cat := range grp.Leaders {
				catTitle := ""
				switch strings.ToLower(cat.Name) {
				case "passingyards":
					catTitle = "Pase"
				case "rushingyards":
					catTitle = "Acarreo"
				case "receivingyards":
					catTitle = "Recepción"
				}
				if catTitle == "" {
					continue
				}
				for _, lead := range cat.Leaders {
					if lead.Athlete.FullName == "" && lead.Athlete.DisplayName == "" {
						continue
					}
					name := lead.Athlete.DisplayName
					if name == "" {
						name = lead.Athlete.FullName
					}
					disp := lead.DisplayValue
					val := lead.MainStat.Value
					if val != "" && lead.MainStat.Label != "" {
						val += " " + lead.MainStat.Label
					}
					headshot := lead.Athlete.Headshot.Href
					if headshot == "" {
						headshot = tLogo
					}
					leaderItems = append(leaderItems, db.GameLeaderItem{
						Category:    catTitle,
						PlayerName:  name,
						TeamCode:    tCode,
						TeamLogoURL: tLogo,
						Jersey:      lead.Athlete.Jersey,
						Position:    lead.Athlete.Position.Abbreviation,
						HeadshotURL: headshot,
						DisplayStat: disp,
						Value:       val,
					})
					break // 1 leader per category per team
				}
			}
		}
		if len(leaderItems) > 0 {
			result.Leaders = leaderItems
			result.HasLeaders = true
		}
	}

	result.StatusDetail = statusDetail
	if isFinal {
		result.GameStatus = "final"
	} else if isLive {
		result.GameStatus = "in_progress"
	} else {
		result.GameStatus = "scheduled"
	}
	result.AwayScore = awayScore
	result.HomeScore = homeScore
	result.Linescores = linescoresJSON

	cacheDuration := 60 * time.Second
	if isLive {
		cacheDuration = 8 * time.Second
	} else if isFinal && result.HasStats {
		cacheDuration = 10 * time.Minute
	} else if result.HasStats && (result.HasPlayerStats || len(result.ScoringPlays) > 0) {
		cacheDuration = 2 * time.Minute
	}

	summaryCacheMu.Lock()
	summaryCache[espnGameID] = summaryCacheEntry{
		data:      result,
		expiresAt: time.Now().Add(cacheDuration),
	}
	summaryCacheMu.Unlock()

	return result, nil
}

func mapESPNDriveResult(result, displayResult string) (string, string) {
	normResult := strings.ToUpper(strings.TrimSpace(result))
	display := strings.TrimSpace(displayResult)

	switch normResult {
	case "TD", "TOUCHDOWN":
		return "TD", "Touchdown"
	case "FG", "FIELD GOAL":
		return "FG", "Gol de Campo"
	case "MISSED FG", "MISSED FIELD GOAL":
		return "MISSED FG", "Gol de Campo Fallado"
	case "BLOCKED FG":
		return "BLOCKED FG", "Gol de Campo Bloqueado"
	case "PUNT":
		return "PUNT", "Despeje"
	case "BLOCKED PUNT":
		return "BLOCKED PUNT", "Despeje Bloqueado"
	case "INT", "INTERCEPTION":
		return "INT", "Intercepción"
	case "FUMBLE":
		return "FUMBLE", "Balón Suelto"
	case "DOWNS":
		return "DOWNS", "Pérdida en 4ta Oportunidad"
	case "SAFETY":
		return "SAFETY", "Safety"
	case "END OF HALF", "END OF 4TH QUARTER", "END OF GAME":
		return "FIN", "Fin de Tiempo"
	default:
		if display == "" {
			display = normResult
		}
		return normResult, display
	}
}

func parseESPNDrive(d ESPNDrive, isCurrent bool) db.DriveItem {
	logo := d.Team.Logo
	if logo == "" && len(d.Team.Logos) > 0 {
		logo = d.Team.Logos[0].Href
	}
	resCode, resLabel := mapESPNDriveResult(d.Result, d.DisplayResult)

	desc := d.Description
	if desc == "" && (d.OffensivePlays > 0 || d.Yards != 0) {
		desc = fmt.Sprintf("%d jugadas, %d yds", d.OffensivePlays, d.Yards)
		if d.TimeElapsed.DisplayValue != "" {
			desc += ", " + d.TimeElapsed.DisplayValue
		}
	}

	plays := make([]db.DrivePlayItem, 0, len(d.Plays))
	for _, p := range d.Plays {
		downDist := p.End.ShortDownDistanceText
		if downDist == "" {
			downDist = p.End.DownDistanceText
		}
		if downDist == "" {
			downDist = p.Start.DownDistanceText
		}
		plays = append(plays, db.DrivePlayItem{
			PlayID:           p.ID,
			Quarter:          p.Period.Number,
			Clock:            p.Clock.DisplayValue,
			Text:             p.Text,
			Type:             p.Type.Text,
			StatYardage:      p.StatYardage,
			DownDistanceText: downDist,
			IsScoringPlay:    p.ScoringPlay,
		})
	}

	return db.DriveItem{
		ID:            d.ID,
		TeamCode:      NormalizeTeamCode(d.Team.Abbreviation),
		TeamName:      d.Team.DisplayName,
		TeamLogoURL:   logo,
		Description:   desc,
		PlaysCount:    d.OffensivePlays,
		Yards:         d.Yards,
		TimeElapsed:   d.TimeElapsed.DisplayValue,
		StartPeriod:   d.Start.Period.Number,
		StartClock:    d.Start.Clock.DisplayValue,
		StartField:    d.Start.Text,
		EndField:      d.End.Text,
		Result:        resCode,
		DisplayResult: resLabel,
		IsScore:       d.IsScore || resCode == "TD" || resCode == "FG",
		IsCurrent:     isCurrent,
		Plays:         plays,
	}
}

func parseTeamPlayerStats(item ESPNBoxscorePlayerTeam) *db.TeamPlayerStats {
	if len(item.Statistics) == 0 {
		return nil
	}

	code := NormalizeTeamCode(item.Team.Abbreviation)
	cats := make([]db.PlayerStatCategory, 0, len(item.Statistics))

	for _, c := range item.Statistics {
		if len(c.Athletes) == 0 {
			continue
		}

		title := c.Text
		switch strings.ToLower(c.Name) {
		case "passing":
			title = "Pase"
		case "rushing":
			title = "Acarreo"
		case "receiving":
			title = "Recepción"
		case "defensive":
			title = "Defensiva"
		case "kicking":
			title = "Pateo"
		case "punting":
			title = "Despejes"
		case "interceptions":
			title = "Intercepciones"
		default:
			if title == "" {
				title = cases.Title(language.Und).String(c.Name)
			}
		}

		players := make([]db.PlayerStatEntry, 0, len(c.Athletes))
		for _, a := range c.Athletes {
			name := a.Athlete.DisplayName
			if name == "" {
				name = a.Athlete.ShortName
			}
			headshot := ""
			if a.Athlete.Headshot != nil {
				headshot = a.Athlete.Headshot.Href
			}

			players = append(players, db.PlayerStatEntry{
				Name:        name,
				Jersey:      a.Athlete.Jersey,
				Position:    a.Athlete.Position.Abbreviation,
				HeadshotURL: headshot,
				Stats:       a.Stats,
			})
		}

		if len(players) > 0 {
			cats = append(cats, db.PlayerStatCategory{
				Name:    c.Name,
				Title:   title,
				Labels:  c.Labels,
				Players: players,
			})
		}
	}

	if len(cats) == 0 {
		return nil
	}

	return &db.TeamPlayerStats{
		TeamCode:   code,
		TeamName:   item.Team.DisplayName,
		TeamLogo:   item.Team.Logo,
		Categories: cats,
	}
}
