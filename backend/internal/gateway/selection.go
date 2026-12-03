package gateway

import (
	"math/rand/v2"
	"relay-leaf/backend/internal/database"
	"slices"
)

type candidateModel struct {
	target
	wire string
}

func selectCandidate(candidates []candidateModel, routing database.Routing) (candidateModel, bool) {
	if len(candidates) == 1 {
		return candidates[0], true
	}
	if len(candidates) == 0 || routing.Selection == "" {
		return candidateModel{}, false
	}
	groups := make(map[int64][]candidateModel)
	for _, candidate := range participatingCandidates(candidates, routing) {
		groups[candidate.upstream.ID] = append(groups[candidate.upstream.ID], candidate)
	}
	upstream := weightedGroup(groups, routing.UpstreamWeights)
	clear(groups)
	for _, candidate := range upstream {
		groups[candidate.credential.ID] = append(groups[candidate.credential.ID], candidate)
	}
	credential := weightedGroup(groups, routing.CredentialWeights)
	return credential[rand.IntN(len(credential))], true
}

func participatingCandidates(candidates []candidateModel, routing database.Routing) []candidateModel {
	if routing.Selection != "priority" || len(candidates) < 2 {
		return candidates
	}
	priority := 0
	for _, candidate := range candidates {
		priority = max(priority, routing.UpstreamPriorities[candidate.upstream.ID])
	}
	return slices.DeleteFunc(slices.Clone(candidates), func(candidate candidateModel) bool {
		return routing.UpstreamPriorities[candidate.upstream.ID] != priority
	})
}

func weightedGroup(groups map[int64][]candidateModel, weights map[int64]int) []candidateModel {
	total := int64(0)
	var chosen []candidateModel
	for id, group := range groups {
		weight := int64(max(1, weights[id]))
		total += weight
		if rand.Int64N(total) < weight {
			chosen = group
		}
	}
	return chosen
}
