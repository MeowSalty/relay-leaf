package gateway

import (
	"crypto/sha256"
	"math"
	"relay-leaf/backend/internal/database"
	"testing"
	"time"
)

func makeCandidate(upstreamID int64, uWeight, uPrio int, credID int64, cWeight, cPrio int, wire string) candidateModel {
	return candidateModel{
		target: target{
			upstream: database.Upstream{
				ID: upstreamID,
				UpstreamConfig: database.UpstreamConfig{
					RuntimeSettings: database.UpstreamRuntime{
						Weight:   uWeight,
						Priority: uPrio,
					},
				},
			},
			credential: database.ExecutionCredential{
				UpstreamCredential: database.UpstreamCredential{
					ID:         credID,
					UpstreamID: upstreamID,
					Weight:     cWeight,
					Priority:   cPrio,
				},
			},
		},
		wire: wire,
	}
}

func TestSelectionDefaultWeightsAndOverrides(t *testing.T) {
	const samples = 4000

	t.Run("inherit upstream default weights", func(t *testing.T) {
		candidates := []candidateModel{
			makeCandidate(1, 3, 0, 10, 1, 0, "m"),
			makeCandidate(2, 1, 0, 20, 1, 0, "m"),
		}
		routing := database.Routing{Selection: "weighted"}
		counts := map[int64]int{}
		for range samples {
			chosen, ok := selectCandidate(candidates, routing)
			if !ok {
				t.Fatal("expected candidate selection to succeed")
			}
			counts[chosen.upstream.ID]++
		}
		ratio := float64(counts[1]) / float64(samples)
		if math.Abs(ratio-0.75) > 0.05 {
			t.Fatalf("upstream 1 share = %.3f (counts=%v), want ~0.75", ratio, counts)
		}
	})

	t.Run("inherit credential default weights", func(t *testing.T) {
		candidates := []candidateModel{
			makeCandidate(1, 1, 0, 11, 4, 0, "m"),
			makeCandidate(1, 1, 0, 12, 1, 0, "m"),
		}
		routing := database.Routing{Selection: "weighted"}
		counts := map[int64]int{}
		for range samples {
			chosen, ok := selectCandidate(candidates, routing)
			if !ok {
				t.Fatal("expected candidate selection to succeed")
			}
			counts[chosen.credential.ID]++
		}
		ratio := float64(counts[11]) / float64(samples)
		if math.Abs(ratio-0.80) > 0.05 {
			t.Fatalf("credential 11 share = %.3f (counts=%v), want ~0.80", ratio, counts)
		}
	})

	t.Run("profile override supersedes default weights", func(t *testing.T) {
		candidates := []candidateModel{
			makeCandidate(1, 3, 0, 10, 1, 0, "m"),
			makeCandidate(2, 1, 0, 20, 1, 0, "m"),
		}
		routing := database.Routing{
			Selection:       "weighted",
			UpstreamWeights: map[int64]int{1: 1, 2: 9},
		}
		counts := map[int64]int{}
		for range samples {
			chosen, ok := selectCandidate(candidates, routing)
			if !ok {
				t.Fatal("expected candidate selection to succeed")
			}
			counts[chosen.upstream.ID]++
		}
		ratio := float64(counts[2]) / float64(samples)
		if math.Abs(ratio-0.90) > 0.05 {
			t.Fatalf("upstream 2 override share = %.3f (counts=%v), want ~0.90", ratio, counts)
		}
	})

	t.Run("weighted ignores both upstream and credential priorities", func(t *testing.T) {
		candidates := []candidateModel{
			makeCandidate(1, 1, 10, 11, 1, 20, "m"),
			makeCandidate(1, 1, 10, 12, 1, 0, "m"),
			makeCandidate(2, 1, 0, 21, 1, 0, "m"),
		}
		routing := database.Routing{Selection: "weighted"}
		counts := map[int64]int{}
		for range samples {
			chosen, ok := selectCandidate(candidates, routing)
			if !ok {
				t.Fatal("expected candidate selection to succeed")
			}
			counts[chosen.credential.ID]++
		}
		if counts[11] == 0 || counts[12] == 0 || counts[21] == 0 {
			t.Fatalf("expected all candidates to be selected under weighted mode, got counts=%v", counts)
		}
		// Upstream 1 and 2 have equal weight (50/50); within upstream 1, cred 11 and 12 are 50/50 -> 25/25/50.
		if math.Abs(float64(counts[21])/float64(samples)-0.50) > 0.05 {
			t.Fatalf("upstream 2 share = %.3f, want ~0.50", float64(counts[21])/float64(samples))
		}
	})

	t.Run("empty selection rejects multi-candidate even with defaults", func(t *testing.T) {
		candidates := []candidateModel{
			makeCandidate(1, 5, 10, 10, 5, 10, "m"),
			makeCandidate(2, 1, 0, 20, 1, 0, "m"),
		}
		if _, ok := selectCandidate(candidates, database.Routing{}); ok {
			t.Fatal("expected selection without routing.selection to fail for multiple candidates")
		}
	})
}

func TestSelectionTwoTierPrioritiesAndOverrides(t *testing.T) {
	t.Run("inherit upstream default priority", func(t *testing.T) {
		a := makeCandidate(1, 1, 10, 10, 1, 0, "m")
		b := makeCandidate(2, 1, 0, 20, 1, 0, "m")
		routing := database.Routing{Selection: "priority"}
		for range 50 {
			chosen, ok := selectCandidate([]candidateModel{a, b}, routing)
			if !ok || chosen.upstream.ID != 1 {
				t.Fatalf("expected upstream 1, got %+v (ok=%v)", chosen, ok)
			}
		}
		// When A is unavailable, fallback to B.
		chosen, ok := selectCandidate([]candidateModel{b}, routing)
		if !ok || chosen.upstream.ID != 2 {
			t.Fatalf("expected fallback upstream 2, got %+v (ok=%v)", chosen, ok)
		}
	})

	t.Run("explicit zero priority override demotes default high priority", func(t *testing.T) {
		a := makeCandidate(1, 1, 10, 10, 1, 0, "m")
		b := makeCandidate(2, 1, 0, 20, 1, 0, "m")
		routing := database.Routing{
			Selection:          "priority",
			UpstreamPriorities: map[int64]int{1: 0, 2: 10},
		}
		for range 50 {
			chosen, ok := selectCandidate([]candidateModel{a, b}, routing)
			if !ok || chosen.upstream.ID != 2 {
				t.Fatalf("expected upstream 2 after overriding upstream 1 to 0, got %+v", chosen)
			}
		}

		// Also verify demoting upstream 1 to 0 when upstream 2 is default 0 makes them tie (both participate).
		routingTie := database.Routing{
			Selection:          "priority",
			UpstreamPriorities: map[int64]int{1: 0},
		}
		participating := participatingCandidates([]candidateModel{a, b}, routingTie)
		if len(participating) != 2 {
			t.Fatalf("expected both upstreams to participate when upstream 1 is overridden to 0, got %d", len(participating))
		}
	})

	t.Run("credential default priority and override within single upstream", func(t *testing.T) {
		k1 := makeCandidate(1, 1, 0, 11, 1, 10, "m")
		k2 := makeCandidate(1, 1, 0, 12, 1, 0, "m")
		routing := database.Routing{Selection: "priority"}
		for range 50 {
			chosen, ok := selectCandidate([]candidateModel{k1, k2}, routing)
			if !ok || chosen.credential.ID != 11 {
				t.Fatalf("expected credential 11, got %+v", chosen)
			}
		}
		// Override k1 to 0 and k2 to 5 -> k2 wins.
		overrideRouting := database.Routing{
			Selection:            "priority",
			CredentialPriorities: map[int64]int{11: 0, 12: 5},
		}
		for range 50 {
			chosen, ok := selectCandidate([]candidateModel{k1, k2}, overrideRouting)
			if !ok || chosen.credential.ID != 12 {
				t.Fatalf("expected credential 12 after override, got %+v", chosen)
			}
		}
	})

	t.Run("platform-first invariant: credential priority does not cross upstream boundary", func(t *testing.T) {
		aLowCred := makeCandidate(1, 1, 10, 11, 1, 0, "m")
		bHighCred := makeCandidate(2, 1, 0, 21, 1, 100, "m")
		routing := database.Routing{Selection: "priority"}
		for range 50 {
			chosen, ok := selectCandidate([]candidateModel{aLowCred, bHighCred}, routing)
			if !ok || chosen.upstream.ID != 1 || chosen.credential.ID != 11 {
				t.Fatalf("expected upstream 1 / cred 11 (platform-first), got upstream=%d cred=%d", chosen.upstream.ID, chosen.credential.ID)
			}
		}
	})
}

func TestSoftAffinityReclaimsHigherPriorityCredential(t *testing.T) {
	// Under soft_affinity + selection="priority", session sticks to K2 while K1 is unavailable;
	// once K1 recovers, participatingCandidates excludes K2 so selectWithAffinity switches back to K1.
	rt := &Runtime{
		affinity: make(map[[sha256.Size]byte]affinityRecord),
	}
	k1 := makeCandidate(1, 1, 0, 11, 1, 10, "m")
	k2 := makeCandidate(1, 1, 0, 12, 1, 0, "m")
	routing := database.Routing{Selection: "priority", SoftAffinity: true}

	key := sha256.Sum256([]byte("session-priority-reclaim"))
	guard := affinityGuard{key: key, active: true, unlock: func() {}}

	// K1 unavailable -> only K2 available -> select K2 and remember affinity.
	chosen, ok := rt.selectWithAffinity(guard, []candidateModel{k2}, routing, database.NativeOpenAI)
	if !ok || chosen.credential.ID != 12 {
		t.Fatalf("expected K2 while K1 unavailable, got %+v", chosen)
	}
	rt.rememberAffinity(guard, chosen)
	if rec, exists := rt.affinity[key]; !exists || rec.credential != 12 || !time.Now().Before(rec.expires) {
		t.Fatalf("expected affinity record for K2, got %+v (exists=%v)", rec, exists)
	}

	// K1 recovers -> both K1 and K2 available -> must switch back to K1.
	chosen, ok = rt.selectWithAffinity(guard, []candidateModel{k1, k2}, routing, database.NativeOpenAI)
	if !ok || chosen.credential.ID != 11 {
		t.Fatalf("expected affinity to reclaim higher-priority K1, got upstream=%d cred=%d", chosen.upstream.ID, chosen.credential.ID)
	}
}
