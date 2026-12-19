package management

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	goruntime "runtime"
	"strings"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
)

type systemSettingsResponse struct {
	Item           database.SystemSettings            `json:"item"`
	Defaults       database.SystemSettings            `json:"defaults"`
	Marks          database.SystemSettingsMarks       `json:"marks"`
	EnvLocks       map[string]string                  `json:"env_locks"`
	RetentionState database.ObservationRetentionState `json:"retention_state"`
}

type systemSettingsPatchResponse struct {
	Item           database.SystemSettings            `json:"item"`
	Defaults       database.SystemSettings            `json:"defaults"`
	Marks          database.SystemSettingsMarks       `json:"marks"`
	EnvLocks       map[string]string                  `json:"env_locks"`
	RetentionState database.ObservationRetentionState `json:"retention_state"`
	Result         operationResult                    `json:"result"`
}

type systemRuntimeOverview struct {
	Version          string                        `json:"version"`
	Commit           string                        `json:"commit"`
	BuildDate        string                        `json:"build_date"`
	StartedAt        time.Time                     `json:"started_at"`
	UptimeSec        int64                         `json:"uptime_sec"`
	GoVersion        string                        `json:"go_version"`
	DBEngine         string                        `json:"db_engine"`
	Logging          logging.LogStatus             `json:"logging"`
	ObservationQueue gateway.ObservationQueueStats `json:"observation_queue"`
	Memory           gateway.MemoryOverview        `json:"memory"`
}

type systemOverviewResponse struct {
	Runtime     systemRuntimeOverview    `json:"runtime"`
	Storage     database.StorageOverview `json:"storage"`
	Maintenance gateway.MaintenanceStats `json:"maintenance"`
}

func (s *Server) getSystemSettings(req *http.Request) response {
	edit, err := s.store.GetSystemSettingsForEdit(req.Context())
	if err != nil {
		return response{err: err}
	}
	return readResult(systemSettingsResponse{
		Item:           edit.Item,
		Defaults:       edit.Defaults,
		Marks:          edit.Marks,
		EnvLocks:       s.envLocksSnapshot(),
		RetentionState: edit.RetentionState,
	}, nil)
}

func (s *Server) patchSystemSettings(w http.ResponseWriter, req *http.Request, auth database.AdminAuthorization) response {
	var patch database.SystemSettingsPatch
	if err := decode(w, req, &patch); err != nil {
		return response{err: err}
	}
	locks := s.envLocksSnapshot()
	edit, err := s.store.UpdateSystemSettings(req.Context(), patch, locks, time.Now().UTC())
	if err != nil {
		return response{err: err}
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
	logging.FromContext(req.Context()).Info("management.system_settings.updated",
		"account_id", auth.AccountID,
		"groups", strings.Join(groups, ","),
	)
	return writeResult(http.StatusOK, systemSettingsPatchResponse{
		Item:           edit.Item,
		Defaults:       edit.Defaults,
		Marks:          edit.Marks,
		EnvLocks:       locks,
		RetentionState: edit.RetentionState,
		Result:         saved(gateway.Applied),
	}, nil)
}

func (s *Server) getSystemOverview(req *http.Request, auth database.AdminAuthorization) response {
	now := time.Now().UTC()
	storage, err := s.store.StorageOverview(req.Context(), now)
	if err != nil {
		return response{err: err}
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

	return readResult(systemOverviewResponse{
		Runtime: systemRuntimeOverview{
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
	}, nil)
}

func (s *Server) runMaintenanceCleanup(w http.ResponseWriter, req *http.Request, auth database.AdminAuthorization) response {
	var input struct {
		Action string `json:"action"`
	}
	if err := decode(w, req, &input); err != nil {
		return response{err: err}
	}
	ctx := req.Context()
	now := time.Now().UTC()
	logger := logging.FromContext(ctx)

	switch input.Action {
	case "observations_trim":
		if err := s.store.DeliverAdmin(ctx, auth, func(database.AdminAccount) error { return nil }); err != nil {
			return response{err: err}
		}
		var err error
		if s.runtime != nil {
			err = s.runtime.TriggerObservationTrim(ctx)
		} else {
			err = s.store.TrimObservations(database.WithoutAdminAuthorization(ctx), now)
		}
		if err != nil {
			return response{err: err}
		}
		logger.Info("management.maintenance.executed",
			"account_id", auth.AccountID,
			"action", input.Action,
			"completed", true,
		)
		return writeResult(http.StatusOK, map[string]any{
			"action":    input.Action,
			"completed": true,
		}, nil)

	case "response_bindings":
		deleted, err := s.store.CleanExpiredResponseBindings(ctx, now)
		if err != nil {
			return response{err: err}
		}
		if s.runtime != nil {
			s.runtime.NoteMaintenanceResult("response_bindings", deleted, nil)
		}
		logger.Info("management.maintenance.executed",
			"account_id", auth.AccountID,
			"action", input.Action,
			"deleted", deleted,
		)
		return writeResult(http.StatusOK, map[string]any{
			"action":  input.Action,
			"deleted": deleted,
		}, nil)

	case "admin_tokens":
		deleted, err := s.store.CleanInactiveAdminTokens(ctx, now)
		if err != nil {
			return response{err: err}
		}
		if s.runtime != nil {
			s.runtime.NoteMaintenanceResult("admin_tokens", deleted, nil)
		}
		logger.Info("management.maintenance.executed",
			"account_id", auth.AccountID,
			"action", input.Action,
			"deleted", deleted,
		)
		return writeResult(http.StatusOK, map[string]any{
			"action":  input.Action,
			"deleted": deleted,
		}, nil)

	case "catalog_orphans":
		deletedFiles, freedBytes, err := s.store.CleanOrphanCatalogFiles(ctx, 0, now)
		if err != nil {
			return response{err: err}
		}
		if s.runtime != nil {
			s.runtime.NoteMaintenanceResult("catalog_orphans", deletedFiles, nil)
		}
		logger.Info("management.maintenance.executed",
			"account_id", auth.AccountID,
			"action", input.Action,
			"deleted_files", deletedFiles,
			"freed_bytes", freedBytes,
		)
		return writeResult(http.StatusOK, map[string]any{
			"action":        input.Action,
			"deleted_files": deletedFiles,
			"freed_bytes":   freedBytes,
		}, nil)

	case "sqlite_compact":
		res, err := s.store.CompactSQLite(ctx)
		if err != nil {
			return response{err: err}
		}
		if s.runtime != nil {
			s.runtime.NoteMaintenanceResult("sqlite_compact", 0, nil)
		}
		logger.Info("management.maintenance.executed",
			"account_id", auth.AccountID,
			"action", input.Action,
			"before_bytes", res.BeforeBytes,
			"after_bytes", res.AfterBytes,
			"freed_bytes", res.FreedBytes,
		)
		return writeResult(http.StatusOK, map[string]any{
			"action":       input.Action,
			"before_bytes": res.BeforeBytes,
			"after_bytes":  res.AfterBytes,
			"freed_bytes":  res.FreedBytes,
		}, nil)

	default:
		return response{err: &database.FieldInputError{
			Field: "action",
			Err:   fmt.Errorf("%w: unsupported maintenance action", errInvalidInput),
		}}
	}
}

func (s *Server) setRuntimeLogLevel(w http.ResponseWriter, req *http.Request, auth database.AdminAuthorization) response {
	var input struct {
		Level       string `json:"level"`
		DurationSec int    `json:"duration_sec"`
	}
	if err := decode(w, req, &input); err != nil {
		return response{err: err}
	}
	level, err := logging.ParseLevel(input.Level)
	if err != nil {
		return response{err: &database.FieldInputError{
			Field: "level",
			Err:   fmt.Errorf("%w: %v", errInvalidInput, err),
		}}
	}
	if input.DurationSec < 0 || (input.DurationSec > 0 && (input.DurationSec < 60 || input.DurationSec > 86400)) {
		return response{err: &database.FieldInputError{
			Field: "duration_sec",
			Err:   fmt.Errorf("%w: duration_sec must be 0 or between 60 and 86400", errInvalidInput),
		}}
	}
	ctrl := s.getLogController()
	if ctrl == nil {
		return response{err: errors.New("runtime log controller is not available")}
	}
	duration := time.Duration(input.DurationSec) * time.Second
	var status logging.LogStatus
	err = s.store.DeliverAdmin(req.Context(), auth, func(database.AdminAccount) error {
		status = ctrl.SetLevel(level, duration)
		return nil
	})
	if err != nil {
		return response{err: err}
	}
	attrs := []any{
		"account_id", auth.AccountID,
		"level", status.CurrentLevel,
		"duration_sec", input.DurationSec,
	}
	if status.RevertAt != nil {
		attrs = append(attrs, "revert_at", status.RevertAt.Format(time.RFC3339))
	}
	logging.FromContext(req.Context()).Info("management.runtime.log_level_changed", attrs...)
	return writeResult(http.StatusOK, map[string]any{"logging": status}, nil)
}
