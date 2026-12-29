package engine

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"wrapi/internal/driver"
	"wrapi/internal/gpugate"
	"wrapi/internal/gpulease"
)

// gpuLinger is how long a model keeps the GPU after an answer: the next turn
// of the same conversation should not find another model loaded.
var gpuLinger = 60 * time.Second

// quietGPU is the error of a request while the quiet gate is closed.
func quietGPU(spec *driver.Spec) error {
	if g := gpugate.Read(); !g.Open {
		return fmt.Errorf("%s: %w (%s)", spec.ID, ErrGPUQuiet, g.Reason)
	}
	return nil
}

// gpuTurn waits until the GPU is free for the driver's model, see package
// gpulease. It takes at most half of the time ctx has left: the model still
// has to load and answer. done ends the request.
func (e *Engine) gpuTurn(ctx context.Context, spec *driver.Spec) (done func(), err error) {
	dir := gpulease.Dir()
	if dir == "" {
		return func() {}, nil
	}
	wait := ctx
	if end, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		wait, cancel = context.WithTimeout(ctx, time.Until(end)/2)
		defer cancel()
	}
	l, err := gpulease.Acquire(wait, dir, gpulease.Entry{Model: spec.API.Model, Owner: "wrapi " + spec.ID})
	var busy *gpulease.BusyError
	switch {
	case err != nil && ctx.Err() != nil:
		return nil, fmt.Errorf("%s: waiting for the local GPU: %w", spec.ID, ctx.Err())
	case errors.As(err, &busy):
		return nil, fmt.Errorf("%s: %w: %s", spec.ID, ErrGPUQuiet, busy.Error()) // its deadline is not the one of the request
	case err != nil:
		log.Printf("%s: no lease on the GPU, asking without one: %v", spec.ID, err)
		return func() {}, nil
	}
	if err := quietGPU(spec); err != nil { // closed during the wait
		l.Release()
		return nil, err
	}
	return func() { e.gpuPark(l) }, nil
}

// gpuPark keeps the lease of a request that ended for gpuLinger, or until
// the model's turn is over and another one waits. The one parked before it on
// the same model goes.
func (e *Engine) gpuPark(l *gpulease.Lease) {
	e.mu.Lock()
	if e.gpuParked == nil {
		e.gpuParked = map[string]*gpulease.Lease{}
	}
	before := e.gpuParked[l.Model]
	e.gpuParked[l.Model] = l
	e.mu.Unlock()
	before.Release()
	e.gpuKeepers.Go(func() {
		end := time.NewTimer(gpuLinger)
		defer end.Stop()
		look := time.NewTicker(time.Second)
		defer look.Stop()
		for !l.Overdue() {
			select {
			case <-look.C:
				continue
			case <-l.Done():
				return
			case <-end.C:
			case <-e.quit:
			}
			break
		}
		l.Release()
		e.mu.Lock()
		if e.gpuParked[l.Model] == l {
			delete(e.gpuParked, l.Model)
		}
		e.mu.Unlock()
	})
}
