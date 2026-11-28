// Package lifecycle provides a small context-based owner for process
// background tasks. Components keep their own domain state; the supervisor
// only owns cancellation, panic isolation and bounded shutdown waiting.
package lifecycle

import (
	"context"
	"log"
	"sync"
)

type Supervisor struct {
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	stop   sync.Once
}

func New(parent context.Context) *Supervisor {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	return &Supervisor{ctx: ctx, cancel: cancel}
}

func (s *Supervisor) Context() context.Context { return s.ctx }

func (s *Supervisor) Go(name string, task func(context.Context)) {
	if s == nil || task == nil {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			if recovered := recover(); recovered != nil {
				log.Printf("[生命周期] 后台任务 %s panic 已恢复: %v", name, recovered)
			}
		}()
		task(s.ctx)
	}()
}

func (s *Supervisor) Stop() {
	if s == nil {
		return
	}
	s.stop.Do(s.cancel)
}

func (s *Supervisor) Wait() {
	if s == nil {
		return
	}
	s.wg.Wait()
}
