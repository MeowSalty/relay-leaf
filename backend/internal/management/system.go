package management

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	goruntime "runtime"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
)

// SystemSettingsBody is the response body for GET /system/settings.
type SystemSettingsBody struct {
	Item           database.SystemSettings            `json:"item"`
	Defaults       database.SystemSettings            `json:"defaults"`
	Marks          database.SystemSettingsMarks       `json:"marks"`
	EnvLocks       map[string]string                  `json:"env_locks"`
	RetentionState database.ObservationRetentionState `json:"retention_state"`
}

// SystemSettingsResponse wraps SystemSettingsBody.
type SystemSettingsResponse struct {
	Body SystemSettingsBody
}

// SystemSettingsPatchInput wraps database.SystemSettingsPatch.
type SystemSettingsPatchInput struct {
	Body database.SystemSettingsPatch
}

// SystemSettingsPatchBody is the response body for PATCH /system/settings.
type SystemSettingsPatchBody struct {
	Item           database.SystemSettings            `json:"item"`
	Defaults       database.SystemSettings            `json:"defaults"`
	Marks          database.SystemSettingsMarks       `json:"marks"`
	EnvLocks       map[string]string                  `json:"env_locks"`
	RetentionState database.ObservationRetentionState `json:"retention_state"`
	Result         OperationResult                    `json:"result"`
}

// SystemSettingsPatchResponse wraps SystemSettingsPatchBody.
type SystemSettingsPatchResponse struct {
	Body SystemSettingsPatchBody
}

// SystemRuntimeOverview describes process, database, logging, queue, and memory status.
type SystemRuntimeOverview struct {
	Version          string                        `json:"version"`
	Commit           string                        `json:"commit"`
	BuildDate        string                        `json:"build_date"`
	StartedAt        time.Time                     `json:"started_at"`
	UptimeSec        int64                         `json:"uptime_sec"`
	GoVersion        string                        `json:"go_version"`
	DBEngine         string                        `json:"db_engine" enum:"sqlite,postgres"`
	Logging          logging.LogStatus             `json:"logging"`
	ObservationQueue gateway.ObservationQueueStats `json:"observation_queue"`
	Memory           gateway.MemoryOverview        `json:"memory"`
}

// SystemOverviewBody is the response body for GET /system/overview.
type SystemOverviewBody struct {
	Runtime     SystemRuntimeOverview    `json:"runtime"`
	Storage     database.StorageOverview `json:"storage"`
	Maintenance gateway.MaintenanceStats `json:"maintenance"`
}

// SystemOverviewResponse wraps SystemOverviewBody.
type SystemOverviewResponse struct {
	Body SystemOverviewBody
}

// MaintenanceCleanupRequest is the request body for POST /system/maintenance/cleanup.
type MaintenanceCleanupRequest struct {
	Action string `json:"action" enum:"observations_trim,response_bindings,admin_tokens,catalog_orphans,sqlite_compact"`
}

// MaintenanceCleanupInput wraps MaintenanceCleanupRequest.
type MaintenanceCleanupInput struct {
	Body MaintenanceCleanupRequest
}

// MaintenanceCleanupResponse wraps MaintenanceCleanupResult.
type MaintenanceCleanupResponse struct {
	Body MaintenanceCleanupResult
}

// RuntimeLogLevelRequest is the request body for POST /runtime/log-level.
type RuntimeLogLevelRequest struct {
	Level       string `json:"level" enum:"debug,info,warn,error"`
	DurationSec int    `json:"duration_sec,omitempty"`
}

// RuntimeLogLevelInput wraps RuntimeLogLevelRequest.
type RuntimeLogLevelInput struct {
	Body RuntimeLogLevelRequest
}

// RuntimeLogLevelBody is the response body for POST /runtime/log-level.
type RuntimeLogLevelBody struct {
	Logging logging.LogStatus `json:"logging"`
}

// RuntimeLogLevelResponse wraps RuntimeLogLevelBody.
type RuntimeLogLevelResponse struct {
	Body RuntimeLogLevelBody
}

func (s *Server) registerSystemRoutes() {
	registerOp(s, huma.Operation{
		OperationID: "getSystemSettings",
		Method:      http.MethodGet,
		Path:        "/system/settings",
		Summary:     "Inspect editable system settings, defaults, marks, and env locks",
		Tags:        []string{"System"},
	}, routeOption{access: accessTokenRead, protected: true}, s.getSystemSettings)

	registerOp(s, huma.Operation{
		OperationID: "patchSystemSettings",
		Method:      http.MethodPatch,
		Path:        "/system/settings",
		Summary:     "Update system settings and hot-apply to runtime",
		Tags:        []string{"System"},
	}, routeOption{access: accessSessionOnly}, s.patchSystemSettings)

	registerOp(s, huma.Operation{
		OperationID: "getSystemOverview",
		Method:      http.MethodGet,
		Path:        "/system/overview",
		Summary:     "Inspect system runtime, storage, and maintenance overview",
		Tags:        []string{"System"},
	}, routeOption{access: accessTokenRead, protected: true}, s.getSystemOverview)

	registerOp(s, huma.Operation{
		OperationID: "runMaintenanceCleanup",
		Method:      http.MethodPost,
		Path:        "/system/maintenance/cleanup",
		Summary:     "Execute a system maintenance or cleanup action",
		Tags:        []string{"System"},
	}, routeOption{access: accessSessionOnly}, s.runMaintenanceCleanup)

	registerOp(s, huma.Operation{
		OperationID: "setRuntimeLogLevel",
		Method:      http.MethodPost,
		Path:        "/runtime/log-level",
		Summary:     "Dynamically adjust the runtime log level",
		Tags:        []string{"System"},
	}, routeOption{access: accessSessionOnly}, s.setRuntimeLogLevel)
}

func (s *Server) getSystemSettings(ctx context.Context, _ *struct{}) (*SystemSettingsResponse, error) {
	edit, err := s.store.GetSystemSettingsForEdit(ctx)
	if err != nil {
		return nil, err
	}
	locks := s.envLocksSnapshot()
	if locks == nil {
		locks = map[string]string{}
	}
	return &SystemSettingsResponse{Body: SystemSettingsBody{
		Item:           edit.Item,
		Defaults:       edit.Defaults,
		Marks:          edit.Marks,
		EnvLocks:       locks,
		RetentionState: edit.RetentionState,
	}}, nil
}

func (s *Server) patchSystemSettings(ctx context.Context, input *SystemSettingsPatchInput) (*SystemSettingsPatchResponse, error) {
	auth, _ := adminAuthFromContext(ctx)
	patch := input.Body
	locks := s.envLocksSnapshot()
	if locks == nil {
		locks = map[string]string{}
	}
	edit, err := s.store.UpdateSystemSettings(ctx, patch, locks, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	if s.runtime != nil {
		s.runtime.ApplySystemSettings(edit.Item)
		if patch.Observation != nil {
			s.runtime.WakeObservationTrim()
		}
	}
	groups := make([]string, 0, 5)
	if patch.Observation != nil {
		groups = append(groups, "observation")
	}
	if patch.Cleanup != nil {
		groups = append(groups, "cleanup")
	}
	if patch.Catalog != nil {
		groups = append(groups, "catalog")
	}
	if patch.Health != nil {
		groups = append(groups, "health")
	}
	if patch.Lifetimes != nil {
		groups = append(groups, "lifetimes")
	}
	logging.FromContext(ctx).Info("management.system_settings.updated",
		"account_id", auth.AccountID,
		"groups", strings.Join(groups, ","),
	)
	return &SystemSettingsPatchResponse{Body: SystemSettingsPatchBody{
		Item:           edit.Item,
		Defaults:       edit.Defaults,
		Marks:          edit.Marks,
		EnvLocks:       locks,
		RetentionState: edit.RetentionState,
		Result:         saved(gateway.Applied),
	}}, nil
}

func (s *Server) getSystemOverview(ctx context.Context, _ *struct{}) (*SystemOverviewResponse, error) {
	auth, _ := adminAuthFromContext(ctx)
	now := time.Now().UTC()
	storage, err := s.store.StorageOverview(ctx, now)
	if err != nil {
		return nil, err
	}

	version, commit, buildDate := s.buildInfo()
	var startedAt time.Time
	var obsQueue gateway.ObservationQueueStats
	var mem gateway.MemoryOverview
	var maint gateway.MaintenanceStats
	if s.runtime != nil {
		startedAt = s.runtime.StartedAt()
		obsQueue = s.runtime.ObservationQueueStats()
		mem = s.runtime.MemoryOverview()
		maint = s.runtime.MaintenanceStats()
	}
	if startedAt.IsZero() {
		startedAt = now
	}
	uptimeSec := max(int64(0), int64(now.Sub(startedAt).Seconds()))

	if auth.IsToken() {
		mem.ActiveSessions = s.ActiveSessionCount(now)
	} else {
		mem.ActiveSessions = s.activeSessionCountReadLocked(now)
	}
	mem.MaxSessions = maxSessions

	logStatus := logging.LogStatus{
		CurrentLevel: logging.LevelName(slog.LevelInfo),
		StartupLevel: logging.LevelName(slog.LevelInfo),
		Format:       logging.FormatText,
		AddSource:    false,
	}
	if ctrl := s.getLogController(); ctrl != nil {
		logStatus = ctrl.Status()
	}

	return &SystemOverviewResponse{Body: SystemOverviewBody{
		Runtime: SystemRuntimeOverview{
			Version:          version,
			Commit:           commit,
			BuildDate:        buildDate,
			StartedAt:        startedAt,
			UptimeSec:        uptimeSec,
			GoVersion:        goruntime.Version(),
			DBEngine:         s.store.Engine(),
			Logging:          logStatus,
			ObservationQueue: obsQueue,
			Memory:           mem,
		},
		Storage:     storage,
		Maintenance: maint,
	}}, nil
}

func (s *Server) runMaintenanceCleanup(ctx context.Context, input *MaintenanceCleanupInput) (*MaintenanceCleanupResponse, error) {
	auth, _ := adminAuthFromContext(ctx)
	action := input.Body.Action
	now := time.Now().UTC()
	logger := logging.FromContext(ctx)

	switch action {
	case "observations_trim":
		if err := s.store.DeliverAdmin(ctx, auth, func(database.AdminAccount) error { return nil }); err != nil {
			return nil, err
		}
		var err error
		if s.runtime != nil {
			err = s.runtime.TriggerObservationTrim(ctx)
		} else {
			err = s.store.TrimObservations(database.WithoutAdminAuthorization(ctx), now)
		}
		if err != nil {
			return nil, err
		}
		logger.Info("management.maintenance.executed",
			"account_id", auth.AccountID,
			"action", action,
			"completed", true,
		)
		return &MaintenanceCleanupResponse{Body: NewMaintenanceObservationsTrimResult()}, nil

	case "response_bindings":
		deleted, err := s.store.CleanExpiredResponseBindings(ctx, now)
		if err != nil {
			return nil, err
		}
		if s.runtime != nil {
			s.runtime.NoteMaintenanceResult("response_bindings", deleted, nil)
		}
		logger.Info("management.maintenance.executed",
			"account_id", auth.AccountID,
			"action", action,
			"deleted", deleted,
		)
		return &MaintenanceCleanupResponse{Body: NewMaintenanceResponseBindingsResult(deleted)}, nil

	case "admin_tokens":
		deleted, err := s.store.CleanInactiveAdminTokens(ctx, now)
		if err != nil {
			return nil, err
		}
		if s.runtime != nil {
			s.runtime.NoteMaintenanceResult("admin_tokens", deleted, nil)
		}
		logger.Info("management.maintenance.executed",
			"account_id", auth.AccountID,
			"action", action,
			"deleted", deleted,
		)
		return &MaintenanceCleanupResponse{Body: NewMaintenanceAdminTokensResult(deleted)}, nil

	case "catalog_orphans":
		deletedFiles, freedBytes, err := s.store.CleanOrphanCatalogFiles(ctx, 0, now)
		if err != nil {
			return nil, err
		}
		if s.runtime != nil {
			s.runtime.NoteMaintenanceResult("catalog_orphans", deletedFiles, nil)
		}
		logger.Info("management.maintenance.executed",
			"account_id", auth.AccountID,
			"action", action,
			"deleted_files", deletedFiles,
			"freed_bytes", freedBytes,
		)
		return &MaintenanceCleanupResponse{Body: NewMaintenanceCatalogOrphansResult(deletedFiles, freedBytes)}, nil

	case "sqlite_compact":
		res, err := s.store.CompactSQLite(ctx)
		if err != nil {
			return nil, err
		}
		if s.runtime != nil {
			s.runtime.NoteMaintenanceResult("sqlite_compact", 0, nil)
		}
		logger.Info("management.maintenance.executed",
			"account_id", auth.AccountID,
			"action", action,
			"before_bytes", res.BeforeBytes,
			"after_bytes", res.AfterBytes,
			"freed_bytes", res.FreedBytes,
		)
		return &MaintenanceCleanupResponse{Body: NewMaintenanceSQLiteCompactResult(res.BeforeBytes, res.AfterBytes, res.FreedBytes)}, nil

	default:
		return nil, &database.FieldInputError{
			Field: "action",
			Err:   fmt.Errorf("%w: unsupported maintenance action", errInvalidInput),
		}
	}
}

func (s *Server) setRuntimeLogLevel(ctx context.Context, input *RuntimeLogLevelInput) (*RuntimeLogLevelResponse, error) {
	auth, _ := adminAuthFromContext(ctx)
	level, err := logging.ParseLevel(input.Body.Level)
	if err != nil {
		return nil, &database.FieldInputError{
			Field: "level",
			Err:   fmt.Errorf("%w: %v", errInvalidInput, err),
		}
	}
	if input.Body.DurationSec < 0 || (input.Body.DurationSec > 0 && (input.Body.DurationSec < 60 || input.Body.DurationSec > 86400)) {
		return nil, &database.FieldInputError{
			Field: "duration_sec",
			Err:   fmt.Errorf("%w: duration_sec must be 0 or between 60 and 86400", errInvalidInput),
		}
	}
	ctrl := s.getLogController()
	if ctrl == nil {
		return nil, newProblem(http.StatusServiceUnavailable, CodeUnavailable, "runtime log level control is unavailable")
	}
	duration := time.Duration(input.Body.DurationSec) * time.Second
	var status logging.LogStatus
	if err := s.store.DeliverAdmin(ctx, auth, func(database.AdminAccount) error {
		status = ctrl.SetLevel(level, duration)
		return nil
	}); err != nil {
		return nil, err
	}
	attrs := []any{
		"account_id", auth.AccountID,
		"level", status.CurrentLevel,
		"duration_sec", input.Body.DurationSec,
	}
	if status.RevertAt != nil {
		attrs = append(attrs, "revert_at", status.RevertAt.Format(time.RFC3339))
	}
	logging.FromContext(ctx).Info("management.runtime.log_level_changed", attrs...)
	return &RuntimeLogLevelResponse{Body: RuntimeLogLevelBody{Logging: status}}, nil
}
