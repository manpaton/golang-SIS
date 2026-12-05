package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

const DefaultTaskTimeout = 5 * time.Second

type Service struct {
	tasks     map[int]*Task
	nextID    int
	processor Processor
	mu        sync.RWMutex

	queue       chan int
	wg          sync.WaitGroup
	stopped     bool
	taskTimeout time.Duration

	baseCtx    context.Context
	baseCancel context.CancelFunc
}

func NewService(p Processor) *Service {
	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &Service{
		tasks:       make(map[int]*Task),
		nextID:      1,
		processor:   p,
		queue:       make(chan int, 10),
		taskTimeout: DefaultTaskTimeout,
		baseCtx:     baseCtx,
		baseCancel:  baseCancel,
	}
}

func (s *Service) SetTaskTimeout(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.taskTimeout = d
}

func (s *Service) Create(password string) (*Task, error) {
	if err := ValidatePassword(password); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t := &Task{
		ID:       s.nextID,
		Password: password,
		Status:   StatusPending,
	}
	s.tasks[t.ID] = t
	s.nextID++

	return t, nil
}

func (s *Service) Get(id int) (*Task, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	t, ok := s.tasks[id]
	if !ok {
		return nil, fmt.Errorf("%w: id %d", ErrNotFound, id)
	}
	cp := *t
	return &cp, nil
}

func (s *Service) process(ctx context.Context, id int, from Status) error {
	s.mu.Lock()
	t, ok := s.tasks[id]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("%w: id %d", ErrNotFound, id)
	}
	if t.Status != from {
		s.mu.Unlock()
		return fmt.Errorf("%w: cannot process task in status %q", ErrInvalidTransition, t.Status)
	}
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.Canceled) {
			t.Status = StatusCanceled
		} else {
			t.Status = StatusFailed
		}
		t.Error = err.Error()
		s.mu.Unlock()
		return err
	}
	t.Status = StatusProcessing
	password := t.Password
	s.mu.Unlock()

	result, err := s.processor.Process(ctx, password)

	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		switch {
		case errors.Is(err, context.Canceled):
			t.Status = StatusCanceled
			t.Error = err.Error()
		case errors.Is(err, context.DeadlineExceeded):
			t.Status = StatusFailed
			t.Error = err.Error()
		default:
			t.Status = StatusPending
			t.Error = err.Error()
		}
		return err
	}
	t.Result = &result
	t.Status = StatusCompleted
	t.Error = ""
	return nil
}

func (s *Service) Process(id int) error {
	return s.ProcessContext(context.Background(), id)
}

func (s *Service) ProcessContext(ctx context.Context, id int) error {
	return s.process(ctx, id, StatusPending)
}

func (s *Service) Start(workers int) {
	for i := 0; i < workers; i++ {
		s.wg.Add(1)

		go func() {
			defer s.wg.Done()
			for id := range s.queue {
				s.mu.RLock()
				timeout := s.taskTimeout
				s.mu.RUnlock()

				taskCtx, cancel := context.WithTimeout(s.baseCtx, timeout)
				_ = s.process(taskCtx, id, StatusQueued)
				cancel()
			}
		}()
	}
}

func (s *Service) Submit(id int) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.stopped {
		return ErrStopped
	}

	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("%w: id %d", ErrNotFound, id)
	}

	if t.Status != StatusPending {
		return fmt.Errorf("%w: cannot submit task in status %q", ErrInvalidTransition, t.Status)
	}

	select {
	case s.queue <- id:
		t.Status = StatusQueued
		return nil
	default:
		return ErrQueueFull
	}
}

func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	if !s.stopped {
		s.stopped = true
		close(s.queue)
	}
	s.mu.Unlock()

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		s.baseCancel()
		return nil
	case <-ctx.Done():
		s.baseCancel()
		<-done
		return ctx.Err()
	}
}

func (s *Service) Stop() {
	_ = s.Shutdown(context.Background())
}
