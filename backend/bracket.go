/*
 * File: bracket.go
 * Desc: Resolves template-driven bracket state for admin controls and future OBS overlays.
 * Deps: Go fmt/math/sort/strconv/strings.
 * Copyright (c) 2026 Andres Trujillo [Mateus] byUwUr
 */
package backend

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

const (
	_BRACKET_VIEW_ALL     = "all"
	_BRACKET_VIEW_WINNERS = "winners"
	_BRACKET_VIEW_LOSERS  = "losers"
	_BRACKET_VIEW_FINALS  = "finals"
	_BRACKET_VIEW_TOP8    = "top8"

	_PARTICIPANT_STATUS_PLAYER  = "player"
	_PARTICIPANT_STATUS_TBD     = "tbd"
	_PARTICIPANT_STATUS_BYE     = "bye"
	_PARTICIPANT_STATUS_PENDING = "pending"

	_MATCH_STATUS_PENDING  = "pending"
	_MATCH_STATUS_READY    = "ready"
	_MATCH_STATUS_COMPLETE = "complete"
	_MATCH_STATUS_BYE      = "bye"

	_MATCH_REASON_BYE = "bye"
	_MATCH_REASON_DQ  = "dq"
)

// BracketProjection is the resolved bracket document shared by admin and overlays.
type BracketProjection struct {
	Event        EventInfo           `json:"event"`
	Current      string              `json:"current"`
	Format       string              `json:"format"`
	Size         int                 `json:"size"`
	View         string              `json:"view"`
	OverlayView  string              `json:"overlay_view"`
	ManagerView  string              `json:"manager_view"`
	Started      bool                `json:"started"`
	CanRandomize bool                `json:"can_randomize"`
	Views        []BracketViewOption `json:"views"`
	SeedOptions  []BracketSeedOption `json:"seed_options"`
	Sections     []BracketSection    `json:"sections"`
	MatchCount   int                 `json:"match_count"`
	PlayerCount  int                 `json:"player_count"`
	Error        string              `json:"error,omitempty"`
}

// BracketViewOption describes a selectable overlay slice.
type BracketViewOption struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

// BracketSeedOption describes one editable seed slot for admin swap controls.
type BracketSeedOption struct {
	Seed     int    `json:"seed"`
	PlayerID string `json:"player_id"`
	Name     string `json:"name"`
	Team     string `json:"team"`
	Bye      bool   `json:"bye"`
}

// BracketSection groups rounds by bracket side.
type BracketSection struct {
	Key    string         `json:"key"`
	Name   string         `json:"name"`
	Rounds []BracketRound `json:"rounds"`
}

// BracketRound groups matches that belong in the same visual column.
type BracketRound struct {
	Key     string             `json:"key"`
	Name    string             `json:"name"`
	Matches []BracketMatchView `json:"matches"`
}

// BracketMatchView is one template match resolved against live tournament state.
type BracketMatchView struct {
	ID        string              `json:"id"`
	Name      string              `json:"name"`
	Group     string              `json:"group"`
	Round     string              `json:"round"`
	Order     int                 `json:"order"`
	Current   bool                `json:"current"`
	Optional  bool                `json:"optional"`
	Reset     bool                `json:"reset"`
	WinnerTo  string              `json:"winner_to,omitempty"`
	LoserTo   string              `json:"loser_to,omitempty"`
	Player1   ResolvedParticipant `json:"player1"`
	Player2   ResolvedParticipant `json:"player2"`
	State     MatchState          `json:"state"`
	Status    string              `json:"status"`
	CanPlay   bool                `json:"can_play"`
	CanDecide bool                `json:"can_decide"`
	WinnerID  string              `json:"winner_id,omitempty"`
	LoserID   string              `json:"loser_id,omitempty"`
}

// ===== BRACKET VIEW API =====

// GetBracketView resolves the current tournament into a display/overlay bracket.
func (a *App) GetBracketView(view string) (BracketProjection, error) {
	a.mu.Lock()
	state, loadErr := a.loadTournamentLocked()
	a.mu.Unlock()
	if loadErr != nil {
		return BracketProjection{}, loadErr
	}

	template, err := loadBracketTemplate(state.Event.Format, state.Event.Size)
	if err != nil {
		template = emptyBracketTemplate(state.Event.Format, state.Event.Size, err.Error())
	}
	return buildBracketProjection(state, template, view), nil
}

// ===== BRACKET PROJECTION =====

// buildBracketProjection resolves every template match and filters by view.
func buildBracketProjection(state TournamentState, template BracketTemplate, requestedView string) BracketProjection {
	view := selectedBracketView(requestedView, state.Bracket.OverlayView, template.Type)
	overlayView := selectedBracketView("", state.Bracket.OverlayView, template.Type)
	managerView := selectedBracketView("", state.Bracket.ManagerView, template.Type)
	started := hasBracketStarted(state, template)
	options := bracketViewOptions(template.Type)
	builder := newBracketProjectionBuilder()
	matchCount := 0

	for _, matchID := range sortedTemplateMatchIDs(template) {
		templateMatch := template.Matches[matchID]
		matchView := bracketMatchView(matchID, templateMatch, state, template)
		// Admin and overlays can request a slice of the full graph without changing bracket state.
		if !bracketViewAllows(view, matchView, template) {
			continue
		}

		matchCount++
		builder.add(matchView)
	}

	return BracketProjection{
		Event:        state.Event,
		Current:      state.Current,
		Format:       template.Type,
		Size:         template.Size,
		View:         view,
		OverlayView:  overlayView,
		ManagerView:  managerView,
		Started:      started,
		CanRandomize: !started,
		Views:        options,
		SeedOptions:  bracketSeedOptions(state),
		Sections:     builder.sections(),
		MatchCount:   matchCount,
		PlayerCount:  activePlayerCount(state),
		Error:        template.Error,
	}
}

type bracketProjectionBuilder struct {
	sectionsByKey   map[string]*BracketSection
	roundsBySection map[string]map[string]*BracketRound
	sectionOrder    []string
	roundOrder      map[string][]string
}

// newBracketProjectionBuilder initializes ordered section and round indexes.
func newBracketProjectionBuilder() *bracketProjectionBuilder {
	return &bracketProjectionBuilder{
		sectionsByKey:   map[string]*BracketSection{},
		roundsBySection: map[string]map[string]*BracketRound{},
		sectionOrder:    []string{},
		roundOrder:      map[string][]string{},
	}
}

// add groups one resolved match by bracket section and display round.
func (builder *bracketProjectionBuilder) add(match BracketMatchView) {
	if _, ok := builder.sectionsByKey[match.Group]; !ok {
		builder.sectionsByKey[match.Group] = &BracketSection{Key: match.Group, Name: bracketGroupName(match.Group)}
		builder.roundsBySection[match.Group] = map[string]*BracketRound{}
		builder.sectionOrder = append(builder.sectionOrder, match.Group)
	}

	roundKey := normalizeRoundKey(match.Round)
	if _, ok := builder.roundsBySection[match.Group][roundKey]; !ok {
		builder.roundsBySection[match.Group][roundKey] = &BracketRound{Key: roundKey, Name: match.Round}
		builder.roundOrder[match.Group] = append(builder.roundOrder[match.Group], roundKey)
	}
	builder.roundsBySection[match.Group][roundKey].Matches = append(builder.roundsBySection[match.Group][roundKey].Matches, match)
}

// sections returns grouped sections in deterministic bracket order.
func (builder *bracketProjectionBuilder) sections() []BracketSection {
	sections := make([]BracketSection, 0, len(builder.sectionOrder))
	// Sort after grouping so JSON object iteration cannot change bracket layout.
	sort.SliceStable(builder.sectionOrder, func(i, j int) bool {
		return bracketGroupSort(builder.sectionOrder[i]) < bracketGroupSort(builder.sectionOrder[j])
	})
	for _, sectionKey := range builder.sectionOrder {
		section := *builder.sectionsByKey[sectionKey]
		builder.appendSortedRounds(&section, sectionKey)
		sections = append(sections, section)
	}
	return sections
}

// appendSortedRounds copies one section's rounds and matches in display order.
func (builder *bracketProjectionBuilder) appendSortedRounds(section *BracketSection, sectionKey string) {
	keys := builder.roundOrder[sectionKey]
	sort.SliceStable(keys, func(i, j int) bool {
		left := builder.roundsBySection[sectionKey][keys[i]]
		right := builder.roundsBySection[sectionKey][keys[j]]
		return roundSortOrder(left.Matches) < roundSortOrder(right.Matches)
	})
	for _, roundKey := range keys {
		round := *builder.roundsBySection[sectionKey][roundKey]
		sort.SliceStable(round.Matches, func(i, j int) bool {
			return round.Matches[i].Order < round.Matches[j].Order
		})
		section.Rounds = append(section.Rounds, round)
	}
}

// ===== MATCH VIEWS =====

// bracketMatchView resolves one template match into the admin/overlay shape.
func bracketMatchView(matchID string, templateMatch TemplateMatch, state TournamentState, template BracketTemplate) BracketMatchView {
	player1 := resolveParticipant(templateMatch.Player1, state)
	player2 := resolveParticipant(templateMatch.Player2, state)
	matchState := state.Matches[matchID]
	if !resetMatchEligible(templateMatch, template, state) {
		player1 = unresolvedParticipant(templateMatch.Player1, "", "Reset not required")
		player2 = unresolvedParticipant(templateMatch.Player2, "", "Reset not required")
		matchState = MatchState{}
	}
	// Older JSON may only have Winner. Derive Loser for display without rewriting here.
	if matchState.Winner != "" && matchState.Loser == "" {
		switch matchState.Winner {
		case player1.PlayerID:
			matchState.Loser = player2.PlayerID
		case player2.PlayerID:
			matchState.Loser = player1.PlayerID
		}
	}
	if matchState.Winner != "" && matchState.Reason == "" && (player1.Status == _PARTICIPANT_STATUS_BYE || player2.Status == _PARTICIPANT_STATUS_BYE) {
		// BYE matches should explain why the other side advanced in admin and overlays.
		matchState.Reason = _MATCH_REASON_BYE
	}
	group := bracketMatchGroup(templateMatch)
	round := bracketMatchRound(templateMatch, group)
	status := bracketMatchStatus(player1, player2, matchState)

	return BracketMatchView{
		ID:        matchID,
		Name:      matchName(matchID, templateMatch),
		Group:     group,
		Round:     round,
		Order:     bracketMatchOrder(matchID, templateMatch),
		Current:   matchID == state.Current,
		Optional:  templateMatch.Optional,
		Reset:     templateMatch.Reset,
		WinnerTo:  templateMatch.WinnerTo,
		LoserTo:   templateMatch.LoserTo,
		Player1:   player1,
		Player2:   player2,
		State:     matchState,
		Status:    status,
		CanPlay:   status == _MATCH_STATUS_READY,
		CanDecide: canDecideWinner(player1) && canDecideWinner(player2),
		WinnerID:  matchState.Winner,
		LoserID:   matchState.Loser,
	}
}

// bracketMatchStatus reports whether a match is pending, playable, complete, or BYE-driven.
func bracketMatchStatus(player1 ResolvedParticipant, player2 ResolvedParticipant, state MatchState) string {
	if state.Winner != "" {
		return _MATCH_STATUS_COMPLETE
	}
	if player1.Status == _PARTICIPANT_STATUS_BYE || player2.Status == _PARTICIPANT_STATUS_BYE {
		return _MATCH_STATUS_BYE
	}
	if canDecideWinner(player1) && canDecideWinner(player2) {
		return _MATCH_STATUS_READY
	}
	return _MATCH_STATUS_PENDING
}

// canDecideWinner checks whether a participant is a real resolved player.
func canDecideWinner(participant ResolvedParticipant) bool {
	return participant.Resolved && participant.Status == _PARTICIPANT_STATUS_PLAYER && participant.PlayerID != ""
}

// winnerLoserIDs validates a requested winner and returns the paired winner/loser IDs.
func winnerLoserIDs(winnerPlayerID string, player1 ResolvedParticipant, player2 ResolvedParticipant) (string, string, error) {
	if !canDecideWinner(player1) || !canDecideWinner(player2) {
		return "", "", fmt.Errorf("match is not ready to decide")
	}
	switch winnerPlayerID {
	case player1.PlayerID:
		return player1.PlayerID, player2.PlayerID, nil
	case player2.PlayerID:
		return player2.PlayerID, player1.PlayerID, nil
	default:
		return "", "", fmt.Errorf("winner is not a participant: %s", winnerPlayerID)
	}
}

// templateParticipantSide returns player1 or player2 from a template match by numeric side.
func templateParticipantSide(match TemplateMatch, side int) (TemplateParticipant, error) {
	switch side {
	case 1:
		return match.Player1, nil
	case 2:
		return match.Player2, nil
	default:
		return TemplateParticipant{}, fmt.Errorf("unknown participant side: %d", side)
	}
}

// ===== BYE ADVANCEMENT =====

// applyByeAdvancement repeatedly advances non-BYE players through template winner sources.
func applyByeAdvancement(state *TournamentState, template BracketTemplate) {
	if state.Matches == nil {
		state.Matches = map[string]MatchState{}
	}

	// Propagate until stable because one BYE can reveal another BYE-driven downstream match.
	for changed := true; changed; {
		changed = false
		for _, matchID := range sortedTemplateMatchIDs(template) {
			templateMatch := template.Matches[matchID]
			if !resetMatchEligible(templateMatch, template, *state) {
				continue
			}
			matchState := state.Matches[matchID]
			if matchState.Winner != "" {
				continue
			}

			player1 := resolveParticipant(templateMatch.Player1, *state)
			player2 := resolveParticipant(templateMatch.Player2, *state)
			winnerID := ""
			loserID := ""
			switch {
			case player1.Status == _PARTICIPANT_STATUS_BYE && canDecideWinner(player2):
				winnerID = player2.PlayerID
				loserID = player1.PlayerID
			case player2.Status == _PARTICIPANT_STATUS_BYE && canDecideWinner(player1):
				winnerID = player1.PlayerID
				loserID = player2.PlayerID
			default:
				continue
			}

			matchState.Winner = winnerID
			matchState.Loser = loserID
			matchState.Reason = _MATCH_REASON_BYE
			state.Matches[matchID] = matchState
			changed = true
		}
	}
}

// rejectRecordedDescendants protects results and scores from a changed participant source.
func rejectRecordedDescendants(state TournamentState, template BracketTemplate, sourceID string) error {
	affected := map[string]bool{sourceID: true}
	for changed := true; changed; {
		changed = false
		for id, match := range template.Matches {
			if affected[id] {
				continue
			}
			if affected[match.Player1.Match] || affected[match.Player2.Match] {
				affected[id] = true
				changed = true
			}
		}
	}
	for _, id := range sortedTemplateMatchIDs(template) {
		if id != sourceID && affected[id] && recordedMatchHistory(state.Matches[id]) {
			return fmt.Errorf("clear result and scores for dependent match %s before changing %s", id, sourceID)
		}
	}
	return nil
}

// ===== MATCH HISTORY =====

// recordedMatchHistory excludes generated setup BYEs but includes any recorded score.
func recordedMatchHistory(match MatchState) bool {
	return match.Player1Score != 0 || match.Player2Score != 0 || (match.Reason != _MATCH_REASON_BYE && (match.Winner != "" || match.Loser != ""))
}

// bracketHasRecordedHistory protects topology changes even when template IDs are reused.
func bracketHasRecordedHistory(state TournamentState) bool {
	for _, match := range state.Matches {
		if recordedMatchHistory(match) {
			return true
		}
	}
	return false
}

// normalizeMatchReason converts UI/backend aliases into persisted result reason keys.
func normalizeMatchReason(reason string) string {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case _MATCH_REASON_BYE:
		return _MATCH_REASON_BYE
	case _MATCH_REASON_DQ, "disqualification", "disqualified":
		return _MATCH_REASON_DQ
	default:
		return ""
	}
}

// clearSetupMatchResults removes auto-generated BYE results before recalculating setup state.
func clearSetupMatchResults(state *TournamentState) {
	for matchID, matchState := range state.Matches {
		if matchState.Reason != _MATCH_REASON_BYE {
			continue
		}
		matchState.Winner = ""
		matchState.Loser = ""
		matchState.Reason = ""
		state.Matches[matchID] = matchState
	}
}

// hasBracketStarted reports whether any real score or non-BYE result has been recorded.
func hasBracketStarted(state TournamentState, template BracketTemplate) bool {
	for matchID, matchState := range state.Matches {
		if matchState.Player1Score != 0 || matchState.Player2Score != 0 {
			return true
		}
		if matchState.Winner == "" && matchState.Loser == "" {
			continue
		}

		templateMatch, ok := template.Matches[matchID]
		if !ok {
			return true
		}
		player1 := resolveParticipant(templateMatch.Player1, state)
		player2 := resolveParticipant(templateMatch.Player2, state)
		if player1.Status == _PARTICIPANT_STATUS_BYE || player2.Status == _PARTICIPANT_STATUS_BYE {
			// Auto-advanced setup BYEs should not block reset/randomize before play starts.
			continue
		}
		if matchState.Reason == _MATCH_REASON_BYE {
			continue
		}
		return true
	}
	return false
}

// firstTemplateMatchID returns the first playable template match in display order.
func firstTemplateMatchID(template BracketTemplate) string {
	ids := sortedTemplateMatchIDs(template)
	if len(ids) == 0 {
		return ""
	}
	return ids[0]
}

// ===== VIEW SELECTION =====

// selectedBracketView chooses the requested, stored, or default overlay/admin view.
func selectedBracketView(requested string, stored string, format string) string {
	for _, candidate := range []string{requested, stored, _BRACKET_VIEW_ALL} {
		if strings.TrimSpace(candidate) == "" {
			continue
		}
		key := normalizeBracketViewKey(candidate)
		for _, option := range bracketViewOptions(format) {
			if option.Key == key {
				return key
			}
		}
	}
	return _BRACKET_VIEW_ALL
}

// normalizeBracketViewKey accepts friendly aliases for the supported bracket view keys.
func normalizeBracketViewKey(view string) string {
	switch strings.ToLower(strings.TrimSpace(view)) {
	case _BRACKET_VIEW_WINNERS, "winner", "upper":
		return _BRACKET_VIEW_WINNERS
	case _BRACKET_VIEW_LOSERS, "loser", "lower":
		return _BRACKET_VIEW_LOSERS
	case _BRACKET_VIEW_FINALS, "final", "grand_finals", "grand":
		return _BRACKET_VIEW_FINALS
	case _BRACKET_VIEW_TOP8, "top", "top_8", "top-8":
		return _BRACKET_VIEW_TOP8
	default:
		return _BRACKET_VIEW_ALL
	}
}

// bracketViewOptions returns the views available for the selected bracket format.
func bracketViewOptions(format string) []BracketViewOption {
	normalized := strings.ToLower(strings.TrimSpace(format))
	options := []BracketViewOption{{Key: _BRACKET_VIEW_ALL, Name: "Full bracket"}}
	options = append(options, BracketViewOption{Key: _BRACKET_VIEW_TOP8, Name: "Top 8"})
	if strings.Contains(normalized, "double") {
		options = append(options,
			BracketViewOption{Key: _BRACKET_VIEW_WINNERS, Name: "Winners bracket"},
			BracketViewOption{Key: _BRACKET_VIEW_LOSERS, Name: "Losers bracket"},
		)
	}
	if strings.Contains(normalized, "single") || strings.Contains(normalized, "double") {
		options = append(options, BracketViewOption{Key: _BRACKET_VIEW_FINALS, Name: "Finals"})
	}
	return options
}

// bracketViewAllows checks whether a bracket group belongs in a requested view.
func bracketViewAllows(view string, match BracketMatchView, template BracketTemplate) bool {
	switch view {
	case _BRACKET_VIEW_WINNERS:
		return match.Group == _BRACKET_VIEW_WINNERS
	case _BRACKET_VIEW_LOSERS:
		return match.Group == _BRACKET_VIEW_LOSERS
	case _BRACKET_VIEW_FINALS:
		return match.Group == _BRACKET_VIEW_FINALS
	case _BRACKET_VIEW_TOP8:
		return bracketMatchInTop8(match, template)
	default:
		return true
	}
}

// bracketMatchInTop8 keeps the final eight-player phase for common bracket templates.
func bracketMatchInTop8(match BracketMatchView, template BracketTemplate) bool {
	if template.Size <= 8 {
		return true
	}

	round := strings.ToLower(match.Round)
	switch match.Group {
	case _BRACKET_VIEW_FINALS:
		return true
	case _BRACKET_VIEW_WINNERS:
		return strings.Contains(round, "quarter") || strings.Contains(round, "semi") || strings.Contains(round, "final")
	case _BRACKET_VIEW_LOSERS:
		if strings.Contains(round, "final") {
			return true
		}
		roundNumber, ok := bracketRoundNumber(match.Round)
		return ok && roundNumber >= top8LosersRoundStart(template)
	default:
		// Swiss, round robin, and custom templates do not expose a universal top-8 cut.
		return true
	}
}

// top8LosersRoundStart infers where the double-elimination losers side reaches Top 8.
func top8LosersRoundStart(template BracketTemplate) int {
	maxRound := 0
	for _, match := range template.Matches {
		if bracketMatchGroup(match) != _BRACKET_VIEW_LOSERS {
			continue
		}
		roundNumber, ok := bracketRoundNumber(bracketMatchRound(match, _BRACKET_VIEW_LOSERS))
		if ok && roundNumber > maxRound {
			maxRound = roundNumber
		}
	}
	if maxRound <= 0 {
		return 1
	}
	return max(1, maxRound-2)
}

// bracketRoundNumber extracts the numeric part from names like "Losers Round 5".
func bracketRoundNumber(round string) (int, bool) {
	fields := strings.Fields(round)
	for index := len(fields) - 1; index >= 0; index-- {
		value, err := strconv.Atoi(strings.Trim(fields[index], ":-#"))
		if err == nil {
			return value, true
		}
	}
	return 0, false
}

// bracketGroupName converts internal group keys into operator-facing labels.
func bracketGroupName(group string) string {
	switch group {
	case _BRACKET_VIEW_WINNERS:
		return "Winners"
	case _BRACKET_VIEW_LOSERS:
		return "Losers"
	case _BRACKET_VIEW_FINALS:
		return "Finals"
	case "robin":
		return "Round Robin"
	case "roundrobin":
		return "Round Robin"
	case "swiss":
		return "Swiss"
	default:
		return "Bracket"
	}
}

// bracketGroupSort keeps winners, losers, and finals in a stable visual order.
func bracketGroupSort(group string) int {
	switch group {
	case _BRACKET_VIEW_WINNERS:
		return 10
	case _BRACKET_VIEW_LOSERS:
		return 20
	case _BRACKET_VIEW_FINALS:
		return 30
	default:
		return 40
	}
}

// bracketMatchGroup resolves the visual section for a template match.
func bracketMatchGroup(match TemplateMatch) string {
	if match.Group != "" {
		// Prefer explicit template groups; name sniffing is only a compatibility fallback.
		switch normalizeBracketViewKey(match.Group) {
		case _BRACKET_VIEW_WINNERS:
			return _BRACKET_VIEW_WINNERS
		case _BRACKET_VIEW_LOSERS:
			return _BRACKET_VIEW_LOSERS
		case _BRACKET_VIEW_FINALS:
			return _BRACKET_VIEW_FINALS
		default:
			key := normalizeAssetName(match.Group)
			if key != "" {
				return key
			}
		}
	}
	name := strings.ToLower(match.Name)
	switch {
	case strings.Contains(name, "grand"):
		return _BRACKET_VIEW_FINALS
	case strings.Contains(name, "loser"):
		return _BRACKET_VIEW_LOSERS
	case strings.Contains(name, "winner"):
		return _BRACKET_VIEW_WINNERS
	case strings.Contains(name, "final"):
		return _BRACKET_VIEW_FINALS
	}
	return "bracket"
}

// bracketMatchRound resolves the visual round/column label for a template match.
func bracketMatchRound(match TemplateMatch, group string) string {
	if group == _BRACKET_VIEW_FINALS && match.Reset && strings.TrimSpace(match.Name) != "" {
		// Grand finals and reset are separate visual columns even when the template round is shared.
		return strings.TrimSpace(match.Name)
	}
	if match.Round != "" {
		return match.Round
	}
	if match.Name == "" {
		return bracketGroupName(group)
	}
	if index := strings.Index(match.Name, " - "); index > 0 {
		return strings.TrimSpace(match.Name[:index])
	}
	return match.Name
}

// bracketMatchOrder returns explicit template order or a natural fallback from the match ID.
func bracketMatchOrder(matchID string, match TemplateMatch) int {
	if match.Order > 0 {
		return match.Order
	}
	return naturalMatchOrder(matchID)
}

// roundSortOrder sorts a visual round by the first match it contains.
func roundSortOrder(matches []BracketMatchView) int {
	if len(matches) == 0 {
		return math.MaxInt
	}
	return matches[0].Order
}

// matchName returns the template name or a readable fallback.
func matchName(matchID string, match TemplateMatch) string {
	if match.Name != "" {
		return match.Name
	}
	return "Match " + matchID
}

// normalizeRoundKey creates a stable map key for a visual round label.
func normalizeRoundKey(round string) string {
	key := normalizeAssetName(round)
	if key == "" {
		return "round"
	}
	return key
}

// sortedTemplateMatchIDs returns template match IDs in deterministic bracket order.
func sortedTemplateMatchIDs(template BracketTemplate) []string {
	ids := make([]string, 0, len(template.Matches))
	for id := range template.Matches {
		ids = append(ids, id)
	}
	sort.SliceStable(ids, func(i, j int) bool {
		left := template.Matches[ids[i]]
		right := template.Matches[ids[j]]
		leftOrder := bracketMatchOrder(ids[i], left)
		rightOrder := bracketMatchOrder(ids[j], right)
		if leftOrder == rightOrder {
			return ids[i] < ids[j]
		}
		return leftOrder < rightOrder
	})
	return ids
}

// naturalMatchOrder turns A/B/C or M12 style IDs into sortable integers.
func naturalMatchOrder(id string) int {
	if id == "" {
		return math.MaxInt
	}
	if value, err := strconv.Atoi(strings.TrimLeft(id, "M")); err == nil {
		return value
	}
	// Letter IDs sort like spreadsheet columns: A, B, ..., Z, AA, AB.
	order := 0
	for _, character := range strings.ToUpper(id) {
		if character < 'A' || character > 'Z' {
			continue
		}
		order = order*26 + int(character-'A') + 1
	}
	if order == 0 {
		return math.MaxInt
	}
	return order
}

// activePlayerCount counts seeded player slots that currently have a name.
func activePlayerCount(state TournamentState) int {
	count := 0
	for seed := 1; seed <= state.Event.Size; seed++ {
		player := state.Players[strconv.Itoa(seed)]
		if strings.TrimSpace(player.Name) != "" {
			count++
		}
	}
	return count
}

// bracketSeedOptions describes every seed slot for swap/randomize admin controls.
func bracketSeedOptions(state TournamentState) []BracketSeedOption {
	options := make([]BracketSeedOption, 0, state.Event.Size)
	for seed := 1; seed <= state.Event.Size; seed++ {
		playerID := bracketSeedPlayerID(state, seed)
		player := state.Players[playerID]
		options = append(options, BracketSeedOption{
			Seed:     seed,
			PlayerID: playerID,
			Name:     strings.TrimSpace(player.Name),
			Team:     strings.TrimSpace(player.Team),
			Bye:      bracketSeedBye(state, seed),
		})
	}
	return options
}
