package agent

import "sync"

// queue holds events until the UI takes them, so a handler of the agent's
// messages never waits for the UI. It must not: the SDK holds back a reply
// until the updates sent before it are handled, and loom sends updates
// before it answers session/new, while the UI starts only after that answer.
// A handler waiting for the UI would wait forever.
//
// It is unbounded. Updates are small, and the UI takes them as fast as it
// draws.
type queue struct {
	mu      sync.Mutex
	pending []Event
	ready   chan struct{} // size 1: pending grew since the last take
}

func newQueue() queue { return queue{ready: make(chan struct{}, 1)} }

func (q *queue) push(event Event) {
	q.mu.Lock()
	q.pending = append(q.pending, event)
	q.mu.Unlock()
	select {
	case q.ready <- struct{}{}:
	default:
	}
}

// take waits for the oldest event; false means stop was closed first.
func (q *queue) take(stop <-chan struct{}) (Event, bool) {
	for {
		q.mu.Lock()
		if len(q.pending) > 0 {
			event := q.pending[0]
			q.pending = q.pending[1:]
			q.mu.Unlock()
			return event, true
		}
		q.mu.Unlock()
		select {
		case <-q.ready:
		case <-stop:
			return nil, false
		}
	}
}
