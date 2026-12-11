package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/scheduler"
	"github.com/go-chi/chi/v5"
)

func schedulerReloadIntent(expectedRevision uint64) operations.Intent {
	options, _ := json.Marshal(map[string]uint64{"expected_config_revision": expectedRevision})
	return operations.Intent{Kind: "scheduler.reload", ResourceType: "scheduler", Options: options}
}

func registerScheduler(router chi.Router, service *scheduler.Runtime, jobService *jobs.Service) {
	if service == nil {
		return
	}
	router.Get("/api/v1/scheduler", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": service.Snapshot()})
	})
	if jobService == nil {
		return
	}
	router.Post("/api/v1/scheduler/reload", func(w http.ResponseWriter, r *http.Request) {
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			Expected *uint64 `json:"expected_config_revision"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		if input.Expected == nil {
			apiError(w, http.StatusBadRequest, "invalid_request", "Expected scheduler revision is required")
			return
		}
		request.Intent = schedulerReloadIntent(*input.Expected)
		result, err := jobService.Submit(r.Context(), request)
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "request_id": request.RequestID, "data": result})
	})
}

// SchedulerReloadHandler is registered by the application before workers
// start; Runtime owns the plan while this package owns the job payload.
func SchedulerReloadHandler(service *scheduler.Runtime) jobs.Handler {
	return func(ctx context.Context, job jobs.Job, _ jobs.Progress) (operations.Change, error) {
		expected, err := decodeSchedulerReloadRevision(job.Input)
		if err != nil {
			return operations.Change{State: "failed", Code: "invalid_request", Message: "Invalid scheduler reload input"}, nil
		}
		if err := service.ReloadExpected(ctx, expected); err != nil {
			if errors.Is(err, scheduler.ErrStaleRevision) {
				return operations.Change{State: "failed", Code: "stale_revision", Message: "Scheduler plan revision changed", Result: schedulerSnapshotJSON(service.Snapshot())}, nil
			}
			return operations.Change{State: "failed", Code: "scheduler_reload_failed", Message: "Scheduler reload failed", Result: schedulerSnapshotJSON(service.Snapshot())}, nil
		}
		return operations.Change{State: "succeeded", Result: schedulerSnapshotJSON(service.Snapshot())}, nil
	}
}

func decodeSchedulerReloadRevision(data []byte) (uint64, error) {
	var input struct {
		Expected *uint64 `json:"expected_config_revision"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		return 0, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return 0, errors.New("scheduler reload input must contain one JSON value")
	}
	if input.Expected == nil {
		return 0, errors.New("expected scheduler revision is required")
	}
	return *input.Expected, nil
}

func schedulerSnapshotJSON(value scheduler.Snapshot) json.RawMessage {
	data, _ := json.Marshal(value)
	return data
}
