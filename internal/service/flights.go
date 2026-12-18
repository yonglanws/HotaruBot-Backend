package service

import (
	"context"
	"errors"
	"sync"
)

// sharedFlightGroup shares one in-progress call per key and cancels the
// underlying work once the last waiting caller goes away. Each flight is
// tracked in wg so Service.Close waits for both callers and detached work
// before its dependencies are closed.
type sharedFlightGroup struct {
	mu      sync.Mutex
	flights map[string]*sharedFlight
}

type sharedFlight struct {
	done     chan struct{}
	cancel   context.CancelFunc
	waiters  int
	finished bool
	val      any
	err      error
}

func (g *sharedFlightGroup) do(
	ctx context.Context,
	baseCtx context.Context,
	key string,
	wg *sync.WaitGroup,
	run func(context.Context) (any, error),
) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	g.mu.Lock()
	if g.flights == nil {
		g.flights = make(map[string]*sharedFlight)
	}
	f := g.flights[key]
	if f == nil {
		flightCtx, cancel := context.WithCancel(baseCtx)
		f = &sharedFlight{done: make(chan struct{}), cancel: cancel}
		g.flights[key] = f
		// The caller already holds one wg reference until this call returns,
		// so adding the detached flight here cannot race WaitGroup.Wait.
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer f.cancel()
			var val any
			var err error
			func() {
				defer func() {
					if recover() != nil {
						val, err = nil, errors.New("internal error")
					}
				}()
				val, err = run(flightCtx)
			}()
			g.mu.Lock()
			f.val, f.err = val, err
			f.finished = true
			if g.flights[key] == f {
				delete(g.flights, key)
			}
			close(f.done)
			g.mu.Unlock()
		}()
	}
	f.waiters++
	g.mu.Unlock()

	select {
	case <-f.done:
		return f.val, f.err
	case <-ctx.Done():
		g.mu.Lock()
		f.waiters--
		if f.waiters <= 0 && !f.finished {
			f.cancel()
			if g.flights[key] == f {
				delete(g.flights, key)
			}
		}
		g.mu.Unlock()
		return nil, ctx.Err()
	}
}
