package database

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretHintAndFingerprint(t *testing.T) {
	cases := []struct {
		name     string
		material string
		wantHint string
	}{
		{name: "empty", material: "", wantHint: ""},
		{name: "short 1", material: "a", wantHint: ""},
		{name: "short 11 ascii", material: "12345678901", wantHint: ""},
		{name: "short 11 multibyte runes (33 bytes)", material: "甲乙丙丁戊己庚辛壬癸子", wantHint: ""},
		{name: "len 12 boundary", material: "abcdefghijkl", wantHint: "ab...kl"},
		{name: "len 15", material: "upstream-secret", wantHint: "up...et"},
		{name: "len 19 boundary", material: "1234567890123456789", wantHint: "12...89"},
		{name: "len 12 multibyte runes", material: "甲乙丙丁戊己庚辛壬癸子丑", wantHint: "甲乙...子丑"},
		{name: "len 20 boundary", material: "12345678901234567890", wantHint: "1234...7890"},
		{name: "len 24", material: "sk-proj-1234567890abcdef", wantHint: "sk-p...cdef"},
		{name: "len 27 boundary", material: "abcdefghijklmnopqrstuvwxyz1", wantHint: "abcd...xyz1"},
		{name: "len 20 multibyte runes", material: "零一二三四五六七八九甲乙丙丁戊己庚辛壬癸", wantHint: "零一二三...庚辛壬癸"},
		{name: "len 28 boundary", material: "abcdefghijklmnopqrstuvwxyz12", wantHint: "abcdef...yz12"},
		{name: "len 43 base64url key", material: "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_abcde", wantHint: "ABCDEF...bcde"},
		{name: "len 51 openai key", material: "sk-proj-1234567890abcdefghijklmnopqrstuvwxyz1234567", wantHint: "sk-pro...4567"},
		{name: "len 28 multibyte runes", material: "零一二三四五六七八九甲乙丙丁戊己庚辛壬癸子丑寅卯辰巳午未", wantHint: "零一二三四五...辰巳午未"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SecretHint(tc.material); got != tc.wantHint {
				t.Fatalf("SecretHint(%q) = %q, want %q", tc.material, got, tc.wantHint)
			}
			sum := sha256.Sum256([]byte(tc.material))
			wantFP := "sha256:" + hex.EncodeToString(sum[:8])
			gotFP := SecretFingerprint(tc.material)
			if gotFP != wantFP {
				t.Fatalf("SecretFingerprint(%q) = %q, want %q", tc.material, gotFP, wantFP)
			}
			if SecretFingerprint(tc.material) != gotFP {
				t.Fatalf("SecretFingerprint is not deterministic for %q", tc.material)
			}
		})
	}
}

func TestCredentialAndGatewayKeyMaskedIdentifiers(t *testing.T) {
	ctx := t.Context()
	store := openTestStore(t, ctx, Config{SQLitePath: filepath.Join(t.TempDir(), "hints.db")}, ReadWriteCreate)
	if err := store.Initialize(ctx, "admin", []byte("fixture-password")); err != nil {
		t.Fatal(err)
	}
	upID, err := store.CreateUpstream(ctx, UpstreamConfig{
		Connections: map[NativeInterface]UpstreamConnection{
			NativeOpenAI: {BaseURL: "https://api.example.com"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	shortMat := "short-key"
	longMat := "sk-proj-very-secret-upstream-token-9876"
	shortCredID, err := store.CreateUpstreamCredential(ctx, NewUpstreamCredential{
		UpstreamID: upID,
		Material:   shortMat,
	})
	if err != nil {
		t.Fatal(err)
	}
	longCredID, err := store.CreateUpstreamCredential(ctx, NewUpstreamCredential{
		UpstreamID: upID,
		Material:   longMat,
	})
	if err != nil {
		t.Fatal(err)
	}

	shortView, err := store.GetUpstreamCredentialView(ctx, shortCredID)
	if err != nil {
		t.Fatal(err)
	}
	if shortView.MaterialHint != "" || shortView.MaterialFingerprint != SecretFingerprint(shortMat) {
		t.Fatalf("shortView identifiers = hint:%q fp:%q", shortView.MaterialHint, shortView.MaterialFingerprint)
	}
	shortJSON, err := json.Marshal(shortView)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(shortJSON), shortMat) || strings.Contains(string(shortJSON), `"material_hint"`) {
		t.Fatalf("shortView JSON leaked material or emitted empty hint: %s", shortJSON)
	}

	longView, marks, err := store.GetUpstreamCredentialViewForEdit(ctx, longCredID)
	if err != nil {
		t.Fatal(err)
	}
	if longView.MaterialHint != SecretHint(longMat) || longView.MaterialFingerprint != SecretFingerprint(longMat) {
		t.Fatalf("longView identifiers = hint:%q fp:%q", longView.MaterialHint, longView.MaterialFingerprint)
	}
	longJSON, err := json.Marshal(longView)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(longJSON), longMat) {
		t.Fatalf("longView JSON leaked plaintext material: %s", longJSON)
	}

	views, err := store.UpstreamCredentialViews(ctx, upID)
	if err != nil || len(views) != 2 {
		t.Fatalf("UpstreamCredentialViews = %d, %v", len(views), err)
	}
	if views[0].MaterialHint != "" || views[0].MaterialFingerprint != SecretFingerprint(shortMat) ||
		views[1].MaterialHint != SecretHint(longMat) || views[1].MaterialFingerprint != SecretFingerprint(longMat) {
		t.Fatalf("UpstreamCredentialViews identifiers mismatch: %+v", views)
	}

	// Rotate credential material and confirm hint/fingerprint update immediately.
	rotatedMat := "sk-rotated-credential-0123456789"
	if err := store.UpdateUpstreamCredential(ctx, longCredID, UpstreamCredentialEdit{
		Material: &FieldEdit[string]{Baseline: marks.Material, Value: rotatedMat},
	}); err != nil {
		t.Fatal(err)
	}
	rotatedView, err := store.GetUpstreamCredentialView(ctx, longCredID)
	if err != nil {
		t.Fatal(err)
	}
	if rotatedView.MaterialHint != SecretHint(rotatedMat) || rotatedView.MaterialFingerprint != SecretFingerprint(rotatedMat) {
		t.Fatalf("rotatedView identifiers = hint:%q fp:%q", rotatedView.MaterialHint, rotatedView.MaterialFingerprint)
	}

	// Gateway key material hint.
	profileID, err := store.CreateRequestProfile(ctx, NewRequestProfile{TargetSelection: &NewTargetSelection{}})
	if err != nil {
		t.Fatal(err)
	}
	keyID, keyMat, err := store.CreateGatewayKey(ctx, NewGatewayKey{RequestProfileID: profileID})
	if err != nil {
		t.Fatal(err)
	}
	key, err := store.GetGatewayKey(ctx, keyID)
	if err != nil {
		t.Fatal(err)
	}
	if key.MaterialHint != SecretHint(keyMat) {
		t.Fatalf("GatewayKey.MaterialHint = %q, want %q", key.MaterialHint, SecretHint(keyMat))
	}
	keyForEdit, _, err := store.GetGatewayKeyForEdit(ctx, keyID)
	if err != nil {
		t.Fatal(err)
	}
	if keyForEdit.MaterialHint != SecretHint(keyMat) {
		t.Fatalf("GatewayKeyForEdit.MaterialHint = %q, want %q", keyForEdit.MaterialHint, SecretHint(keyMat))
	}
	keyJSON, err := json.Marshal(key)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(keyJSON), keyMat) {
		t.Fatalf("GatewayKey JSON leaked plaintext material: %s", keyJSON)
	}
}
