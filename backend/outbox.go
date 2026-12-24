package main

import (
	"fmt"
	"log"
	"sync"
)

// outbox delivers webhooks and push notifications in the background: one queue per receiver, in order, so a
// receiver that hangs delays only its own messages and never the request that caused the event.
type outbox struct {
	mu    sync.Mutex
	lanes map[string]*outLane
}

type outLane struct {
	jobs    []func(retry bool) bool
	dropped int
}

// outboxLimit bounds a queue. Past it, new messages for that receiver are dropped; the audit log still has every event.
const outboxLimit = 500

// send queues a delivery for a receiver. The job reports whether it succeeded. While a receiver keeps failing,
// what has piled up for it is tried once each instead of with retries, so the queue drains quickly.
func (o *outbox) send(receiver string, job func(retry bool) bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if l := o.lanes[receiver]; l != nil {
		if len(l.jobs) < outboxLimit {
			l.jobs = append(l.jobs, job)
		} else if l.dropped++; l.dropped == 1 {
			log.Printf("%s is too slow or down: %d messages are waiting, further ones are dropped", receiver, outboxLimit)
		}
		return
	}
	if o.lanes == nil {
		o.lanes = map[string]*outLane{}
	}
	l := &outLane{jobs: []func(bool) bool{job}}
	o.lanes[receiver] = l
	go o.run(receiver, l)
}

func (o *outbox) run(receiver string, l *outLane) {
	ok := true
	for {
		o.mu.Lock()
		if len(l.jobs) == 0 {
			delete(o.lanes, receiver)
			o.mu.Unlock()
			if l.dropped > 0 {
				log.Printf("%s: %d messages were dropped while it was not keeping up", receiver, l.dropped)
			}
			return
		}
		job := l.jobs[0]
		l.jobs = l.jobs[1:]
		o.mu.Unlock()
		ok = contained(receiver, func() bool { return job(ok) })
	}
}

// contained keeps a panic in a background job from taking the server down.
func contained(what string, f func() bool) (ok bool) {
	defer func() {
		if p := recover(); p != nil {
			log.Printf("%s: internal error: %v", what, p)
			ok = false
		}
	}()
	return f()
}

// rebuilds runs index rebuilds one at a time per repository. Everyone who asks while one is running shares the
// next one, so fifty packages uploaded at once cost two rebuilds instead of fifty. A caller returns after a rebuild
// that started after its own change: once an upload is answered, the package is in the index.
type rebuilds struct {
	mu    sync.Mutex
	lanes map[string]*rebuildLane
}

type rebuildLane struct{ next *rebuildRun } // next: requested while one is running

type rebuildRun struct {
	done chan struct{}
	err  error
}

func (r *rebuilds) do(name string, build func() error) error {
	run := &rebuildRun{done: make(chan struct{})}
	r.mu.Lock()
	if l := r.lanes[name]; l != nil {
		if l.next == nil {
			l.next = run
		}
		run = l.next
		r.mu.Unlock()
		<-run.done
		return run.err
	}
	if r.lanes == nil {
		r.lanes = map[string]*rebuildLane{}
	}
	l := &rebuildLane{}
	r.lanes[name] = l
	r.mu.Unlock()
	r.run(name, l, run, build)
	return run.err
}

func (r *rebuilds) run(name string, l *rebuildLane, run *rebuildRun, build func() error) {
	contained("index of "+name, func() bool {
		run.err = fmt.Errorf("rebuilding the index of %s failed", name) // stands if build panics
		run.err = build()
		return true
	})
	close(run.done)
	r.mu.Lock()
	next := l.next
	l.next = nil
	if next == nil {
		delete(r.lanes, name)
	}
	r.mu.Unlock()
	if next != nil {
		go r.run(name, l, next, build)
	}
}
