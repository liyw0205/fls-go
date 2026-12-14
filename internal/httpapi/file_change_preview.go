package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"

	"fls-go/internal/files"
	"fls-go/internal/tasks"
	"github.com/go-chi/chi/v5"
)

type scriptChangePreview struct {
	Action             string                     `json:"action"`
	Destination        string                     `json:"destination"`
	DestinationVersion string                     `json:"destination_version"`
	Snapshot           files.ChangeSnapshot       `json:"snapshot"`
	References         tasks.FileReferencePreview `json:"references"`
	Version            string                     `json:"version"`
}

func registerFileChangePreview(router chi.Router, service *files.Service, taskService *tasks.Service) {
	router.Get("/api/v1/tasks/file-references/preview", func(w http.ResponseWriter, r *http.Request) {
		if !fileReadSession(w, r) {
			return
		}
		values, ok := fileQuery(w, r, "source_path", "destination_path")
		if !ok {
			return
		}
		source, destination := values.Get("source_path"), values.Get("destination_path")
		if !files.ValidPath(source) || !files.ValidPath(destination) || files.PathsOverlap(source, destination) {
			apiError(w, 400, "invalid_request", "Invalid file reference preview")
			return
		}
		result, err := taskService.PreviewFileReferences(r.Context(), service, source, destination)
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": result})
	})
	router.Get("/api/v1/scripts/change-preview", func(w http.ResponseWriter, r *http.Request) {
		if !fileReadSession(w, r) {
			return
		}
		values, ok := fileQuery(w, r, "action", "path", "destination")
		if !ok {
			return
		}
		action, name, destination := values.Get("action"), values.Get("path"), values.Get("destination")
		if !files.ValidPath(name) || action != "rename" && action != "delete" || action == "rename" && (!files.ValidPath(destination) || files.PathsOverlap(name, destination)) || action == "delete" && values.Has("destination") {
			apiError(w, 400, "invalid_request", "Invalid file change preview")
			return
		}
		result := scriptChangePreview{Action: action, Destination: destination}
		var err error
		if action == "rename" {
			result.DestinationVersion, err = service.InspectDestination(r.Context(), destination)
			if err != nil {
				if errors.Is(err, files.ErrTargetExists) {
					apiError(w, 409, "target_exists", "Script target already exists")
				} else {
					fileError(w, err)
				}
				return
			}
		}
		result.Snapshot, err = service.InspectChange(r.Context(), name)
		if err != nil {
			fileError(w, err)
			return
		}
		result.References, err = taskService.PreviewFileReferences(r.Context(), service, name, destination)
		if err != nil {
			businessError(w, err)
			return
		}
		data, err := json.Marshal(result)
		if err != nil {
			businessError(w, err)
			return
		}
		hash := sha256.Sum256(data)
		result.Version = hex.EncodeToString(hash[:])
		writeJSON(w, 200, map[string]any{"ok": true, "data": result})
	})
}
