package main

import (
	"context"
	"log"
	"sync"
	"time"
)

// maxParallelJobs is the most jobs this agent runs at once, whatever the Hub hands it. The Hub sets the real
// limit per node (from its hardware, changeable on the node's page); this is only a ceiling.
const maxParallelJobs = 8

// jobSlots counts the jobs running on this agent. A restart (after an update) and an uninstall drain it first: no
// new jobs are claimed and the running ones finish, so none is cut off and loses its result.
type jobSlots struct {
	mu       sync.Mutex
	active   int
	draining int // drains not ended by resume; an update and an uninstall can overlap
}

var slots = &jobSlots{}

// drainPoll is how often a drain checks the running jobs again. The loop that claims jobs holds a slot for a
// moment itself, so a drain often has to look twice.
var drainPoll = time.Second

// tryStart takes a slot for a job about to be claimed; false when the agent is full or draining. Each true must
// be followed by done.
func (s *jobSlots) tryStart() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining > 0 || s.active >= maxParallelJobs {
		return false
	}
	s.active++
	return true
}

func (s *jobSlots) done() {
	s.mu.Lock()
	s.active--
	s.mu.Unlock()
}

// drain stops new jobs from being claimed and waits until at most keep jobs are running (keep counts the caller
// when it is itself a job), until limit has passed or until ctx ends.
func (s *jobSlots) drain(ctx context.Context, keep int, limit time.Duration) {
	deadline := time.Now().Add(limit)
	s.mu.Lock()
	s.draining++
	if n := s.active - keep; n > 0 {
		log.Printf("⏳ Waiting for %d running job(s) to finish first", n)
	}
	for s.active > keep && time.Now().Before(deadline) && ctx.Err() == nil {
		s.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-time.After(drainPoll):
		}
		s.mu.Lock()
	}
	s.mu.Unlock()
}

// resume lets jobs be claimed again after a drain that didn't end in a restart. Once per drain.
func (s *jobSlots) resume() {
	s.mu.Lock()
	s.draining--
	s.mu.Unlock()
}
