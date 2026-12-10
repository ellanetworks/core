// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package upflink

import (
	"context"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/ellanetworks/core/internal/logger"
	"go.uber.org/zap"
)

type WorkerAddress struct{ Name, Pin, Address string }

type Supervisor struct {
	ctx     context.Context
	run     func(context.Context, WorkerAddress) error
	initial time.Duration
	limit   time.Duration
	setMu   sync.Mutex
	mu      sync.Mutex
	workers map[string]*supervised
}

type supervised struct {
	w      WorkerAddress
	cancel context.CancelFunc
	done   chan struct{}
}

func NewSupervisor(ctx context.Context, run func(context.Context, WorkerAddress) error) *Supervisor {
	return &Supervisor{ctx: ctx, run: run, initial: time.Second, limit: 30 * time.Second, workers: map[string]*supervised{}}
}

func (s *Supervisor) Set(desired []WorkerAddress) {
	s.setMu.Lock()
	defer s.setMu.Unlock()

	want := make(map[string]WorkerAddress, len(desired))
	for _, w := range desired {
		want[w.Name] = w
	}

	var stopping []*supervised

	s.mu.Lock()
	for name, cur := range s.workers {
		if w, ok := want[name]; !ok || w != cur.w {
			cur.cancel()
			stopping = append(stopping, cur)

			delete(s.workers, name)
		}
	}
	s.mu.Unlock()

	for _, cur := range stopping {
		<-cur.done
	}

	if s.ctx.Err() != nil {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for name, w := range want {
		if s.workers[name] != nil {
			continue
		}

		ctx, cancel := context.WithCancel(s.ctx)
		sup := &supervised{w: w, cancel: cancel, done: make(chan struct{})}
		s.workers[name] = sup

		go func() {
			defer close(sup.done)

			s.loop(ctx, w)
		}()
	}
}

func (s *Supervisor) Close() {
	s.Set(nil)
}

func (s *Supervisor) loop(ctx context.Context, w WorkerAddress) {
	delay := s.initial

	for ctx.Err() == nil {
		started := time.Now()
		err := s.run(ctx, w)

		if ctx.Err() != nil {
			return
		}

		if time.Since(started) > s.limit {
			delay = s.initial
		}

		logger.SmfLog.Warn("UPF control connection lost; retrying", zap.String("upf", w.Name), zap.String("address", w.Address), zap.Duration("retry_in", delay), zap.Error(err))

		wait := delay/2 + rand.N(delay/2+1) // #nosec G404 -- Randomness is used only for reconnect jitter.

		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}

		delay = min(2*delay, s.limit)
	}
}
