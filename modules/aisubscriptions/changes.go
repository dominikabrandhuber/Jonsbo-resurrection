package aisubscriptions

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	data "github.com/kawapiki/Jonsbo-resurrection/pkg/aisubscriptions"
	"github.com/kawapiki/Jonsbo-resurrection/pkg/module"
)

type saveMode uint8

const (
	ramOnly saveMode = iota
	deferredSave
	durableSave
)

func copyValue[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
func copyQuotas(q []data.Quota) []data.Quota {
	out := slices.Clone(q)
	for i, v := range q {
		out[i].UsedPercent = copyValue(v.UsedPercent)
		out[i].WindowMinutes = copyValue(v.WindowMinutes)
		out[i].ResetsAt = copyValue(v.ResetsAt)
	}
	return out
}

// A delayed quota within an otherwise fresh observation must not rewind its window.
func updatedQuotas(previous, incoming []data.Quota) []data.Quota {
	out := copyQuotas(incoming)
	for i, q := range out {
		for _, old := range previous {
			if old.ID == q.ID && old.ObservedAt.After(q.ObservedAt) {
				out[i] = old
				break
			}
		}
	}
	return out
}

func copyContext(c *data.ContextUsage) *data.ContextUsage {
	if c == nil {
		return nil
	}
	return &data.ContextUsage{Used: copyValue(c.Used), Limit: copyValue(c.Limit), UsedPercent: copyValue(c.UsedPercent)}
}
func copySession(s data.Session) data.Session {
	s.Context = copyContext(s.Context)
	s.LocalQuotas = copyQuotas(s.LocalQuotas)
	s.ConsumedTokens = copyValue(s.ConsumedTokens)
	return s
}
func copyProvider(p data.Provider) data.Provider {
	p.Quotas = copyQuotas(p.Quotas)
	p.LocalQuotas = copyQuotas(p.LocalQuotas)
	p.WeeklyTokens = copyValue(p.WeeklyTokens)
	p.LocalWeeklyTokens = copyValue(p.LocalWeeklyTokens)
	return p
}
func equalValue[T comparable](a, b *T) bool { return a == b || a != nil && b != nil && *a == *b }
func sameQuotas(a, b []data.Quota) bool {
	return slices.EqualFunc(a, b, func(x, y data.Quota) bool {
		return x.ID == y.ID && equalValue(x.UsedPercent, y.UsedPercent) && equalValue(x.WindowMinutes, y.WindowMinutes) &&
			(x.ResetsAt == y.ResetsAt || x.ResetsAt != nil && y.ResetsAt != nil && x.ResetsAt.Equal(*y.ResetsAt))
	})
}
func accountChange(a, b accountRecord) saveMode {
	x, y := a.Provider, b.Provider
	// The first quota establishes the offline cache even before a clean close.
	if x.Capabilities.AccountQuota != y.Capabilities.AccountQuota || x.ID != y.ID || x.AuthMode != y.AuthMode || x.Connection != y.Connection || a.Complete != b.Complete || !maps.Equal(a.Daily, b.Daily) {
		return durableSave
	}
	if x.Plan != y.Plan || x.Source != y.Source || !sameQuotas(x.Quotas, y.Quotas) {
		return deferredSave
	}
	return ramOnly
}
func sessionChanged(a, b data.Session) bool {
	return a.ID != b.ID || a.Activity != b.Activity || a.ProcessID != b.ProcessID || a.Model != b.Model || a.Title != b.Title || a.Source != b.Source || !sameQuotas(a.LocalQuotas, b.LocalQuotas)
}

// Only bounded records can change between durable commits.
func pending(saved, next diskState) bool {
	for k, a := range next.Accounts {
		if accountChange(saved.Accounts[k], a) != ramOnly {
			return true
		}
	}
	for k, s := range next.Sessions {
		if sessionChanged(saved.Sessions[k], s) {
			return true
		}
	}
	return false
}

func stage(s diskState, o data.Observation, now time.Time) (diskState, saveMode, error) {
	mode := ramOnly
	err := s.apply(o, now, &mode)
	return s, mode, err
}

func (m *Module) Observe(ctx context.Context, o data.Observation) error {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.RLock()
	closed := m.closed
	m.mu.RUnlock()
	if closed {
		return module.ErrUnavailable
	}
	now := m.now()
	if err := validate(o, now); err != nil {
		return err
	}
	base, cleaned := m.pruned(now)
	next, mode, err := stage(base, o, now)
	if cleaned {
		mode = durableSave
	}
	if reason, ok := err.(capacityError); ok {
		return m.limit(ctx, string(reason))
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if mode == durableSave {
		added := len(next.Dedup) > len(base.Dedup)
		if err := m.commit(ctx, next); err != nil {
			if err == errStorageLimit {
				return m.limit(ctx, "storage limit")
			}
			return err
		}
		if cleaned {
			m.oldestRequest = oldest(next.Dedup)
		} else if added && (m.oldestRequest.IsZero() || o.ObservedAt.Before(m.oldestRequest)) {
			m.oldestRequest = o.ObservedAt
		}
		return nil
	}
	if m.dir != "" {
		size := m.encodedSize + sizeDelta(m.state, next, o)
		if size > maxStorageBytes {
			return m.limit(ctx, "storage limit")
		}
		m.encodedSize = size
		if mode == deferredSave && m.flushAt.IsZero() {
			m.flushAt = now.Add(time.Minute)
		}
	}
	m.publishState(next)
	return nil
}

// Non-durable updates change at most one account and session, plus the
// root timestamp. Measure only those fragments, including new map keys.
func entryDelta[T any](a, b map[string]T, k string) int {
	v, ok := b[k]
	if !ok {
		return 0
	}
	after, _ := json.Marshal(v)
	if old, ok := a[k]; ok {
		before, _ := json.Marshal(old)
		return len(after) - len(before)
	}
	name, _ := json.Marshal(k)
	n := len(name) + 1 + len(after)
	if len(a) > 0 {
		n++
	}
	return n
}
func sizeDelta(a, b diskState, o data.Observation) int {
	before, _ := a.UpdatedAt.MarshalJSON()
	after, _ := b.UpdatedAt.MarshalJSON()
	n := len(after) - len(before)
	if o.Kind == "account" && o.AccountKey == "" {
		o.AccountKey = b.Linked[o.Provider]
	}
	if o.Kind == "account" || len(o.Quotas) > 0 || len(o.DailyUsage) > 0 {
		n += entryDelta(a.Accounts, b.Accounts, key(o.Provider, o.AccountKey))
	}
	if o.SessionID != "" {
		n += entryDelta(a.Sessions, b.Sessions, key(o.Provider, o.AccountKey, o.SessionID))
	}
	return n
}

func (m *Module) limit(ctx context.Context, reason string) error {
	if !m.state.Partial {
		next := m.state
		next.Partial = true
		if err := m.commit(ctx, next); err != nil {
			return err
		}
	}
	return fmt.Errorf("%w: %s; coverage partial", module.ErrUnavailable, reason)
}
