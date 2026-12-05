package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
)

type createTaskRequest struct {
	Password string `json:"password"`
}

type createTaskResponse struct {
	ID     int    `json:"id"`
	Status Status `json:"status"`
}

type errorResponse struct {
	Error string `json:"error"`
}

func NewHTTPHandler(svc *Service) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /tasks", handleCreateTask(svc))
	mux.HandleFunc("GET /tasks/{id}", handleGetTask(svc))
	return mux
}

func handleCreateTask(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req createTaskRequest
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: "invalid JSON body"})
			return
		}
		if err := dec.Decode(&struct{}{}); err != io.EOF {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: "unexpected trailing data"})
			return
		}

		task, err := svc.Create(req.Password)
		if err != nil {
			if errors.Is(err, ErrInvalidInput) {
				writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
				return
			}
			writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "internal error"})
			return
		}

		if err := svc.Submit(task.ID); err != nil {
			switch {
			case errors.Is(err, ErrQueueFull):
				writeJSON(w, http.StatusTooManyRequests, errorResponse{Error: err.Error()})
			case errors.Is(err, ErrStopped):
				writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: err.Error()})
			default:
				writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "internal error"})
			}
			return
		}

		writeJSON(w, http.StatusAccepted, createTaskResponse{
			ID:     task.ID,
			Status: StatusQueued,
		})
	}
}

func handleGetTask(svc *Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		idStr := r.PathValue("id")
		id, err := strconv.Atoi(idStr)
		if err != nil || id <= 0 {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: "invalid task id"})
			return
		}

		task, err := svc.Get(id)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				writeJSON(w, http.StatusNotFound, errorResponse{Error: err.Error()})
				return
			}
			writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "internal error"})
			return
		}

		writeJSON(w, http.StatusOK, task)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
