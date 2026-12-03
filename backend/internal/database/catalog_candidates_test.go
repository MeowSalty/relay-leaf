package database

import "testing"

func TestCatalogCandidatesExactRanges(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		up, err := store.CreateUpstream(ctx, UpstreamConfig{})
		requireMaintenanceError(t, err, nil)
		cred, err := store.CreateUpstreamCredential(ctx, NewUpstreamCredential{UpstreamID: up, Material: "fixture", ModelAccess: map[NativeInterface]ModelAccess{
			NativeMessages:  {Mode: ModelAccessRange, Source: "manual", Models: []string{"Vendor/M"}},
			NativeResponses: {Mode: ModelAccessRange, Source: "follow", Allow: []string{"m"}, Deny: []string{"Vendor/M"}},
		}})
		requireMaintenanceError(t, err, nil)
		rows, err := store.CatalogCandidates(ctx, []string{"Vendor/M", "vendor/m", "m"})
		requireMaintenanceError(t, err, nil)
		if len(rows) != 3 || len(rows[0].Matches) != 1 || rows[0].Matches[0].CredentialID != cred || rows[0].Matches[0].Native != NativeMessages || len(rows[1].Matches) != 0 || len(rows[2].Matches) != 1 || rows[2].Matches[0].Native != NativeResponses {
			t.Fatalf("unexpected exact matches: %+v", rows)
		}
	})
}
