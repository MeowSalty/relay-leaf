package database

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func strPtr(v string) *string { return &v }

func TestOutboundProxyCRUDAndValidation(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)

		// Valid URLs across schemes, optional ports, IPv4, IPv6, and port bounds.
		validURLs := []string{
			"http://proxy.internal:8080",
			"http://proxy.internal",
			"https://proxy.internal:8443",
			"https://proxy.internal",
			"socks5://127.0.0.1:1080",
			"socks5://127.0.0.1",
			"http://[::1]:8080",
			"https://[2001:db8::1]",
			"socks5://[::1]:1080",
			"socks5://[::1]",
			"http://127.0.0.1:1",
			"http://127.0.0.1:65535",
		}
		var createdIDs []int64
		for i, rawURL := range validURLs {
			name := fmt.Sprintf("Proxy %d", i+1)
			id, err := store.CreateOutboundProxy(ctx, OutboundProxyInput{
				DisplayName: &name,
				URL:         rawURL,
			})
			if err != nil {
				t.Fatalf("CreateOutboundProxy(%q) unexpected error: %v", rawURL, err)
			}
			createdIDs = append(createdIDs, id)
		}
		list, err := store.ListOutboundProxies(ctx)
		if err != nil {
			t.Fatalf("ListOutboundProxies: %v", err)
		}
		if len(list) != len(validURLs) {
			t.Fatalf("ListOutboundProxies len = %d, want %d", len(list), len(validURLs))
		}
		for i, item := range list {
			if item.ID != createdIDs[i] || item.URL != validURLs[i] || item.PasswordSet || item.UpstreamCount != 0 {
				t.Fatalf("summary[%d] = %+v, want id=%d url=%q", i, item, createdIDs[i], validURLs[i])
			}
		}

		// Invalid URLs must all fail with field="url" and ErrInvalidOutboundProxy.
		invalidURLs := []string{
			"",
			"proxy.internal:8080",
			"HTTP://proxy.internal:8080",
			"HTTPS://proxy.internal:8443",
			"SOCKS5://proxy.internal:1080",
			"socks5h://proxy.internal:1080",
			"socks4://proxy.internal:1080",
			"ftp://proxy.internal:21",
			"http://user:pass@proxy.internal:8080",
			"http://user@proxy.internal:8080",
			"http://@proxy.internal:8080",
			"http://proxy.internal:8080/",
			"http://proxy.internal:8080/path",
			"http://proxy.internal:8080?a=1",
			"http://proxy.internal:8080?",
			"http://proxy.internal:8080#frag",
			"http://proxy.internal:0",
			"http://proxy.internal:65536",
			"http://proxy.internal:08080",
			"http://proxy.internal:+80",
			"http://proxy.internal:-1",
			"http://proxy.internal:abc",
			"http://proxy.internal:",
			"http://[::1]:",
			"http://:8080",
			"http://",
			"http://[]:8080",
			"http://proxy.internal:8080 ",
			"http://proxy.internal\n",
			"http://proxy.internal%2fpath",
		}
		for _, rawURL := range invalidURLs {
			_, err := store.CreateOutboundProxy(ctx, OutboundProxyInput{URL: rawURL})
			var fieldErr *FieldInputError
			if !errors.As(err, &fieldErr) || !errors.Is(err, ErrInvalidOutboundProxy) || fieldErr.Field != "url" {
				t.Fatalf("CreateOutboundProxy(%q) = %v, want FieldInputError(url, ErrInvalidOutboundProxy)", rawURL, err)
			}
		}

		// DisplayName, Username, and Password validation rules.
		invalidCases := []struct {
			name  string
			input OutboundProxyInput
			field string
		}{
			{"display_name NUL", OutboundProxyInput{DisplayName: strPtr("bad\x00name"), URL: "http://proxy.local:8080"}, "display_name"},
			{"display_name invalid utf8", OutboundProxyInput{DisplayName: strPtr("\xff"), URL: "http://proxy.local:8080"}, "display_name"},
			{"empty username", OutboundProxyInput{URL: "http://proxy.local:8080", Username: strPtr("")}, "username"},
			{"empty password", OutboundProxyInput{URL: "http://proxy.local:8080", Password: strPtr("")}, "password"},
			{"username control char", OutboundProxyInput{URL: "http://proxy.local:8080", Username: strPtr("u\r\n")}, "username"},
			{"username NUL", OutboundProxyInput{URL: "http://proxy.local:8080", Username: strPtr("u\x00")}, "username"},
			{"username invalid utf8", OutboundProxyInput{URL: "http://proxy.local:8080", Username: strPtr("\xff")}, "username"},
			{"password control char", OutboundProxyInput{URL: "http://proxy.local:8080", Password: strPtr("p\n")}, "password"},
			{"password NUL", OutboundProxyInput{URL: "http://proxy.local:8080", Password: strPtr("p\x00")}, "password"},
			{"password invalid utf8", OutboundProxyInput{URL: "http://proxy.local:8080", Password: strPtr("\xff")}, "password"},
			{"http username colon", OutboundProxyInput{URL: "http://proxy.local:8080", Username: strPtr("a:b")}, "username"},
			{"https username colon", OutboundProxyInput{URL: "https://proxy.local:8443", Username: strPtr("a:b")}, "username"},
			{"http username >1024", OutboundProxyInput{URL: "http://proxy.local:8080", Username: strPtr(strings.Repeat("u", 1025))}, "username"},
			{"http password >1024", OutboundProxyInput{URL: "http://proxy.local:8080", Password: strPtr(strings.Repeat("p", 1025))}, "password"},
			{"socks5 username >255", OutboundProxyInput{URL: "socks5://proxy.local:1080", Username: strPtr(strings.Repeat("u", 256))}, "username"},
			{"socks5 password >255", OutboundProxyInput{URL: "socks5://proxy.local:1080", Username: strPtr("alice"), Password: strPtr(strings.Repeat("p", 256))}, "password"},
			{"socks5 password without username", OutboundProxyInput{URL: "socks5://proxy.local:1080", Password: strPtr("secret")}, "username"},
		}
		for _, tc := range invalidCases {
			_, err := store.CreateOutboundProxy(ctx, tc.input)
			var fieldErr *FieldInputError
			if !errors.As(err, &fieldErr) || !errors.Is(err, ErrInvalidOutboundProxy) || fieldErr.Field != tc.field {
				t.Fatalf("case %q: got %v, want FieldInputError(%q, ErrInvalidOutboundProxy)", tc.name, err, tc.field)
			}
		}

		// Valid boundary cases: socks5 allows ':' in username, max 255 bytes; http allows password without username, max 1024 bytes.
		socksID, err := store.CreateOutboundProxy(ctx, OutboundProxyInput{
			URL:      "socks5://proxy.local:1080",
			Username: strPtr("a:b" + strings.Repeat("x", 252)),
			Password: strPtr(strings.Repeat("p", 255)),
		})
		if err != nil {
			t.Fatalf("valid socks5 max-length with colon username failed: %v", err)
		}
		httpAuthID, err := store.CreateOutboundProxy(ctx, OutboundProxyInput{
			URL:      "http://proxy.local:8080",
			Password: strPtr(strings.Repeat("p", 1024)),
		})
		if err != nil {
			t.Fatalf("valid http password-only max-length failed: %v", err)
		}

		// Non-echo check & explicit secret read.
		got, err := store.GetOutboundProxy(ctx, httpAuthID)
		if err != nil {
			t.Fatalf("GetOutboundProxy: %v", err)
		}
		if !got.PasswordSet || got.Username != nil {
			t.Fatalf("GetOutboundProxy = %+v, want PasswordSet=true Username=nil", got)
		}
		encoded, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), strings.Repeat("p", 16)) || !strings.Contains(string(encoded), `"password_set":true`) {
			t.Fatalf("OutboundProxy JSON leaked or omitted password_set: %s", encoded)
		}
		secret, err := store.GetOutboundProxySecret(ctx, httpAuthID)
		if err != nil || secret != strings.Repeat("p", 1024) {
			t.Fatalf("GetOutboundProxySecret = %q, %v", secret, err)
		}
		// Proxy without password returns empty string from GetOutboundProxySecret.
		emptySecret, err := store.GetOutboundProxySecret(ctx, createdIDs[0])
		if err != nil || emptySecret != "" {
			t.Fatalf("GetOutboundProxySecret(no password) = %q, %v", emptySecret, err)
		}
		// Missing ID returns ErrOutboundProxyNotFound.
		if _, err := store.GetOutboundProxy(ctx, 999999); !errors.Is(err, ErrOutboundProxyNotFound) {
			t.Fatalf("GetOutboundProxy(missing) = %v", err)
		}
		if _, err := store.GetOutboundProxySecret(ctx, 999999); !errors.Is(err, ErrOutboundProxyNotFound) {
			t.Fatalf("GetOutboundProxySecret(missing) = %v", err)
		}
		if _, err := store.GetExecutionOutboundProxy(ctx, 999999); !errors.Is(err, ErrOutboundProxyNotFound) {
			t.Fatalf("GetExecutionOutboundProxy(missing) = %v", err)
		}
		if _, _, _, err := store.GetOutboundProxyForEdit(ctx, 999999); !errors.Is(err, ErrOutboundProxyNotFound) {
			t.Fatalf("GetOutboundProxyForEdit(missing) = %v", err)
		}

		// Verify ExecutionOutboundProxy masks password in JSON too.
		execProxy, err := store.GetExecutionOutboundProxy(ctx, socksID)
		if err != nil {
			t.Fatalf("GetExecutionOutboundProxy: %v", err)
		}
		if execProxy.Password == nil || *execProxy.Password != strings.Repeat("p", 255) {
			t.Fatalf("ExecutionOutboundProxy password mismatch")
		}
		execJSON, err := json.Marshal(execProxy)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(execJSON), strings.Repeat("p", 16)) {
			t.Fatalf("ExecutionOutboundProxy JSON leaked password: %s", execJSON)
		}
	})
}

func TestOutboundProxyEditMarksAndCrossFieldValidation(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)

		id, err := store.CreateOutboundProxy(ctx, OutboundProxyInput{
			DisplayName: strPtr("Corp HTTP"),
			URL:         "http://proxy.corp:8080",
			Password:    strPtr("pass-v1"),
		})
		if err != nil {
			t.Fatal(err)
		}

		item, marks, refs, err := store.GetOutboundProxyForEdit(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if item.ID != id || item.DisplayName == nil || *item.DisplayName != "Corp HTTP" || !item.PasswordSet || item.Username != nil || len(refs) != 0 {
			t.Fatalf("unexpected edit item=%+v refs=%+v", item, refs)
		}

		// Wrong baseline on any field returns ErrEditBaseline.
		if err := store.UpdateOutboundProxy(ctx, id, OutboundProxyEdit{
			DisplayName: &FieldEdit[*string]{Baseline: "stale", Value: strPtr("Renamed")},
		}); !errors.Is(err, ErrEditBaseline) {
			t.Fatalf("expected ErrEditBaseline for display_name, got %v", err)
		}
		if err := store.UpdateOutboundProxy(ctx, id, OutboundProxyEdit{
			URL: &FieldEdit[string]{Baseline: "stale", Value: "https://proxy.corp:8443"},
		}); !errors.Is(err, ErrEditBaseline) {
			t.Fatalf("expected ErrEditBaseline for url, got %v", err)
		}
		if err := store.UpdateOutboundProxy(ctx, id, OutboundProxyEdit{
			Username: &FieldEdit[*string]{Baseline: "stale", Value: strPtr("alice")},
		}); !errors.Is(err, ErrEditBaseline) {
			t.Fatalf("expected ErrEditBaseline for username, got %v", err)
		}
		if err := store.UpdateOutboundProxy(ctx, id, OutboundProxyEdit{
			Password: &FieldEdit[*string]{Baseline: "stale", Value: strPtr("pass-v2")},
		}); !errors.Is(err, ErrEditBaseline) {
			t.Fatalf("expected ErrEditBaseline for password, got %v", err)
		}

		// Cross-field edit validation: changing URL to socks5 while password is set and username is nil must fail.
		err = store.UpdateOutboundProxy(ctx, id, OutboundProxyEdit{
			URL: &FieldEdit[string]{Baseline: marks.URL, Value: "socks5://proxy.corp:1080"},
		})
		var fieldErr *FieldInputError
		if !errors.As(err, &fieldErr) || !errors.Is(err, ErrInvalidOutboundProxy) || fieldErr.Field != "username" {
			t.Fatalf("changing http(password-only) -> socks5 = %v, want FieldInputError(username)", err)
		}

		// Changing URL to socks5 AND setting username in the same edit succeeds.
		if err := store.UpdateOutboundProxy(ctx, id, OutboundProxyEdit{
			URL:      &FieldEdit[string]{Baseline: marks.URL, Value: "socks5://proxy.corp:1080"},
			Username: &FieldEdit[*string]{Baseline: marks.Username, Value: strPtr("alice")},
		}); err != nil {
			t.Fatalf("joint socks5 url+username update failed: %v", err)
		}

		// Reusing old URL/Username marks fails; old DisplayName/Password marks still work!
		if err := store.UpdateOutboundProxy(ctx, id, OutboundProxyEdit{
			URL: &FieldEdit[string]{Baseline: marks.URL, Value: "http://proxy.corp:8080"},
		}); !errors.Is(err, ErrEditBaseline) {
			t.Fatalf("reusing old URL mark = %v, want ErrEditBaseline", err)
		}
		if err := store.UpdateOutboundProxy(ctx, id, OutboundProxyEdit{
			DisplayName: &FieldEdit[*string]{Baseline: marks.DisplayName, Value: nil},
			Password:    &FieldEdit[*string]{Baseline: marks.Password, Value: strPtr("pass-v2")},
		}); err != nil {
			t.Fatalf("independent display_name clear + password rotate failed: %v", err)
		}
		secret, err := store.GetOutboundProxySecret(ctx, id)
		if err != nil || secret != "pass-v2" {
			t.Fatalf("rotated secret = %q, %v", secret, err)
		}
		// Reusing old password mark now fails.
		if err := store.UpdateOutboundProxy(ctx, id, OutboundProxyEdit{
			Password: &FieldEdit[*string]{Baseline: marks.Password, Value: strPtr("pass-v3")},
		}); !errors.Is(err, ErrEditBaseline) {
			t.Fatalf("reusing old password mark = %v, want ErrEditBaseline", err)
		}

		// On socks5 with password set, clearing username alone must fail.
		_, marks2, _, err := store.GetOutboundProxyForEdit(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		err = store.UpdateOutboundProxy(ctx, id, OutboundProxyEdit{
			Username: &FieldEdit[*string]{Baseline: marks2.Username, Value: nil},
		})
		fieldErr = nil
		if !errors.As(err, &fieldErr) || !errors.Is(err, ErrInvalidOutboundProxy) || fieldErr.Field != "username" {
			t.Fatalf("clearing username on socks5 with password = %v, want FieldInputError(username)", err)
		}

		// Clearing both username and password together succeeds.
		if err := store.UpdateOutboundProxy(ctx, id, OutboundProxyEdit{
			Username: &FieldEdit[*string]{Baseline: marks2.Username, Value: nil},
			Password: &FieldEdit[*string]{Baseline: marks2.Password, Value: nil},
		}); err != nil {
			t.Fatalf("clearing username+password together failed: %v", err)
		}
		afterClear, _, _, err := store.GetOutboundProxyForEdit(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if afterClear.DisplayName != nil || afterClear.Username != nil || afterClear.PasswordSet {
			t.Fatalf("afterClear = %+v, want all cleared", afterClear)
		}
		secretAfterClear, err := store.GetOutboundProxySecret(ctx, id)
		if err != nil || secretAfterClear != "" {
			t.Fatalf("secretAfterClear = %q, %v", secretAfterClear, err)
		}

		// Updating missing proxy returns ErrOutboundProxyNotFound.
		if err := store.UpdateOutboundProxy(ctx, 999999, OutboundProxyEdit{}); !errors.Is(err, ErrOutboundProxyNotFound) {
			t.Fatalf("UpdateOutboundProxy(missing) = %v", err)
		}
	})
}

func TestOutboundProxyUpstreamBindingDeleteAndCombinedFlows(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)

		p1, err := store.CreateOutboundProxy(ctx, OutboundProxyInput{
			DisplayName: strPtr("Proxy One"),
			URL:         "http://p1.local:8080",
			Username:    strPtr("u1"),
			Password:    strPtr("s1"),
		})
		if err != nil {
			t.Fatal(err)
		}
		p2, err := store.CreateOutboundProxy(ctx, OutboundProxyInput{
			DisplayName: strPtr("Proxy Two"),
			URL:         "socks5://p2.local:1080",
		})
		if err != nil {
			t.Fatal(err)
		}
		p1Str, p2Str := strconv.FormatInt(p1, 10), strconv.FormatInt(p2, 10)

		// Invalid format and dangling proxy_id on CreateUpstream.
		for _, bad := range []string{"", "0", "-1", "01", "abc"} {
			_, err := store.CreateUpstream(ctx, UpstreamConfig{ProxyID: strPtr(bad)})
			var fieldErr *FieldInputError
			if !errors.As(err, &fieldErr) || !errors.Is(err, ErrInvalidUpstream) || fieldErr.Field != "proxy_id" {
				t.Fatalf("CreateUpstream(proxy_id=%q) = %v, want FieldInputError(proxy_id, ErrInvalidUpstream)", bad, err)
			}
		}
		_, err = store.CreateUpstream(ctx, UpstreamConfig{ProxyID: strPtr("999999")})
		var fieldErr *FieldInputError
		if !errors.As(err, &fieldErr) || !errors.Is(err, ErrInvalidUpstream) || errors.Is(err, ErrOutboundProxyNotFound) || fieldErr.Field != "proxy_id" {
			t.Fatalf("CreateUpstream(dangling proxy_id) = %v, want FieldInputError(proxy_id, ErrInvalidUpstream)", err)
		}

		// CreateUpstream with valid proxy_id and direct (nil).
		up1, err := store.CreateUpstream(ctx, UpstreamConfig{
			DisplayName: strPtr("Upstream One"),
			ProxyID:     &p1Str,
		})
		if err != nil {
			t.Fatal(err)
		}
		gotUp1, marksUp1, err := store.GetUpstreamForEdit(ctx, up1)
		if err != nil {
			t.Fatal(err)
		}
		if gotUp1.ProxyID == nil || *gotUp1.ProxyID != p1Str {
			t.Fatalf("gotUp1.ProxyID = %v, want %q", gotUp1.ProxyID, p1Str)
		}
		if parsedID, ok, err := gotUp1.OutboundProxyID(); err != nil || !ok || parsedID != p1 {
			t.Fatalf("OutboundProxyID() = %d, %v, %v", parsedID, ok, err)
		}

		// CreateUpstreamAccessGroup: invalid format, dangling proxy_id, and valid proxy_id.
		conn := map[NativeInterface]UpstreamConnection{
			NativeOpenAI: {BaseURL: "https://api.test", Endpoints: map[NativeEndpoint]string{{Version: NativeVersionV1, Operation: OperationResponses}: "/v1/responses"}},
		}
		auth := map[NativeInterface]UpstreamAuth{NativeOpenAI: {Mode: UpstreamAuthBearer}}

		_, err = store.CreateUpstreamAccessGroup(ctx, UpstreamConfig{ProxyID: strPtr("not-an-id"), Connections: conn}, nil)
		var accessErr *UpstreamAccessInputError
		if !errors.As(err, &accessErr) || !errors.Is(err, ErrInvalidUpstream) || accessErr.Field != "upstream.proxy_id" {
			t.Fatalf("CreateUpstreamAccessGroup(invalid proxy_id) = %v, want upstream.proxy_id", err)
		}
		_, err = store.CreateUpstreamAccessGroup(ctx, UpstreamConfig{ProxyID: strPtr("999999"), Connections: conn}, []NewUpstreamCredential{{Material: "tok", Authentication: auth}})
		accessErr = nil
		if !errors.As(err, &accessErr) || !errors.Is(err, ErrInvalidUpstream) || accessErr.Field != "upstream.proxy_id" {
			t.Fatalf("CreateUpstreamAccessGroup(dangling proxy_id) = %v, want upstream.proxy_id", err)
		}
		group, err := store.CreateUpstreamAccessGroup(ctx, UpstreamConfig{ProxyID: &p1Str, Connections: conn}, []NewUpstreamCredential{{Material: "tok", Authentication: auth}})
		if err != nil {
			t.Fatalf("CreateUpstreamAccessGroup(valid proxy_id) failed: %v", err)
		}
		up2 := group.UpstreamID

		// Disable up2 to verify disabled upstreams are STILL counted and block proxy deletion!
		_, up2Marks, err := store.GetUpstreamForEdit(ctx, up2)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SetRestriction(ctx, Restriction{Kind: RestrictUpstream, ID: up2, Baseline: up2Marks.Enabled}, false, nil); err != nil {
			t.Fatal(err)
		}

		// CreateMinimalAccess: invalid format, dangling proxy_id (rolls back), and valid proxy_id.
		_, _, err = store.CreateMinimalAccess(ctx, NewMinimalAccess{
			Upstream:   UpstreamConfig{ProxyID: strPtr("0"), Connections: conn},
			Credential: NewMinimalAccessCredential{Material: "tok", Authentication: auth},
		})
		fieldErr = nil
		if !errors.As(err, &fieldErr) || !errors.Is(err, ErrInvalidUpstream) || fieldErr.Field != "upstream.proxy_id" {
			t.Fatalf("CreateMinimalAccess(invalid proxy_id) = %v, want upstream.proxy_id", err)
		}
		_, _, err = store.CreateMinimalAccess(ctx, NewMinimalAccess{
			Upstream:   UpstreamConfig{ProxyID: strPtr("999999"), Connections: conn},
			Credential: NewMinimalAccessCredential{Material: "tok", Authentication: auth},
		})
		fieldErr = nil
		if !errors.As(err, &fieldErr) || !errors.Is(err, ErrInvalidUpstream) || fieldErr.Field != "upstream.proxy_id" {
			t.Fatalf("CreateMinimalAccess(dangling proxy_id) = %v, want upstream.proxy_id", err)
		}
		minIDs, _, err := store.CreateMinimalAccess(ctx, NewMinimalAccess{
			Upstream:   UpstreamConfig{DisplayName: strPtr("Min Proxied"), ProxyID: &p1Str, Connections: conn},
			Credential: NewMinimalAccessCredential{Material: "tok-min", Authentication: auth},
		})
		if err != nil {
			t.Fatalf("CreateMinimalAccess(valid proxy_id) failed: %v", err)
		}
		up3 := minIDs.UpstreamID

		// ListOutboundProxies & GetOutboundProxyForEdit references include disabled upstreams ordered by upstream_id asc.
		summaries, err := store.ListOutboundProxies(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(summaries) != 2 || summaries[0].ID != p1 || summaries[0].UpstreamCount != 3 || summaries[1].ID != p2 || summaries[1].UpstreamCount != 0 {
			t.Fatalf("summaries = %+v, want p1 count=3, p2 count=0", summaries)
		}
		_, _, refs, err := store.GetOutboundProxyForEdit(ctx, p1)
		if err != nil {
			t.Fatal(err)
		}
		wantRefs := []OutboundProxyReference{
			{UpstreamID: up1, DisplayName: strPtr("Upstream One"), Enabled: true},
			{UpstreamID: up2, DisplayName: nil, Enabled: false},
			{UpstreamID: up3, DisplayName: strPtr("Min Proxied"), Enabled: true},
		}
		if !reflect.DeepEqual(refs, wantRefs) {
			t.Fatalf("refs = %+v, want %+v", refs, wantRefs)
		}

		// DeleteOutboundProxy rejected with OutboundProxyInUseError including disabled upstream IDs in ascending order.
		err = store.DeleteOutboundProxy(ctx, p1)
		var inUse *OutboundProxyInUseError
		if !errors.As(err, &inUse) || !errors.Is(err, ErrOutboundProxyInUse) || !reflect.DeepEqual(inUse.UpstreamIDs, []int64{up1, up2, up3}) {
			t.Fatalf("DeleteOutboundProxy(in use) = %v (%+v), want [%d %d %d]", err, inUse, up1, up2, up3)
		}
		if err := store.DeleteOutboundProxy(ctx, 999999); !errors.Is(err, ErrOutboundProxyNotFound) {
			t.Fatalf("DeleteOutboundProxy(missing) = %v", err)
		}

		// UpdateUpstream proxy_id: stale baseline, invalid format, dangling ID, switch p1 -> p2 -> direct.
		if err := store.UpdateUpstream(ctx, up1, UpstreamEdit{
			ProxyID: &FieldEdit[*string]{Baseline: "stale", Value: &p2Str},
		}); !errors.Is(err, ErrEditBaseline) {
			t.Fatalf("UpdateUpstream stale proxy_id mark = %v", err)
		}
		err = store.UpdateUpstream(ctx, up1, UpstreamEdit{
			ProxyID: &FieldEdit[*string]{Baseline: marksUp1.ProxyID, Value: strPtr("bad")},
		})
		fieldErr = nil
		if !errors.As(err, &fieldErr) || !errors.Is(err, ErrInvalidUpstream) || fieldErr.Field != "proxy_id" {
			t.Fatalf("UpdateUpstream invalid proxy_id = %v", err)
		}
		err = store.UpdateUpstream(ctx, up1, UpstreamEdit{
			ProxyID: &FieldEdit[*string]{Baseline: marksUp1.ProxyID, Value: strPtr("999999")},
		})
		fieldErr = nil
		if !errors.As(err, &fieldErr) || !errors.Is(err, ErrInvalidUpstream) || fieldErr.Field != "proxy_id" {
			t.Fatalf("UpdateUpstream dangling proxy_id = %v", err)
		}

		// Switch up1 from p1 -> p2.
		if err := store.UpdateUpstream(ctx, up1, UpstreamEdit{
			ProxyID: &FieldEdit[*string]{Baseline: marksUp1.ProxyID, Value: &p2Str},
		}); err != nil {
			t.Fatalf("UpdateUpstream p1->p2 failed: %v", err)
		}
		gotUp1, marksUp1b, err := store.GetUpstreamForEdit(ctx, up1)
		if err != nil || gotUp1.ProxyID == nil || *gotUp1.ProxyID != p2Str {
			t.Fatalf("after switch p2: %+v %v", gotUp1.ProxyID, err)
		}
		// Switch up1 from p2 -> direct (nil).
		if err := store.UpdateUpstream(ctx, up1, UpstreamEdit{
			ProxyID: &FieldEdit[*string]{Baseline: marksUp1b.ProxyID, Value: nil},
		}); err != nil {
			t.Fatalf("UpdateUpstream p2->direct failed: %v", err)
		}
		gotUp1, _, err = store.GetUpstreamForEdit(ctx, up1)
		if err != nil || gotUp1.ProxyID != nil {
			t.Fatalf("after switch direct: %+v %v", gotUp1.ProxyID, err)
		}

		// Delete up2 (referencing p1) via DeleteUpstream succeeds cleanly.
		if err := store.DeleteUpstream(ctx, up2); err != nil {
			t.Fatalf("DeleteUpstream(up2 referencing p1) failed: %v", err)
		}
		// Unbind up3 to direct.
		_, marksUp3, err := store.GetUpstreamForEdit(ctx, up3)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateUpstream(ctx, up3, UpstreamEdit{
			ProxyID: &FieldEdit[*string]{Baseline: marksUp3.ProxyID, Value: nil},
		}); err != nil {
			t.Fatalf("unbind up3 failed: %v", err)
		}

		// Now p1 has 0 references and can be deleted cleanly!
		if err := store.DeleteOutboundProxy(ctx, p1); err != nil {
			t.Fatalf("DeleteOutboundProxy(p1 after unbind/delete) failed: %v", err)
		}
		if _, err := store.GetOutboundProxy(ctx, p1); !errors.Is(err, ErrOutboundProxyNotFound) {
			t.Fatalf("GetOutboundProxy(deleted p1) = %v", err)
		}
	})
}

func TestOutboundProxyExecutionAndCatalogIntegration(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)

		pGood, err := store.CreateOutboundProxy(ctx, OutboundProxyInput{
			DisplayName: strPtr("Good Proxy"),
			URL:         "https://good.proxy:8443",
			Username:    strPtr("alice"),
			Password:    strPtr("topsecret"),
		})
		if err != nil {
			t.Fatal(err)
		}
		pBad, err := store.CreateOutboundProxy(ctx, OutboundProxyInput{
			DisplayName: strPtr("Soon Corrupt"),
			URL:         "http://bad.proxy:8080",
		})
		if err != nil {
			t.Fatal(err)
		}
		pGoodStr, pBadStr := strconv.FormatInt(pGood, 10), strconv.FormatInt(pBad, 10)

		conn := map[NativeInterface]UpstreamConnection{
			NativeAnthropic: {BaseURL: "https://api.anthropic.test", Endpoints: map[NativeEndpoint]string{{Version: NativeVersionV1, Operation: OperationMessages}: "/v1/messages"}},
		}
		auth := map[NativeInterface]UpstreamAuth{NativeAnthropic: {Mode: UpstreamAuthBearer}}
		access := map[NativeInterface]ModelAccess{
			NativeAnthropic: {Mode: ModelAccessDiscovery, CatalogFilter: &CatalogFilter{Mode: "all"}},
		}

		directIDs, _, err := store.CreateMinimalAccess(ctx, NewMinimalAccess{
			Upstream:   UpstreamConfig{Labels: []string{"direct"}, Connections: conn},
			Credential: NewMinimalAccessCredential{Labels: []string{"direct"}, Material: "tok-direct", Authentication: auth, ModelAccess: access},
		})
		if err != nil {
			t.Fatal(err)
		}
		proxiedIDs, _, err := store.CreateMinimalAccess(ctx, NewMinimalAccess{
			Upstream:   UpstreamConfig{Labels: []string{"proxied"}, ProxyID: &pGoodStr, Connections: conn},
			Credential: NewMinimalAccessCredential{Labels: []string{"proxied"}, Material: "tok-proxied", Authentication: auth, ModelAccess: access},
		})
		if err != nil {
			t.Fatal(err)
		}
		badProxiedIDs, _, err := store.CreateMinimalAccess(ctx, NewMinimalAccess{
			Upstream:   UpstreamConfig{Labels: []string{"corrupt"}, ProxyID: &pBadStr, Connections: conn},
			Credential: NewMinimalAccessCredential{Labels: []string{"corrupt"}, Material: "tok-corrupt", Authentication: auth},
		})
		if err != nil {
			t.Fatal(err)
		}

		// 1. ReadExecutionConfig includes Proxies (with secrets) and Upstreams with ProxyID.
		execCfg, err := store.ReadExecutionConfig(ctx)
		if err != nil {
			t.Fatalf("ReadExecutionConfig: %v", err)
		}
		if len(execCfg.Proxies) != 2 || execCfg.Proxies[0].ID != pGood || execCfg.Proxies[0].Password == nil || *execCfg.Proxies[0].Password != "topsecret" || execCfg.Proxies[1].ID != pBad {
			t.Fatalf("ExecutionConfig.Proxies = %+v", execCfg.Proxies)
		}
		if len(execCfg.Upstreams) != 3 || len(execCfg.TargetErrors) != 0 {
			t.Fatalf("ExecutionConfig upstreams=%d targetErrors=%v", len(execCfg.Upstreams), execCfg.TargetErrors)
		}
		foundProxied := false
		for _, up := range execCfg.Upstreams {
			if up.ID == proxiedIDs.UpstreamID && up.ProxyID != nil && *up.ProxyID == pGoodStr {
				foundProxied = true
			}
			if up.ID == directIDs.UpstreamID && up.ProxyID != nil {
				t.Fatalf("direct upstream unexpectedly had ProxyID=%v", up.ProxyID)
			}
		}
		if !foundProxied {
			t.Fatal("proxied upstream missing ProxyID in ExecutionConfig")
		}

		// 2. UpstreamCatalogSource populates Proxy for proxied upstream and nil for direct upstream.
		directSource, err := store.UpstreamCatalogSource(ctx, directIDs.UpstreamCredentialID, NativeAnthropic)
		if err != nil || directSource.Proxy != nil {
			t.Fatalf("direct UpstreamCatalogSource = %+v, %v", directSource, err)
		}
		proxiedSource, err := store.UpstreamCatalogSource(ctx, proxiedIDs.UpstreamCredentialID, NativeAnthropic)
		if err != nil || proxiedSource.Proxy == nil || proxiedSource.Proxy.ID != pGood ||
			proxiedSource.Proxy.URL != "https://good.proxy:8443" ||
			proxiedSource.Proxy.Username == nil || *proxiedSource.Proxy.Username != "alice" ||
			proxiedSource.Proxy.Password == nil || *proxiedSource.Proxy.Password != "topsecret" {
			t.Fatalf("proxied UpstreamCatalogSource = %+v, %v", proxiedSource, err)
		}

		// Editing the proxy invalidates an in-flight UpstreamCatalogSource snapshot on SaveUpstreamCatalog.
		_, pGoodMarks, _, err := store.GetOutboundProxyForEdit(ctx, pGood)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateOutboundProxy(ctx, pGood, OutboundProxyEdit{
			Password: &FieldEdit[*string]{Baseline: pGoodMarks.Password, Value: strPtr("rotated")},
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveUpstreamCatalog(ctx, proxiedSource, []string{"claude-3"}); !errors.Is(err, ErrCatalogChanged) {
			t.Fatalf("SaveUpstreamCatalog after proxy change = %v, want ErrCatalogChanged", err)
		}
		refreshedSource, err := store.UpstreamCatalogSource(ctx, proxiedIDs.UpstreamCredentialID, NativeAnthropic)
		if err != nil || refreshedSource.Proxy == nil || refreshedSource.Proxy.Password == nil || *refreshedSource.Proxy.Password != "rotated" {
			t.Fatalf("refreshedSource = %+v, %v", refreshedSource, err)
		}
		if err := store.SaveUpstreamCatalog(ctx, refreshedSource, []string{"claude-3"}); err != nil {
			t.Fatalf("SaveUpstreamCatalog with refreshed proxy source failed: %v", err)
		}

		// 3. UpstreamCatalogPreview.Validate() & ResolvePreviewProxy.
		validPreview := UpstreamCatalogPreview{
			Native:         NativeAnthropic,
			BaseURL:        "https://api.anthropic.test",
			ProxyID:        &pGoodStr,
			Authentication: UpstreamAuth{Mode: UpstreamAuthBearer},
			Material:       "tok",
		}
		if err := validPreview.Validate(); err != nil {
			t.Fatalf("valid preview Validate() = %v", err)
		}
		for _, bad := range []string{"", "0", "-1", "01", "abc"} {
			badPreview := validPreview
			badPreview.ProxyID = strPtr(bad)
			var catErr *CatalogInputError
			if err := badPreview.Validate(); !errors.As(err, &catErr) || catErr.Field != "proxy_id" || catErr.Reason != "invalid_proxy_id" {
				t.Fatalf("preview Validate(proxy_id=%q) = %v, want invalid_proxy_id", bad, err)
			}
			if _, err := store.ResolvePreviewProxy(ctx, strPtr(bad)); !errors.As(err, &catErr) || catErr.Field != "proxy_id" || catErr.Reason != "invalid_proxy_id" {
				t.Fatalf("ResolvePreviewProxy(%q) = %v, want invalid_proxy_id", bad, err)
			}
		}
		if resolved, err := store.ResolvePreviewProxy(ctx, nil); err != nil || resolved != nil {
			t.Fatalf("ResolvePreviewProxy(nil) = %+v, %v", resolved, err)
		}
		var catErr *CatalogInputError
		if _, err := store.ResolvePreviewProxy(ctx, strPtr("999999")); !errors.As(err, &catErr) || catErr.Field != "proxy_id" || catErr.Reason != "proxy_not_found" {
			t.Fatalf("ResolvePreviewProxy(missing) = %v, want proxy_not_found", err)
		}
		resolved, err := store.ResolvePreviewProxy(ctx, &pGoodStr)
		if err != nil || resolved == nil || resolved.ID != pGood || resolved.Password == nil || *resolved.Password != "rotated" {
			t.Fatalf("ResolvePreviewProxy(valid) = %+v, %v", resolved, err)
		}

		// 4. Corrupting a proxy row via direct SQL isolates ONLY upstreams referencing it in ReadExecutionConfig!
		prefix := schemaPrefix(store.driver.Dialect())
		execTestSQL(t, ctx, store, fmt.Sprintf("UPDATE %srelay_outbound_proxies SET url = 'ftp://corrupt.proxy' WHERE id = %d", prefix, pBad))

		isolated, err := store.ReadExecutionConfig(ctx)
		if err != nil {
			t.Fatalf("ReadExecutionConfig with corrupt proxy: %v", err)
		}
		if len(isolated.Proxies) != 1 || isolated.Proxies[0].ID != pGood {
			t.Fatalf("corrupt proxy was not excluded: %+v", isolated.Proxies)
		}
		if !errors.Is(isolated.TargetErrors[Restriction{Kind: RestrictUpstream, ID: badProxiedIDs.UpstreamID}], ErrUnverifiedDatabase) {
			t.Fatalf("upstream with corrupt proxy missing TargetError: %v", isolated.TargetErrors)
		}
		if !errors.Is(isolated.ProfileErrors[badProxiedIDs.RequestProfileID], ErrUnverifiedDatabase) {
			t.Fatalf("profile selecting corrupt-proxy upstream missing ProfileError: %v", isolated.ProfileErrors)
		}
		if isolated.ProfileErrors[directIDs.RequestProfileID] != nil || isolated.ProfileErrors[proxiedIDs.RequestProfileID] != nil {
			t.Fatalf("healthy profiles were affected by unrelated corrupt proxy: %v", isolated.ProfileErrors)
		}
		if len(isolated.Upstreams) != 2 {
			t.Fatalf("expected 2 healthy upstreams, got %d", len(isolated.Upstreams))
		}
		if _, err := store.GetExecutionOutboundProxy(ctx, pBad); !errors.Is(err, ErrUnverifiedDatabase) {
			t.Fatalf("GetExecutionOutboundProxy(corrupt) = %v, want ErrUnverifiedDatabase", err)
		}
	})
}
