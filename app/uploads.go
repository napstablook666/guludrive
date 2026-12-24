package app

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/emersion/go-webdav"

	"guludrive/core"
)

func (s *Server) beginUpload(ctx context.Context, p string, size int64, contentType string, conditions webdav.CreateOptions) (core.UploadTask, error) {
	p, err := core.NormalizePath(p)
	if err != nil || p == "/" || path.Dir(p) == "/" || size < 0 {
		return core.UploadTask{}, core.ErrInvalid
	}
	if size > s.maxFile {
		return core.UploadTask{}, &http.MaxBytesError{Limit: s.maxFile}
	}
	entry, exists, err := s.stat(ctx, p)
	if err == nil {
		err = checkConditions(entry, exists, conditions)
	}
	if err != nil {
		return core.UploadTask{}, err
	}
	if exists && entry.IsDir {
		return core.UploadTask{}, core.ErrIsDir
	}
	if contentType != "" {
		if _, _, err = mime.ParseMediaType(contentType); err != nil {
			return core.UploadTask{}, core.ErrInvalid
		}
	}
	options := core.WriteOptions{ExpectedLength: size, ContentType: contentType, IfNoneMatch: !exists}
	if exists {
		options.ExpectedID, options.ExpectedVersion = &entry.ID, &entry.Version
	}
	service, ok := s.fs.(core.UploadSessionStore)
	if !ok {
		return core.UploadTask{}, core.ErrUnsupported
	}
	return service.BeginUpload(ctx, p, options)
}

func (s *Server) createUploadAPI(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Path        string `json:"path"`
		Size        int64  `json:"size"`
		ContentType string `json:"content_type"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	conditions, err := requestConditions(r)
	if err != nil {
		apiFailure(w, err)
		return
	}
	task, err := s.beginUpload(r.Context(), request.Path, request.Size, request.ContentType, conditions)
	if err != nil {
		apiFailure(w, err)
		return
	}
	w.Header().Set("Location", "/api/uploads/"+task.ID)
	setUploadHeaders(w, task)
	writeJSON(w, http.StatusCreated, task)
}

func (s *Server) uploadAPI(w http.ResponseWriter, r *http.Request) {
	service, ok := s.fs.(core.UploadSessionStore)
	if !ok {
		apiFailure(w, core.ErrUnsupported)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/uploads/")
	id, action, hasAction := strings.Cut(rest, "/")
	if id == "" || (hasAction && (action == "" || strings.Contains(action, "/"))) {
		httpError(w, r, http.StatusNotFound)
		return
	}
	if hasAction {
		if action != "complete" || r.Method != http.MethodPost {
			httpError(w, r, http.StatusNotFound)
			return
		}
		task, err := service.CompleteUpload(r.Context(), id)
		if err != nil {
			apiFailure(w, err)
			return
		}
		setUploadHeaders(w, task)
		writeJSON(w, http.StatusAccepted, task)
		return
	}
	switch r.Method {
	case http.MethodGet:
		task, err := service.GetUpload(r.Context(), id)
		if err != nil {
			apiFailure(w, err)
			return
		}
		setUploadHeaders(w, task)
		writeJSON(w, http.StatusOK, task)
	case http.MethodHead:
		task, err := service.GetUpload(r.Context(), id)
		if err != nil {
			apiFailure(w, err)
			return
		}
		setUploadHeaders(w, task)
		w.WriteHeader(http.StatusOK)
	case http.MethodPatch:
		if r.ContentLength < 0 {
			httpError(w, r, http.StatusLengthRequired)
			return
		}
		if len(r.Header.Values("Upload-Offset")) != 1 || r.ContentLength <= 0 {
			httpError(w, r, http.StatusBadRequest)
			return
		}
		if r.ContentLength > core.MaxUploadChunkSize {
			httpError(w, r, http.StatusRequestEntityTooLarge)
			return
		}
		offset, err := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
		if err != nil || offset < 0 {
			apiFailure(w, core.ErrInvalid)
			return
		}
		task, err := service.AppendUpload(r.Context(), id, offset, r.ContentLength, r.Body)
		if errors.Is(err, core.ErrPrecondition) {
			task, _ = service.GetUpload(r.Context(), id)
		}
		if task.ID != "" {
			setUploadHeaders(w, task)
		}
		if err != nil {
			apiFailure(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case http.MethodDelete:
		if err := service.CancelUpload(r.Context(), id); err != nil {
			apiFailure(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		httpError(w, r, http.StatusMethodNotAllowed)
	}
}

func setUploadHeaders(w http.ResponseWriter, task core.UploadTask) {
	w.Header().Set("Upload-Job", "/api/uploads/"+task.ID)
	w.Header().Set("Upload-Offset", strconv.FormatInt(task.Offset, 10))
	w.Header().Set("Upload-Length", strconv.FormatInt(task.Size, 10))
	w.Header().Set("Upload-State", task.State)
}
