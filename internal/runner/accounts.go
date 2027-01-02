package runner

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"fls-go/internal/platform"
)

// Called under s.mu after the initial, dequeue or retry claim commits.
// occupied counts all other admitted Runs, including unreleased old claims.
func (s *Service) reserveAccounts(active *activeRun, occupied int) {
	if active.accounts == nil || active.accounts.task.Mode != "conc" {
		return
	}
	active.extraSlots = min(len(active.accounts.values)-1, max(0, s.maxActive-occupied-s.extraSlots-1))
	s.extraSlots += active.extraSlots
}

func (s *Service) releaseAccounts(active *activeRun) {
	s.extraSlots -= active.extraSlots
	active.extraSlots = 0
	active.accounts = nil
	active.env = nil
}

// An account batch owns each child's managed process group. The first PID
// identifies the Run for display only. Signals always use the live handles.
type accountBatch struct {
	mu      sync.Mutex
	pid     int
	live    map[*accountProcess]bool
	stopped bool
	code    int
	err     error
	done    chan struct{}
}

func (s *Service) concurrentAccounts(active *activeRun, first *accountProcess, file *os.File) *accountBatch {
	b := &accountBatch{pid: first.PID(), live: map[*accountProcess]bool{first: true}, done: make(chan struct{})}
	selection := active.accounts
	next := 1
	// Each worker owns one reservation and replaces a child only after its
	// process group has drained and all of its output has been consumed.
	var wg sync.WaitGroup
	for i := 0; i <= active.extraSlots; i++ {
		wg.Go(func() {
			var child *accountProcess
			if i == 0 {
				child = first
			}
			for {
				if child != nil {
					exit, err := child.Wait(context.Background())
					b.mu.Lock()
					b.record(child, exit, err)
					b.mu.Unlock()
				}
				b.mu.Lock()
				if b.stopped || next >= len(selection.values) {
					b.mu.Unlock()
					return
				}
				index := next
				next++
				env := overlayEnvironment(active.env, map[string]string{selection.task.Key: selection.values[index]})
				command, err := s.builder.BuildWithEnvironment(active.run.Command, active.enabledTypes, env)
				if err == nil {
					child, err = startAccountProcess(command, env, file, selection.secrets(index))
				}
				if err != nil {
					// The Run already started. A failed child start is a batch failure.
					b.code = 1
					b.stopped = true
					b.mu.Unlock()
					return
				}
				b.live[child] = true
				b.mu.Unlock()
			}
		})
	}
	go func() { wg.Wait(); close(b.done) }()
	return b
}

func (b *accountBatch) record(child *accountProcess, exit platform.ProcessExit, err error) {
	if !exit.TreeReleased {
		b.stopped = true
		return
	}
	delete(b.live, child)
	if err != nil || exit.ReturnCode == nil {
		b.err = errors.Join(b.err, err, platform.ErrProcessSpec)
		b.stopped = true
		return
	}
	if b.code == 0 {
		b.code = *exit.ReturnCode
	}
}

func (b *accountBatch) PID() int { return b.pid }

func (b *accountBatch) Wait(ctx context.Context) (platform.ProcessExit, error) {
	select {
	case <-ctx.Done():
		return platform.ProcessExit{}, ctx.Err()
	case <-b.done:
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.live) > 0 {
		return platform.ProcessExit{}, platform.ErrProcessTree
	}
	code := b.code
	return platform.ProcessExit{ReturnCode: &code, TreeReleased: true}, b.err
}

func (b *accountBatch) RetryRelease(ctx context.Context) (platform.ProcessExit, error) {
	b.mu.Lock()
	for child := range b.live {
		exit, err := child.RetryRelease(ctx)
		b.record(child, exit, err)
	}
	b.mu.Unlock()
	return b.Wait(ctx)
}

func (b *accountBatch) Terminate() error {
	return b.signal(func(p *accountProcess) error { return p.Terminate() })
}
func (b *accountBatch) Interrupt(grace time.Duration) error {
	return b.signal(func(p *accountProcess) error { return p.Interrupt(grace) })
}
func (b *accountBatch) signal(send func(*accountProcess) error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopped = true
	var result error
	for child := range b.live {
		if err := send(child); !errors.Is(err, platform.ErrProcessGone) {
			result = errors.Join(result, err)
		}
	}
	return result
}
func (b *accountBatch) StopRetryAvailable() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for child := range b.live {
		if child.StopRetryAvailable() {
			return true
		}
	}
	return false
}
func (b *accountBatch) ReleasePending() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for child := range b.live {
		if child.ReleasePending() {
			return true
		}
	}
	return false
}
