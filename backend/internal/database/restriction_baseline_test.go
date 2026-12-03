package database

import "testing"

func TestRestrictionContentBaseline(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		up, err := store.CreateUpstream(ctx, UpstreamConfig{})
		requireMaintenanceError(t, err, nil)
		profile, err := store.CreateRequestProfile(ctx, NewRequestProfile{TargetSelection: &NewTargetSelection{Upstream: NewTargetRange{AllowMode: TargetAllowAll}, Credential: NewTargetRange{AllowMode: TargetAllowAll}}})
		requireMaintenanceError(t, err, nil)
		for _, kind := range []RestrictionKind{RestrictUpstream, RestrictCredential, RestrictKey} {
			t.Run(string(kind), func(t *testing.T) {
				create := func() int64 {
					var id int64
					var err error
					switch kind {
					case RestrictUpstream:
						id, err = store.CreateUpstream(ctx, UpstreamConfig{})
					case RestrictCredential:
						id, err = store.CreateUpstreamCredential(ctx, NewUpstreamCredential{UpstreamID: up, Material: "fixture"})
					case RestrictKey:
						id, _, err = store.CreateGatewayKey(ctx, NewGatewayKey{RequestProfileID: profile})
					}
					requireMaintenanceError(t, err, nil)
					return id
				}
				mark := func(id int64) EditMark {
					var result EditMark
					var err error
					switch kind {
					case RestrictUpstream:
						_, marks, e := store.GetUpstreamForEdit(ctx, id)
						result, err = marks.Enabled, e
					case RestrictCredential:
						_, marks, e := store.GetUpstreamCredentialForEdit(ctx, id)
						result, err = marks.Enabled, e
					case RestrictKey:
						_, marks, e := store.GetGatewayKeyForEdit(ctx, id)
						result, err = marks.Enabled, e
					}
					requireMaintenanceError(t, err, nil)
					if result == "" {
						t.Fatal("missing enabled mark")
					}
					return result
				}
				id, peer := create(), create()
				baseline := mark(id)
				target := Restriction{Kind: kind, ID: id, Baseline: baseline}
				requireMaintenanceError(t, store.SetRestriction(ctx, Restriction{Kind: kind, ID: peer, Baseline: baseline}, false, nil), ErrEditBaseline)
				requireMaintenanceError(t, store.SetRestriction(ctx, target, false, nil), nil)
				guarded := false
				requireMaintenanceError(t, store.SetRestriction(ctx, target, true, func() { guarded = true }), ErrEditBaseline)
				if guarded {
					t.Fatal("stale state installed runtime guard")
				}
				requireMaintenanceError(t, store.SetRestriction(ctx, Restriction{Kind: kind, ID: id, Baseline: mark(id)}, true, nil), nil)
				if mark(id) != baseline {
					t.Fatal("restored content changed baseline")
				}
				requireMaintenanceError(t, store.SetRestriction(ctx, target, false, nil), nil)
			})
		}
	})
}
