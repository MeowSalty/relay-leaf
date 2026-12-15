package database

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"relay-leaf/backend/internal/database/ent"
	"relay-leaf/backend/internal/database/ent/outboundproxy"
	"relay-leaf/backend/internal/database/ent/upstream"
)

var (
	ErrOutboundProxyNotFound = errors.New("outbound proxy does not exist")
	ErrInvalidOutboundProxy  = errors.New("invalid outbound proxy configuration")
	ErrOutboundProxyInUse    = errors.New("outbound proxy is referenced by upstreams")
)

type OutboundProxyInUseError struct {
	UpstreamIDs []int64
}

func (e *OutboundProxyInUseError) Error() string {
	return fmt.Sprintf("%s: %v", ErrOutboundProxyInUse, e.UpstreamIDs)
}

func (e *OutboundProxyInUseError) Unwrap() error {
	return ErrOutboundProxyInUse
}

type OutboundProxy struct {
	ID          int64   `json:"id,string"`
	DisplayName *string `json:"display_name"`
	URL         string  `json:"url"`
	Username    *string `json:"username"`
	PasswordSet bool    `json:"password_set"`
}

type OutboundProxySummary struct {
	OutboundProxy
	UpstreamCount int `json:"upstream_count"`
}

type OutboundProxyReference struct {
	UpstreamID  int64   `json:"upstream_id,string"`
	DisplayName *string `json:"display_name,omitempty"`
	Enabled     bool    `json:"enabled"`
}

type ExecutionOutboundProxy struct {
	ID          int64
	DisplayName *string
	URL         string
	Username    *string
	Password    *string `json:"-"`
}

type OutboundProxyInput struct {
	DisplayName *string `json:"display_name"`
	URL         string  `json:"url"`
	Username    *string `json:"username"`
	Password    *string `json:"password"`
}

type OutboundProxyEditMarks struct {
	DisplayName EditMark `json:"display_name"`
	URL         EditMark `json:"url"`
	Username    EditMark `json:"username"`
	Password    EditMark `json:"password"`
}

type OutboundProxyEdit struct {
	DisplayName *FieldEdit[*string] `json:"display_name"`
	URL         *FieldEdit[string]  `json:"url"`
	Username    *FieldEdit[*string] `json:"username"`
	Password    *FieldEdit[*string] `json:"password"`
}

func ParseOptionalProxyID(raw *string) (int64, bool, error) {
	if raw == nil {
		return 0, false, nil
	}
	id, err := strconv.ParseInt(*raw, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != *raw {
		return 0, false, fmt.Errorf("%w: invalid outbound proxy id", ErrInvalidOutboundProxy)
	}
	return id, true, nil
}

func cloneStringPtr(value *string) *string {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func validProxyCredentialText(value string) bool {
	return value != "" && utf8.ValidString(value) && !strings.ContainsFunc(value, unicode.IsControl)
}

func validateOutboundProxyURL(raw string) (string, error) {
	if raw == "" || !validURLText(raw) {
		return "", &FieldInputError{
			Field: "url",
			Err:   fmt.Errorf("%w: proxy URL must be a valid http, https, or socks5 URL", ErrInvalidOutboundProxy),
		}
	}
	var scheme string
	switch {
	case strings.HasPrefix(raw, "http://"):
		scheme = "http"
	case strings.HasPrefix(raw, "https://"):
		scheme = "https"
	case strings.HasPrefix(raw, "socks5://"):
		scheme = "socks5"
	default:
		return "", &FieldInputError{
			Field: "url",
			Err:   fmt.Errorf("%w: proxy URL scheme must be http, https, or socks5", ErrInvalidOutboundProxy),
		}
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed == nil || parsed.Scheme != scheme ||
		parsed.User != nil || parsed.Opaque != "" || parsed.Path != "" || parsed.RawPath != "" ||
		parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || parsed.RawFragment != "" ||
		parsed.Hostname() == "" || strings.HasSuffix(parsed.Host, ":") ||
		strings.ContainsAny(parsed.Hostname(), "/\\@") {
		return "", &FieldInputError{
			Field: "url",
			Err:   fmt.Errorf("%w: proxy URL must contain only scheme, host, and optional port", ErrInvalidOutboundProxy),
		}
	}
	if port := parsed.Port(); port != "" {
		value, err := strconv.ParseUint(port, 10, 16)
		if err != nil || value == 0 || strconv.FormatUint(value, 10) != port {
			return "", &FieldInputError{
				Field: "url",
				Err:   fmt.Errorf("%w: proxy URL port must be an integer between 1 and 65535", ErrInvalidOutboundProxy),
			}
		}
	}
	return scheme, nil
}

func validateOutboundProxyInput(input OutboundProxyInput) error {
	if !validDisplayName(input.DisplayName) {
		return &FieldInputError{
			Field: "display_name",
			Err:   fmt.Errorf("%w: display name must be valid UTF-8 without NUL bytes", ErrInvalidOutboundProxy),
		}
	}
	scheme, err := validateOutboundProxyURL(input.URL)
	if err != nil {
		return err
	}
	if input.Username != nil {
		username := *input.Username
		if !validProxyCredentialText(username) {
			return &FieldInputError{
				Field: "username",
				Err:   fmt.Errorf("%w: username must be nonempty valid UTF-8 without control characters", ErrInvalidOutboundProxy),
			}
		}
		if scheme == "socks5" {
			if len(username) > 255 {
				return &FieldInputError{
					Field: "username",
					Err:   fmt.Errorf("%w: socks5 username must be at most 255 bytes", ErrInvalidOutboundProxy),
				}
			}
		} else {
			if len(username) > 1024 {
				return &FieldInputError{
					Field: "username",
					Err:   fmt.Errorf("%w: proxy username must be at most 1024 bytes", ErrInvalidOutboundProxy),
				}
			}
			if strings.ContainsRune(username, ':') {
				return &FieldInputError{
					Field: "username",
					Err:   fmt.Errorf("%w: http/https proxy username must not contain ':'", ErrInvalidOutboundProxy),
				}
			}
		}
	}
	if input.Password != nil {
		password := *input.Password
		if !validProxyCredentialText(password) {
			return &FieldInputError{
				Field: "password",
				Err:   fmt.Errorf("%w: password must be nonempty valid UTF-8 without control characters", ErrInvalidOutboundProxy),
			}
		}
		if scheme == "socks5" {
			if len(password) > 255 {
				return &FieldInputError{
					Field: "password",
					Err:   fmt.Errorf("%w: socks5 password must be at most 255 bytes", ErrInvalidOutboundProxy),
				}
			}
		} else if len(password) > 1024 {
			return &FieldInputError{
				Field: "password",
				Err:   fmt.Errorf("%w: proxy password must be at most 1024 bytes", ErrInvalidOutboundProxy),
			}
		}
	}
	if scheme == "socks5" && input.Password != nil && input.Username == nil {
		return &FieldInputError{
			Field: "username",
			Err:   fmt.Errorf("%w: socks5 password requires a username", ErrInvalidOutboundProxy),
		}
	}
	return nil
}

func outboundProxyView(row *ent.OutboundProxy) OutboundProxy {
	return OutboundProxy{
		ID:          row.ID,
		DisplayName: cloneStringPtr(row.DisplayName),
		URL:         row.URL,
		Username:    cloneStringPtr(row.Username),
		PasswordSet: row.Password != nil,
	}
}

func executionOutboundProxyFromRow(row *ent.OutboundProxy) (ExecutionOutboundProxy, error) {
	if row == nil || row.ID <= 0 {
		return ExecutionOutboundProxy{}, fmt.Errorf("%w: stored outbound proxy ID is invalid", ErrUnverifiedDatabase)
	}
	input := OutboundProxyInput{
		DisplayName: cloneStringPtr(row.DisplayName),
		URL:         row.URL,
		Username:    cloneStringPtr(row.Username),
		Password:    cloneStringPtr(row.Password),
	}
	if err := validateOutboundProxyInput(input); err != nil {
		return ExecutionOutboundProxy{}, fmt.Errorf("%w: stored outbound proxy configuration is invalid", ErrUnverifiedDatabase)
	}
	return ExecutionOutboundProxy{
		ID:          row.ID,
		DisplayName: input.DisplayName,
		URL:         input.URL,
		Username:    input.Username,
		Password:    input.Password,
	}, nil
}

func readValidatedOutboundProxyRow(ctx context.Context, tx transaction, id int64) (*ent.OutboundProxy, error) {
	row, err := tx.OutboundProxy.Get(ctx, id)
	if ent.IsNotFound(err) {
		return nil, ErrOutboundProxyNotFound
	}
	if err != nil {
		return nil, dbError("read outbound proxy", err)
	}
	if _, err := executionOutboundProxyFromRow(row); err != nil {
		return nil, err
	}
	return row, nil
}

func readExecutionOutboundProxy(ctx context.Context, tx transaction, id int64) (ExecutionOutboundProxy, error) {
	row, err := tx.OutboundProxy.Get(ctx, id)
	if ent.IsNotFound(err) {
		return ExecutionOutboundProxy{}, ErrOutboundProxyNotFound
	}
	if err != nil {
		return ExecutionOutboundProxy{}, dbError("read outbound proxy", err)
	}
	return executionOutboundProxyFromRow(row)
}

func (s *Store) ListOutboundProxies(ctx context.Context) ([]OutboundProxySummary, error) {
	proxies := []OutboundProxySummary{}
	err := s.readConfig(ctx, func(tx transaction) error {
		rows, err := tx.OutboundProxy.Query().Order(outboundproxy.ByID()).All(ctx)
		if err != nil {
			return dbError("list outbound proxies", err)
		}
		var refs []*int64
		if err := tx.Upstream.Query().
			Where(upstream.OutboundProxyIDNotNil()).
			Select(upstream.FieldOutboundProxyID).
			Scan(ctx, &refs); err != nil {
			return dbError("count outbound proxy references", err)
		}
		counts := make(map[int64]int, len(rows))
		for _, ref := range refs {
			if ref != nil {
				counts[*ref]++
			}
		}
		proxies = make([]OutboundProxySummary, 0, len(rows))
		for _, row := range rows {
			if _, err := executionOutboundProxyFromRow(row); err != nil {
				return err
			}
			proxies = append(proxies, OutboundProxySummary{
				OutboundProxy: outboundProxyView(row),
				UpstreamCount: counts[row.ID],
			})
		}
		return nil
	})
	return proxies, err
}

func (s *Store) GetOutboundProxy(ctx context.Context, id int64) (OutboundProxy, error) {
	var result OutboundProxy
	err := s.readConfig(ctx, func(tx transaction) error {
		row, err := readValidatedOutboundProxyRow(ctx, tx, id)
		if err != nil {
			return err
		}
		result = outboundProxyView(row)
		return nil
	})
	return result, err
}

func (s *Store) GetOutboundProxyForEdit(ctx context.Context, id int64) (OutboundProxy, OutboundProxyEditMarks, []OutboundProxyReference, error) {
	var item OutboundProxy
	var marks OutboundProxyEditMarks
	refs := []OutboundProxyReference{}
	err := s.readConfig(ctx, func(tx transaction) error {
		row, err := readValidatedOutboundProxyRow(ctx, tx, id)
		if err != nil {
			return err
		}
		item = outboundProxyView(row)
		marks = OutboundProxyEditMarks{
			DisplayName: editSigningKey.mark("outbound_proxy", id, "display_name", row.DisplayName),
			URL:         editSigningKey.mark("outbound_proxy", id, "url", row.URL),
			Username:    editSigningKey.mark("outbound_proxy", id, "username", row.Username),
			Password:    editSigningKey.mark("outbound_proxy", id, "password", row.Password),
		}
		upstreamRows, err := tx.Upstream.Query().
			Where(upstream.OutboundProxyIDEQ(id)).
			Order(upstream.ByID()).
			Select(upstream.FieldDisplayName, upstream.FieldEnabled).
			All(ctx)
		if err != nil {
			return dbError("read outbound proxy references", err)
		}
		refs = make([]OutboundProxyReference, 0, len(upstreamRows))
		for _, u := range upstreamRows {
			refs = append(refs, OutboundProxyReference{
				UpstreamID:  u.ID,
				DisplayName: cloneStringPtr(u.DisplayName),
				Enabled:     u.Enabled,
			})
		}
		return nil
	})
	if err != nil {
		return OutboundProxy{}, OutboundProxyEditMarks{}, nil, err
	}
	return item, marks, refs, nil
}

func (s *Store) GetOutboundProxySecret(ctx context.Context, id int64) (string, error) {
	var password string
	err := s.readConfig(ctx, func(tx transaction) error {
		proxy, err := readExecutionOutboundProxy(ctx, tx, id)
		if err != nil {
			return err
		}
		if proxy.Password != nil {
			password = *proxy.Password
		}
		return nil
	})
	return password, err
}

func (s *Store) GetExecutionOutboundProxy(ctx context.Context, id int64) (ExecutionOutboundProxy, error) {
	var result ExecutionOutboundProxy
	err := s.readConfig(ctx, func(tx transaction) error {
		var err error
		result, err = readExecutionOutboundProxy(ctx, tx, id)
		return err
	})
	return result, err
}

func (s *Store) CreateOutboundProxy(ctx context.Context, input OutboundProxyInput) (int64, error) {
	if err := validateOutboundProxyInput(input); err != nil {
		return 0, err
	}
	var id int64
	err := s.maintainConfig(ctx, "commit outbound proxy creation", []string{outboundproxy.Table}, func(tx transaction) error {
		row, err := tx.OutboundProxy.Create().
			SetNillableDisplayName(input.DisplayName).
			SetURL(input.URL).
			SetNillableUsername(input.Username).
			SetNillablePassword(input.Password).
			Save(ctx)
		if err != nil {
			return dbError("save outbound proxy", err)
		}
		id = row.ID
		return nil
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func (s *Store) UpdateOutboundProxy(ctx context.Context, id int64, edit OutboundProxyEdit) error {
	return s.maintainConfig(ctx, "commit outbound proxy edit", []string{outboundproxy.Table}, func(tx transaction) error {
		row, err := readValidatedOutboundProxyRow(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := checkEdit(edit.DisplayName, "outbound_proxy", id, "display_name", row.DisplayName); err != nil {
			return err
		}
		if err := checkEdit(edit.URL, "outbound_proxy", id, "url", row.URL); err != nil {
			return err
		}
		if err := checkEdit(edit.Username, "outbound_proxy", id, "username", row.Username); err != nil {
			return err
		}
		if err := checkEdit(edit.Password, "outbound_proxy", id, "password", row.Password); err != nil {
			return err
		}
		after := OutboundProxyInput{
			DisplayName: cloneStringPtr(row.DisplayName),
			URL:         row.URL,
			Username:    cloneStringPtr(row.Username),
			Password:    cloneStringPtr(row.Password),
		}
		if edit.DisplayName != nil {
			after.DisplayName = cloneStringPtr(edit.DisplayName.Value)
		}
		if edit.URL != nil {
			after.URL = edit.URL.Value
		}
		if edit.Username != nil {
			after.Username = cloneStringPtr(edit.Username.Value)
		}
		if edit.Password != nil {
			after.Password = cloneStringPtr(edit.Password.Value)
		}
		if err := validateOutboundProxyInput(after); err != nil {
			return err
		}
		if edit.DisplayName == nil && edit.URL == nil && edit.Username == nil && edit.Password == nil {
			return nil
		}
		update := tx.OutboundProxy.UpdateOneID(id)
		if edit.DisplayName != nil {
			if after.DisplayName == nil {
				update.ClearDisplayName()
			} else {
				update.SetDisplayName(*after.DisplayName)
			}
		}
		if edit.URL != nil {
			update.SetURL(after.URL)
		}
		if edit.Username != nil {
			if after.Username == nil {
				update.ClearUsername()
			} else {
				update.SetUsername(*after.Username)
			}
		}
		if edit.Password != nil {
			if after.Password == nil {
				update.ClearPassword()
			} else {
				update.SetPassword(*after.Password)
			}
		}
		if err := update.Exec(ctx); err != nil {
			return dbError("save outbound proxy", err)
		}
		return nil
	})
}

func (s *Store) DeleteOutboundProxy(ctx context.Context, id int64) error {
	tables := []string{outboundproxy.Table, upstream.Table}
	return s.maintainConfig(ctx, "commit outbound proxy deletion", tables, func(tx transaction) error {
		exists, err := tx.OutboundProxy.Query().Where(outboundproxy.IDEQ(id)).Exist(ctx)
		if err != nil {
			return dbError("check outbound proxy identity", err)
		}
		if !exists {
			return ErrOutboundProxyNotFound
		}
		upstreamIDs, err := tx.Upstream.Query().
			Where(upstream.OutboundProxyIDEQ(id)).
			Order(upstream.ByID()).
			IDs(ctx)
		if err != nil {
			return dbError("check referencing upstreams", err)
		}
		if len(upstreamIDs) > 0 {
			return &OutboundProxyInUseError{UpstreamIDs: upstreamIDs}
		}
		if err := tx.OutboundProxy.DeleteOneID(id).Exec(ctx); err != nil {
			return dbError("delete outbound proxy", err)
		}
		return nil
	})
}
