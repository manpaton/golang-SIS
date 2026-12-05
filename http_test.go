package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func waitForStatus(t *testing.T, handler http.Handler, id int, want Status) Task {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/tasks/%d", id), nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("GET /tasks/%d: want 200, got %d", id, rec.Code)
		}
		var task Task
		if err := json.NewDecoder(rec.Body).Decode(&task); err != nil {
			t.Fatalf("decode task: %v", err)
		}
		if task.Status == want {
			return task
		}
	}
	t.Fatalf("task %d did not reach status %q in time", id, want)
	return Task{}
}

func TestHTTPCreateAndGetAsync(t *testing.T) {
	svc := NewService(PasswordProcessor{})
	svc.Start(2)
	defer svc.Stop()

	handler := NewHTTPHandler(svc)

	body := bytes.NewBufferString(`{"password":"ValidPass123!"}`)
	req := httptest.NewRequest(http.MethodPost, "/tasks", body)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("want 202 Accepted, got %d: %s", rec.Code, rec.Body.String())
	}

	var created createTaskResponse
	if err := json.NewDecoder(rec.Body).Decode(&created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if created.ID <= 0 || created.Status != StatusQueued {
		t.Fatalf("unexpected create response: %+v", created)
	}

	completed := waitForStatus(t, handler, created.ID, StatusCompleted)
	if completed.Result == nil || completed.Result.Length != 13 || !completed.Result.HasDigit || !completed.Result.HasUpper || !completed.Result.HasSymbol {
		t.Fatalf("unexpected result: %+v", completed.Result)
	}
}

func TestHTTPInvalidInputAndMalformedJSON(t *testing.T) {
	svc := NewService(PasswordProcessor{})
	handler := NewHTTPHandler(svc)

	tests := []struct {
		name string
		body string
	}{
		{"malformed json", `{"password":`},
		{"unknown field", `{"pass":"ValidPass123!"}`},
		{"trailing data", `{"password":"ValidPass123!"}{}`},
		{"invalid password", `{"password":"short"}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/tasks", bytes.NewBufferString(tt.body))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Errorf("want 400, got %d: %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestHTTPGetNotFoundAndBadID(t *testing.T) {
	svc := NewService(PasswordProcessor{})
	handler := NewHTTPHandler(svc)

	req := httptest.NewRequest(http.MethodGet, "/tasks/999", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("want 404, got %d", rec.Code)
	}

	reqBad := httptest.NewRequest(http.MethodGet, "/tasks/abc", nil)
	recBad := httptest.NewRecorder()
	handler.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Errorf("want 400, got %d", recBad.Code)
	}
}

func TestHTTPQueueFull(t *testing.T) {
	svc := NewService(PasswordProcessor{})
	// Workers intentionally not started so the bounded queue (size 10) fills up.
	handler := NewHTTPHandler(svc)

	for i := 0; i < 10; i++ {
		req := httptest.NewRequest(http.MethodPost, "/tasks", bytes.NewBufferString(`{"password":"ValidPass123!"}`))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("request %d: want 202, got %d", i, rec.Code)
		}
	}

	req := httptest.NewRequest(http.MethodPost, "/tasks", bytes.NewBufferString(`{"password":"ValidPass123!"}`))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("want 429 Too Many Requests, got %d", rec.Code)
	}
}

func TestHTTPConcurrentRequests(t *testing.T) {
	svc := NewService(PasswordProcessor{})
	svc.Start(4)
	defer svc.Stop()

	handler := NewHTTPHandler(svc)

	const total = 10
	var wg sync.WaitGroup
	wg.Add(total)

	for i := 0; i < total; i++ {
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/tasks", bytes.NewBufferString(`{"password":"Concurrent123!"}`))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusAccepted {
				t.Errorf("want 202, got %d", rec.Code)
				return
			}
			var created createTaskResponse
			if err := json.NewDecoder(rec.Body).Decode(&created); err != nil {
				t.Errorf("decode error: %v", err)
				return
			}
			waitForStatus(t, handler, created.ID, StatusCompleted)
		}()
	}

	wg.Wait()
}

func TestContextCancellation(t *testing.T) {
	proc := &blockingProcessor{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	svc := NewService(proc)
	task, err := svc.Create("ValidPass123!")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- svc.ProcessContext(ctx, task.ID)
	}()

	<-proc.started
	cancel()

	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}

	got, _ := svc.Get(task.ID)
	if got.Status != StatusCanceled {
		t.Errorf("want status canceled, got %s", got.Status)
	}
}

func TestTaskTimeoutInWorkerPool(t *testing.T) {
	proc := &blockingProcessor{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	svc := NewService(proc)
	svc.SetTaskTimeout(50 * time.Millisecond)
	svc.Start(1)
	defer svc.Stop()

	handler := NewHTTPHandler(svc)
	req := httptest.NewRequest(http.MethodPost, "/tasks", bytes.NewBufferString(`{"password":"ValidPass123!"}`))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	var created createTaskResponse
	_ = json.NewDecoder(rec.Body).Decode(&created)

	<-proc.started
	failed := waitForStatus(t, handler, created.ID, StatusFailed)
	if failed.Error == "" {
		t.Error("expected timeout error message on task")
	}
}

func TestGracefulShutdownAndRejectAfterShutdown(t *testing.T) {
	proc := &blockingProcessor{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	svc := NewService(proc)
	svc.Start(1)

	handler := NewHTTPHandler(svc)

	req := httptest.NewRequest(http.MethodPost, "/tasks", bytes.NewBufferString(`{"password":"ValidPass123!"}`))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	var created createTaskResponse
	_ = json.NewDecoder(rec.Body).Decode(&created)

	<-proc.started

	shutdownErrCh := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		shutdownErrCh <- svc.Shutdown(ctx)
	}()

	// Wait until service stops accepting new submissions.
	deadline := time.Now().Add(time.Second)
	rejected := false
	for time.Now().Before(deadline) {
		req2 := httptest.NewRequest(http.MethodPost, "/tasks", bytes.NewBufferString(`{"password":"ValidPass123!"}`))
		rec2 := httptest.NewRecorder()
		handler.ServeHTTP(rec2, req2)
		if rec2.Code == http.StatusServiceUnavailable {
			rejected = true
			break
		}
	}
	if !rejected {
		t.Fatal("expected 503 Service Unavailable after shutdown begins")
	}

	close(proc.release)
	if err := <-shutdownErrCh; err != nil {
		t.Fatalf("unexpected shutdown error: %v", err)
	}

	got, _ := svc.Get(created.ID)
	if got.Status != StatusCompleted {
		t.Errorf("want in-flight task completed on graceful shutdown, got %s", got.Status)
	}
}

func TestShutdownTimeout(t *testing.T) {
	proc := &blockingProcessor{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	svc := NewService(proc)
	svc.Start(1)

	task, _ := svc.Create("ValidPass123!")
	_ = svc.Submit(task.ID)
	<-proc.started

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	err := svc.Shutdown(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want context.DeadlineExceeded, got %v", err)
	}

	got, _ := svc.Get(task.ID)
	if got.Status != StatusCanceled {
		t.Errorf("want task canceled after forced shutdown, got %s", got.Status)
	}
}
