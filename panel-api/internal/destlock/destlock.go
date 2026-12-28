// Package destlock keeps restic's exclusive-lock work (the background forget
// and prune of deleted backups, GH #2998) apart from every panel path that
// opens the same repository.
//
// One Marks value, guarded by ONE mutex, is shared by the delete worker and by
// every path that starts restic work on a destination:
//
//   - The worker takes TryMark first, THEN reads Active, THEN counts the
//     destination's running jobs (in that order: a holder that has left
//     Active has already committed its running row). Any user that began
//     before the mark is seen by Active or by that count; any user that begins
//     after it sees the mark and waits or answers 409.
//   - The scheduler and every request path that starts restic work call Begin
//     and release once the work is visible to the count: the job row is
//     running (or finished), committed. The mutex is never held across the
//     work itself, so one slow dispatch cannot stall another destination.
//
// A destination is named by its id; "" is the default local repository (a job
// with no destination).
package destlock

import (
	"errors"
	"sync"
)

// ErrDeleting reports a destination whose backups are being deleted right now.
var ErrDeleting = errors.New("destination is being cleaned up")

// Marks is the set of destinations being deleted from, plus a count of the
// non-job restic users on each.
type Marks struct {
	mu     sync.Mutex
	marked map[string]bool
	active map[string]int

	// Test hook. AfterMark runs in TryMark after the mark is set, before it
	// returns (the mutex is NOT held). nil in production.
	AfterMark func(dest string)
}

// Shared is the process-wide instance every production caller uses when it was
// not handed its own.
var Shared = &Marks{}

// Or returns m, or Shared when m is nil.
func Or(m *Marks) *Marks {
	if m == nil {
		return Shared
	}
	return m
}

// Deleting reports whether dest is marked.
func (m *Marks) Deleting(dest string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.marked[dest]
}

// TryMark marks dest. It returns false when dest is already marked (another
// deletion is in flight). The caller must call the returned func to clear the
// mark. Counting running jobs and Active happens AFTER TryMark.
func (m *Marks) TryMark(dest string) (unmark func(), ok bool) {
	m.mu.Lock()
	if m.marked[dest] {
		m.mu.Unlock()
		return nil, false
	}
	if m.marked == nil {
		m.marked = map[string]bool{}
	}
	m.marked[dest] = true
	m.mu.Unlock()
	if m.AfterMark != nil {
		m.AfterMark(dest)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			m.mu.Lock()
			delete(m.marked, dest)
			m.mu.Unlock()
		})
	}, true
}

// Active returns how many Begin callers hold dest.
func (m *Marks) Active(dest string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active[dest]
}

// Begin registers a restic user of dest. It returns ErrDeleting when dest is
// marked. The caller releases once its work is visible as a running job, or has
// ended.
func (m *Marks) Begin(dest string) (release func(), err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.marked[dest] {
		return nil, ErrDeleting
	}
	if m.active == nil {
		m.active = map[string]int{}
	}
	m.active[dest]++
	var once sync.Once
	return func() {
		once.Do(func() {
			m.mu.Lock()
			if m.active[dest]--; m.active[dest] <= 0 {
				delete(m.active, dest)
			}
			m.mu.Unlock()
		})
	}, nil
}
