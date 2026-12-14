package database

import (
	"context"
	"errors"
	"fmt"

	"relay-leaf/backend/internal/database/ent/gatewaykey"
	"relay-leaf/backend/internal/database/ent/predicate"
	"relay-leaf/backend/internal/database/ent/requestprofile"
	"relay-leaf/backend/internal/database/ent/requestprofilecondition"
	"relay-leaf/backend/internal/database/ent/requestprofileconditionobject"
	"relay-leaf/backend/internal/database/ent/requestprofilepolicybinding"
	"relay-leaf/backend/internal/database/ent/upstream"
	"relay-leaf/backend/internal/database/ent/upstreamconnection"
	"relay-leaf/backend/internal/database/ent/upstreamcredential"
	"relay-leaf/backend/internal/database/ent/upstreamcredentialauth"
	"relay-leaf/backend/internal/database/ent/upstreamcredentialpolicybinding"
	"relay-leaf/backend/internal/database/ent/upstreamendpoint"
	"relay-leaf/backend/internal/database/ent/upstreampolicybinding"
)

var ErrRequestProfileInUse = errors.New("request profile is referenced by gateway keys")

type RequestProfileInUseError struct {
	GatewayKeyIDs []int64
}

func (e *RequestProfileInUseError) Error() string {
	return fmt.Sprintf("%s: %v", ErrRequestProfileInUse, e.GatewayKeyIDs)
}

func (e *RequestProfileInUseError) Unwrap() error {
	return ErrRequestProfileInUse
}

// DeleteRequestProfile removes a profile and its owned declaration if no key
// references it. An in-use error contains the current referencing key IDs.
func (s *Store) DeleteRequestProfile(ctx context.Context, id int64) error {
	tables := []string{requestprofile.Table, requestprofilecondition.Table, requestprofileconditionobject.Table, requestprofilepolicybinding.Table, gatewaykey.Table}
	return s.maintainConfig(ctx, "commit request profile deletion", tables, func(tx transaction) error {
		exists, err := tx.RequestProfile.Query().Where(requestprofile.IDEQ(id)).Exist(ctx)
		if err != nil {
			return dbError("check request profile identity", err)
		}
		if !exists {
			return ErrRequestProfileNotFound
		}
		keys, err := tx.GatewayKey.Query().Where(gatewaykey.RequestProfileIDEQ(id)).Order(gatewaykey.ByID()).IDs(ctx)
		if err != nil {
			return dbError("check referencing gateway keys", err)
		}
		if len(keys) > 0 {
			return &RequestProfileInUseError{GatewayKeyIDs: keys}
		}
		if _, err := tx.RequestProfilePolicyBinding.Delete().Where(requestprofilepolicybinding.RequestProfileIDEQ(id)).Exec(ctx); err != nil {
			return dbError("delete request profile policy bindings", err)
		}
		if _, err := tx.RequestProfileConditionObject.Delete().Where(requestprofileconditionobject.HasConditionWith(
			requestprofilecondition.RequestProfileIDEQ(id))).Exec(ctx); err != nil {
			return dbError("delete request profile condition members", err)
		}
		if _, err := tx.RequestProfileCondition.Delete().Where(requestprofilecondition.RequestProfileIDEQ(id)).Exec(ctx); err != nil {
			return dbError("delete request profile conditions", err)
		}
		if err := tx.RequestProfile.DeleteOneID(id).Exec(ctx); err != nil {
			return dbError("delete request profile", err)
		}
		return nil
	})
}

// DeleteUpstreamCredential saves deletion and explicit member cleanup together.
// The caller coordinates the separate current request-permission boundary.
func (s *Store) DeleteUpstreamCredential(ctx context.Context, id int64) error {
	return s.DeleteCredentialRestricted(ctx, id, nil)
}

func (s *Store) DeleteCredentialRestricted(ctx context.Context, id int64, guard func()) error {
	tables := []string{upstreamcredential.Table, upstreamcredentialauth.Table, upstreamcredentialpolicybinding.Table, requestprofileconditionobject.Table}
	return s.maintainConfig(ctx, "commit upstream credential deletion", tables, func(tx transaction) error {
		exists, err := tx.UpstreamCredential.Query().Where(upstreamcredential.IDEQ(id)).Exist(ctx)
		if err != nil {
			return dbError("check credential identity", err)
		}
		if !exists {
			return ErrUpstreamCredentialNotFound
		}
		if guard != nil {
			guard()
		}
		return deleteCredentials(ctx, tx, upstreamcredential.IDEQ(id))
	})
}

// DeleteUpstream saves deletion of the upstream, its current credentials, and
// explicit references to those identities. Current request permission is a
// separate boundary coordinated by the caller.
func (s *Store) DeleteUpstream(ctx context.Context, id int64) error {
	return s.DeleteUpstreamRestricted(ctx, id, nil)
}

func (s *Store) DeleteUpstreamRestricted(ctx context.Context, id int64, guard func()) error {
	tables := []string{upstream.Table, upstreamconnection.Table, upstreamendpoint.Table, upstreampolicybinding.Table,
		upstreamcredential.Table, upstreamcredentialauth.Table, upstreamcredentialpolicybinding.Table, requestprofileconditionobject.Table}
	return s.maintainConfig(ctx, "commit upstream deletion", tables, func(tx transaction) error {
		exists, err := tx.Upstream.Query().Where(upstream.IDEQ(id)).Exist(ctx)
		if err != nil {
			return dbError("check upstream identity", err)
		}
		if !exists {
			return ErrUpstreamNotFound
		}
		if guard != nil {
			guard()
		}
		if err := deleteCredentials(ctx, tx, upstreamcredential.UpstreamIDEQ(id)); err != nil {
			return err
		}
		if _, err := tx.RequestProfileConditionObject.Delete().Where(requestprofileconditionobject.UpstreamIDEQ(id)).Exec(ctx); err != nil {
			return dbError("clear explicit upstream references", err)
		}
		if _, err := tx.UpstreamPolicyBinding.Delete().Where(upstreampolicybinding.UpstreamIDEQ(id)).Exec(ctx); err != nil {
			return dbError("delete upstream policy bindings", err)
		}
		if _, err := tx.UpstreamEndpoint.Delete().Where(upstreamendpoint.HasConnectionWith(upstreamconnection.UpstreamIDEQ(id))).Exec(ctx); err != nil {
			return dbError("delete upstream endpoints", err)
		}
		if _, err := tx.UpstreamConnection.Delete().Where(upstreamconnection.UpstreamIDEQ(id)).Exec(ctx); err != nil {
			return dbError("delete upstream connections", err)
		}
		if err := tx.Upstream.DeleteOneID(id).Exec(ctx); err != nil {
			return dbError("delete upstream", err)
		}
		return nil
	})
}

func deleteCredentials(ctx context.Context, tx transaction, selected predicate.UpstreamCredential) error {
	if _, err := tx.UpstreamCredentialPolicyBinding.Delete().Where(upstreamcredentialpolicybinding.HasUpstreamCredentialWith(selected)).Exec(ctx); err != nil {
		return dbError("delete upstream credential policy bindings", err)
	}
	if _, err := tx.RequestProfileConditionObject.Delete().Where(requestprofileconditionobject.HasCredentialWith(selected)).Exec(ctx); err != nil {
		return dbError("clear explicit credential references", err)
	}
	if _, err := tx.UpstreamCredentialAuth.Delete().Where(upstreamcredentialauth.HasCredentialWith(selected)).Exec(ctx); err != nil {
		return dbError("delete upstream credential authentication", err)
	}
	if _, err := tx.UpstreamCredential.Delete().Where(selected).Exec(ctx); err != nil {
		return dbError("delete upstream credentials", err)
	}
	return nil
}
