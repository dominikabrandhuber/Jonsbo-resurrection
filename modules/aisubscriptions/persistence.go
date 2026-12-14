package aisubscriptions

import (
	"context"
	"maps"
	"os"
	"time"
)

// Keep atomic replacement, including the previous file, while Windows readers
// briefly hold handles without delete sharing. Never remove the destination.
func replaceFile(ctx context.Context, from, to string) error {
	delay := 10 * time.Millisecond
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := os.Rename(from, to)
		if err == nil {
			return nil
		}
		if !transientReplacement(err) || attempt >= 8 {
			return err
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		delay = min(delay*2, 200*time.Millisecond)
	}
}

// Callers hold writeMu. Readers never block on a file replacement.
func (m *Module) publishState(s diskState) {
	m.mu.Lock()
	m.state = s
	m.mu.Unlock()
}

func (m *Module) commit(ctx context.Context, s diskState) error {
	if err := m.persist(ctx, s); err != nil {
		return err
	}
	m.saved = s
	m.retry = 0
	m.flushAt = time.Time{}
	m.publishState(s)
	return nil
}

func (m *Module) flush(ctx context.Context, now time.Time, force bool) error {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	if !force && m.retry > 0 && now.Before(m.flushAt) {
		return nil
	}
	next, cleaned := m.pruned(now)
	var err error
	if cleaned {
		err = m.commit(ctx, next)
		if err == nil {
			m.oldestRequest = oldest(next.Dedup)
		}
	} else {
		if m.flushAt.IsZero() || !force && now.Before(m.flushAt) {
			return nil
		}
		if !pending(m.saved, m.state) {
			m.flushAt = time.Time{}
			m.retry = 0
			return nil
		}
		err = m.commit(ctx, m.state)
	}
	if err != nil {
		delays := [...]time.Duration{5 * time.Second, 15 * time.Second, time.Minute}
		m.flushAt = now.Add(delays[m.retry])
		m.retry = min(m.retry+1, len(delays)-1)
	}
	return err
}

func oldest(requests map[string]time.Time) time.Time {
	var first time.Time
	for _, at := range requests {
		if first.IsZero() || at.Before(first) {
			first = at
		}
	}
	return first
}

func expiredDay(days map[string]int64, day string) bool {
	for d := range days {
		if d < day {
			return true
		}
	}
	return false
}
func expiredRecords(s diskState, cutoff time.Time, day string) bool {
	for _, session := range s.Sessions {
		if session.ObservedAt.Before(cutoff) {
			return true
		}
	}
	for _, a := range s.Accounts {
		if a.Provider.UpdatedAt.Before(cutoff) && s.Linked[a.Provider.ID] != a.Provider.AccountKey || expiredDay(a.Daily, day) {
			return true
		}
	}
	for _, group := range []map[string]map[string]int64{s.Daily, s.LocalDaily} {
		for _, days := range group {
			if expiredDay(days, day) {
				return true
			}
		}
	}
	return false
}
func cloneDays(group map[string]map[string]int64) map[string]map[string]int64 {
	out := maps.Clone(group)
	for k, v := range out {
		out[k] = maps.Clone(v)
	}
	return out
}

func (m *Module) pruned(now time.Time) (diskState, bool) {
	cutoff := now.AddDate(0, 0, -historyDays)
	s := m.state
	expired := !m.oldestRequest.IsZero() && m.oldestRequest.Before(cutoff)
	if !expired && !expiredRecords(s, cutoff, dailyCutoff(now)) {
		return s, false
	}
	if expired {
		s.Dedup = maps.Clone(s.Dedup)
		maps.DeleteFunc(s.Dedup, func(_ string, at time.Time) bool { return at.Before(cutoff) })
	}
	s.Accounts = maps.Clone(s.Accounts)
	for k, a := range s.Accounts {
		a.Daily = maps.Clone(a.Daily)
		s.Accounts[k] = a
	}
	s.Sessions = maps.Clone(s.Sessions)
	s.ContextAt = maps.Clone(s.ContextAt)
	s.Daily = cloneDays(s.Daily)
	s.LocalDaily = cloneDays(s.LocalDaily)
	prune(&s, now)
	return s, true
}
