package database

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestNativePassthroughModeHelpers(t *testing.T) {
	if got := NativePassthroughMode("").Effective(); got != NativePassthroughDisabled {
		t.Fatalf("empty Effective() = %q, want %q", got, NativePassthroughDisabled)
	}
	if got := NativePassthroughDisabled.Effective(); got != NativePassthroughDisabled {
		t.Fatalf("disabled Effective() = %q", got)
	}
	if got := NativePassthroughCredentialModels.Effective(); got != NativePassthroughCredentialModels {
		t.Fatalf("credential_models Effective() = %q", got)
	}
	if got := NativePassthroughAny.Effective(); got != NativePassthroughAny {
		t.Fatalf("any Effective() = %q", got)
	}

	if NativePassthroughMode("").AllowsPassthrough() || NativePassthroughDisabled.AllowsPassthrough() {
		t.Fatal("empty and disabled must not allow passthrough")
	}
	if !NativePassthroughCredentialModels.AllowsPassthrough() || !NativePassthroughAny.AllowsPassthrough() {
		t.Fatal("credential_models and any must allow passthrough")
	}

	if got, err := normalizeNativePassthroughMode(""); err != nil || got != NativePassthroughDisabled {
		t.Fatalf("normalize('') = %q, %v; want %q, nil", got, err, NativePassthroughDisabled)
	}
	for _, valid := range []NativePassthroughMode{NativePassthroughDisabled, NativePassthroughCredentialModels, NativePassthroughAny} {
		if !validNativePassthroughMode(valid) {
			t.Fatalf("validNativePassthroughMode(%q) = false", valid)
		}
		if got, err := normalizeNativePassthroughMode(valid); err != nil || got != valid {
			t.Fatalf("normalize(%q) = %q, %v", valid, got, err)
		}
	}
	for _, invalid := range []NativePassthroughMode{"true", "false", "unknown", "ANY"} {
		if validNativePassthroughMode(invalid) {
			t.Fatalf("validNativePassthroughMode(%q) = true", invalid)
		}
		_, err := normalizeNativePassthroughMode(invalid)
		var fieldErr *FieldInputError
		if !errors.As(err, &fieldErr) || fieldErr.Field != "native_passthrough_mode" || !errors.Is(err, ErrInvalidRequestProfile) {
			t.Fatalf("normalize(%q) error = %v, want FieldInputError(native_passthrough_mode, ErrInvalidRequestProfile)", invalid, err)
		}
	}
}

func TestRequestProfileNativePassthroughMode(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store := openTestStore(t, ctx, Config{SQLitePath: filepath.Join(t.TempDir(), "passthrough_mode.db")}, ReadWriteCreate)
	if err := store.Initialize(ctx, "admin", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}

	// 1. Omitted ("") defaults to "disabled".
	defaultID, err := store.CreateRequestProfile(ctx, NewRequestProfile{
		TargetSelection: &NewTargetSelection{},
	})
	if err != nil {
		t.Fatalf("CreateRequestProfile default: %v", err)
	}
	gotDefault, err := store.GetRequestProfile(ctx, defaultID)
	if err != nil {
		t.Fatalf("GetRequestProfile default: %v", err)
	}
	if gotDefault.NativePassthroughMode != NativePassthroughDisabled {
		t.Fatalf("default native_passthrough_mode = %q, want %q", gotDefault.NativePassthroughMode, NativePassthroughDisabled)
	}

	// 2. Round-trip all 3 valid modes.
	for _, mode := range []NativePassthroughMode{NativePassthroughDisabled, NativePassthroughCredentialModels, NativePassthroughAny} {
		id, err := store.CreateRequestProfile(ctx, NewRequestProfile{
			TargetSelection:       &NewTargetSelection{},
			NativePassthroughMode: mode,
		})
		if err != nil {
			t.Fatalf("CreateRequestProfile(%q): %v", mode, err)
		}
		profile, err := store.GetRequestProfile(ctx, id)
		if err != nil {
			t.Fatalf("GetRequestProfile(%q): %v", mode, err)
		}
		if profile.NativePassthroughMode != mode {
			t.Fatalf("stored native_passthrough_mode = %q, want %q", profile.NativePassthroughMode, mode)
		}
	}

	// 3. Invalid mode on create returns FieldInputError wrapping ErrInvalidRequestProfile.
	if _, err := store.CreateRequestProfile(ctx, NewRequestProfile{
		TargetSelection:       &NewTargetSelection{},
		NativePassthroughMode: "bogus",
	}); err == nil {
		t.Fatal("expected error for invalid native_passthrough_mode on create")
	} else {
		var fieldErr *FieldInputError
		if !errors.As(err, &fieldErr) || fieldErr.Field != "native_passthrough_mode" || !errors.Is(err, ErrInvalidRequestProfile) {
			t.Fatalf("create invalid mode error = %v, want FieldInputError(native_passthrough_mode, ErrInvalidRequestProfile)", err)
		}
	}

	// 4. Edit with edit mark: transition disabled -> credential_models -> any -> disabled, plus stale baseline & invalid value rejections.
	profile, marks, err := store.GetRequestProfileForEdit(ctx, defaultID)
	if err != nil {
		t.Fatalf("GetRequestProfileForEdit: %v", err)
	}
	if profile.NativePassthroughMode != NativePassthroughDisabled || marks.NativePassthroughMode == "" {
		t.Fatalf("initial edit read = %q mark=%q", profile.NativePassthroughMode, marks.NativePassthroughMode)
	}
	staleMark := marks.NativePassthroughMode

	for _, nextMode := range []NativePassthroughMode{NativePassthroughCredentialModels, NativePassthroughAny, NativePassthroughDisabled} {
		if _, err := store.UpdateRequestProfile(ctx, defaultID, RequestProfileEdit{
			NativePassthroughMode: &FieldEdit[NativePassthroughMode]{Baseline: marks.NativePassthroughMode, Value: nextMode},
		}); err != nil {
			t.Fatalf("UpdateRequestProfile -> %q: %v", nextMode, err)
		}
		profile, marks, err = store.GetRequestProfileForEdit(ctx, defaultID)
		if err != nil {
			t.Fatalf("GetRequestProfileForEdit after %q: %v", nextMode, err)
		}
		if profile.NativePassthroughMode != nextMode {
			t.Fatalf("updated native_passthrough_mode = %q, want %q", profile.NativePassthroughMode, nextMode)
		}
	}

	// Switch to credential_models so staleMark (for disabled) is definitely stale.
	if _, err := store.UpdateRequestProfile(ctx, defaultID, RequestProfileEdit{
		NativePassthroughMode: &FieldEdit[NativePassthroughMode]{Baseline: marks.NativePassthroughMode, Value: NativePassthroughCredentialModels},
	}); err != nil {
		t.Fatalf("UpdateRequestProfile -> credential_models: %v", err)
	}
	if _, err := store.UpdateRequestProfile(ctx, defaultID, RequestProfileEdit{
		NativePassthroughMode: &FieldEdit[NativePassthroughMode]{Baseline: staleMark, Value: NativePassthroughAny},
	}); !errors.Is(err, ErrEditBaseline) {
		t.Fatalf("stale baseline update error = %v, want ErrEditBaseline", err)
	}

	// Re-read current mark and verify empty string and unknown string are rejected on update.
	_, marks, err = store.GetRequestProfileForEdit(ctx, defaultID)
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []NativePassthroughMode{"", "invalid"} {
		_, err := store.UpdateRequestProfile(ctx, defaultID, RequestProfileEdit{
			NativePassthroughMode: &FieldEdit[NativePassthroughMode]{Baseline: marks.NativePassthroughMode, Value: invalid},
		})
		var fieldErr *FieldInputError
		if !errors.As(err, &fieldErr) || fieldErr.Field != "native_passthrough_mode" || !errors.Is(err, ErrInvalidRequestProfile) {
			t.Fatalf("update invalid mode %q error = %v, want FieldInputError(native_passthrough_mode, ErrInvalidRequestProfile)", invalid, err)
		}
	}

	// 5. Minimal access default, explicit mode, and invalid mode rejection.
	validUpstream := UpstreamConfig{
		Connections: map[NativeInterface]UpstreamConnection{
			NativeOpenAI: {
				BaseURL:   "https://example.invalid/v1",
				Endpoints: map[NativeEndpoint]string{{Version: "v1", Operation: OperationChatCompletions}: "/chat/completions"},
			},
		},
	}
	validCred := NewMinimalAccessCredential{
		Material:       "secret-material",
		Authentication: map[NativeInterface]UpstreamAuth{NativeOpenAI: {Mode: UpstreamAuthBearer}},
	}
	minDefaultIDs, _, err := store.CreateMinimalAccess(ctx, NewMinimalAccess{
		Upstream:   validUpstream,
		Credential: validCred,
	})
	if err != nil {
		t.Fatalf("CreateMinimalAccess default: %v", err)
	}
	minDefaultProfile, err := store.GetRequestProfile(ctx, minDefaultIDs.RequestProfileID)
	if err != nil {
		t.Fatal(err)
	}
	if minDefaultProfile.NativePassthroughMode != NativePassthroughDisabled {
		t.Fatalf("minimal access default mode = %q, want %q", minDefaultProfile.NativePassthroughMode, NativePassthroughDisabled)
	}

	minCredIDs, _, err := store.CreateMinimalAccess(ctx, NewMinimalAccess{
		Upstream:              validUpstream,
		Credential:            validCred,
		NativePassthroughMode: NativePassthroughCredentialModels,
	})
	if err != nil {
		t.Fatalf("CreateMinimalAccess credential_models: %v", err)
	}
	minCredProfile, err := store.GetRequestProfile(ctx, minCredIDs.RequestProfileID)
	if err != nil {
		t.Fatal(err)
	}
	if minCredProfile.NativePassthroughMode != NativePassthroughCredentialModels {
		t.Fatalf("minimal access mode = %q, want %q", minCredProfile.NativePassthroughMode, NativePassthroughCredentialModels)
	}

	if _, _, err := store.CreateMinimalAccess(ctx, NewMinimalAccess{
		Upstream:              validUpstream,
		Credential:            validCred,
		NativePassthroughMode: "nope",
	}); err == nil {
		t.Fatal("expected error for invalid native_passthrough_mode on CreateMinimalAccess")
	} else {
		var fieldErr *FieldInputError
		if !errors.As(err, &fieldErr) || fieldErr.Field != "native_passthrough_mode" || !errors.Is(err, ErrInvalidRequestProfile) {
			t.Fatalf("CreateMinimalAccess invalid mode error = %v, want FieldInputError(native_passthrough_mode, ErrInvalidRequestProfile)", err)
		}
	}

	// 6. Corrupted value in database is rejected by GetRequestProfile with ErrUnverifiedDatabase.
	execTestSQL(t, ctx, store, "UPDATE relay_request_profiles SET native_passthrough_mode = 'corrupt' WHERE id = "+strconv.FormatInt(defaultID, 10))
	if _, err := store.GetRequestProfile(ctx, defaultID); !errors.Is(err, ErrUnverifiedDatabase) {
		t.Fatalf("read corrupt native_passthrough_mode error = %v, want ErrUnverifiedDatabase", err)
	}
}
