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
	upstream := weightedGroup(groups, func(_ int64, group []candidateModel) int {
		return effectiveUpstreamWeight(group[0].upstream, routing)
	})
	clear(groups)
	for _, candidate := range upstream {
		groups[candidate.credential.ID] = append(groups[candidate.credential.ID], candidate)
	}
	credential := weightedGroup(groups, func(_ int64, group []candidateModel) int {
		return effectiveCredentialWeight(group[0].credential, routing)
	})
	return credential[rand.IntN(len(credential))], true
}

func effectiveUpstreamWeight(upstream database.Upstream, routing database.Routing) int {
	if weight, ok := routing.UpstreamWeights[upstream.ID]; ok {
		return max(1, weight)
	}
	return max(1, upstream.RuntimeSettings.Weight)
}

func effectiveUpstreamPriority(upstream database.Upstream, routing database.Routing) int {
	if priority, ok := routing.UpstreamPriorities[upstream.ID]; ok {
		return priority
	}
	return max(0, upstream.RuntimeSettings.Priority)
}

func effectiveCredentialWeight(credential database.ExecutionCredential, routing database.Routing) int {
	if weight, ok := routing.CredentialWeights[credential.ID]; ok {
		return max(1, weight)
	}
	return max(1, credential.Weight)
}

func effectiveCredentialPriority(credential database.ExecutionCredential, routing database.Routing) int {
	if priority, ok := routing.CredentialPriorities[credential.ID]; ok {
		return priority
	}
	return max(0, credential.Priority)
}

func participatingCandidates(candidates []candidateModel, routing database.Routing) []candidateModel {
	if routing.Selection != "priority" || len(candidates) < 2 {
		return candidates
	}
	maxUpstreamPriority := 0
	for _, candidate := range candidates {
		maxUpstreamPriority = max(maxUpstreamPriority, effectiveUpstreamPriority(candidate.upstream, routing))
	}
	maxCredPriorityByUpstream := make(map[int64]int)
	for _, candidate := range candidates {
		if effectiveUpstreamPriority(candidate.upstream, routing) != maxUpstreamPriority {
			continue
		}
		uid := candidate.upstream.ID
		credPrio := effectiveCredentialPriority(candidate.credential, routing)
		if cur, exists := maxCredPriorityByUpstream[uid]; !exists || credPrio > cur {
			maxCredPriorityByUpstream[uid] = credPrio
		}
	}
	return slices.DeleteFunc(slices.Clone(candidates), func(candidate candidateModel) bool {
		if effectiveUpstreamPriority(candidate.upstream, routing) != maxUpstreamPriority {
			return true
		}
		return effectiveCredentialPriority(candidate.credential, routing) != maxCredPriorityByUpstream[candidate.upstream.ID]
	})
}

func weightedGroup(groups map[int64][]candidateModel, weightOf func(id int64, group []candidateModel) int) []candidateModel {
	total := int64(0)
	var chosen []candidateModel
	for id, group := range groups {
		weight := int64(max(1, weightOf(id, group)))
		total += weight
		if rand.Int64N(total) < weight {
			chosen = group
		}
	}
	return chosen
}
