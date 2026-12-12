package runner

import (
	"context"
	"errors"
	"time"

	"fls-go/internal/operations"
)

func (s *Service) persistFault(active *activeRun, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.persistentFault == nil {
		s.persistentFault = err
	}
	s.refreshFault()
}

// Only a verified Run recovery may clear its resource fault. The first
// persistence fault is retained, rather than accumulated on every recheck.
func (s *Service) refreshFault() {
	s.fault = s.persistentFault
	if len(s.releaseFaults) > 0 {
		s.fault = errors.Join(s.fault, operations.ErrCorrupt)
	}
}

func (s *Service) recoverRelease(active *activeRun) {
	defer s.wg.Done()
	defer func() {
		s.mu.Lock()
		active.recovering = false
		s.mu.Unlock()
	}()
	// The original worker must persist unknown before it can be reconciled.
	<-active.workerDone
	if err := s.recheckRelease(active); err != nil {
		s.persistFault(active, err)
	}
}

func (s *Service) recheckRelease(active *activeRun) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, _ := active.execution.RecheckRelease(ctx)
	s.mu.Lock()
	active.released = result.TreeReleased
	recoverable := s.releaseFaults[active.run.ID]
	s.mu.Unlock()
	if recoverable && result.TreeReleased && result.LogReleased && result.Status != "unknown" {
		return s.finish(active, result)
	}
	return nil
}
