package security

import (
	"container/list"
	"sync"
	"time"
)

type dedupeKey struct {
	sender [8]byte
	msg    [8]byte
}

type dedupeEntry struct {
	key dedupeKey
	at  time.Time
}

// Deduper remembers recently seen (sender, message) pairs with a TTL and a
// bounded size. It is safe for concurrent use.
type Deduper struct {
	mu       sync.Mutex
	ttl      time.Duration
	capacity int
	now      func() time.Time
	entries  map[dedupeKey]*list.Element
	order    *list.List // front = newest insertion
}

// NewDeduper returns a deduper. capacity <= 0 defaults to 4096.
func NewDeduper(ttl time.Duration, capacity int, now func() time.Time) *Deduper {
	if capacity <= 0 {
		capacity = 4096
	}
	if now == nil {
		now = time.Now
	}
	return &Deduper{
		ttl:      ttl,
		capacity: capacity,
		now:      now,
		entries:  make(map[dedupeKey]*list.Element),
		order:    list.New(),
	}
}

// SeenOrMark marks the pair as seen and reports whether it had been seen
// before the call (i.e. this is a duplicate).
func (d *Deduper) SeenOrMark(sender, msg [8]byte) bool {
	k := dedupeKey{sender: sender, msg: msg}
	now := d.now()

	d.mu.Lock()
	defer d.mu.Unlock()

	d.purgeLocked(now)
	if el, ok := d.entries[k]; ok {
		// Refresh position and timestamp; duplicate frames keep the entry hot.
		el.Value.(*dedupeEntry).at = now
		d.order.MoveToFront(el)
		return true
	}
	el := d.order.PushFront(&dedupeEntry{key: k, at: now})
	d.entries[k] = el
	for d.order.Len() > d.capacity {
		d.evictLocked()
	}
	return false
}

// Len reports the number of tracked entries (for tests and doctor output).
func (d *Deduper) Len() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.order.Len()
}

// TTL reports the configured entry lifetime.
func (d *Deduper) TTL() time.Duration { return d.ttl }

func (d *Deduper) purgeLocked(now time.Time) {
	for {
		back := d.order.Back()
		if back == nil {
			return
		}
		e := back.Value.(*dedupeEntry)
		if d.ttl <= 0 || now.Sub(e.at) <= d.ttl {
			return
		}
		d.order.Remove(back)
		delete(d.entries, e.key)
	}
}

func (d *Deduper) evictLocked() {
	back := d.order.Back()
	if back == nil {
		return
	}
	e := back.Value.(*dedupeEntry)
	d.order.Remove(back)
	delete(d.entries, e.key)
}
