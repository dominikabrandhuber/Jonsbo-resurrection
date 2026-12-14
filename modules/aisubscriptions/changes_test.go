package aisubscriptions

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	data "github.com/kawapiki/Jonsbo-resurrection/pkg/aisubscriptions"
)

func BenchmarkObserveHeartbeat(b *testing.B) { benchmarkHeartbeat(b, false) }
func BenchmarkDiskHeartbeat(b *testing.B)    { benchmarkHeartbeat(b, true) }
func benchmarkHeartbeat(b *testing.B, disk bool) {
	for _, n := range []int{0, 25672, 200000} {
		b.Run(fmt.Sprintf("keys=%d", n), func(b *testing.B) {
			dir := ""
			if disk {
				dir = b.TempDir()
			}
			m, err := New(dir)
			if err != nil {
				b.Fatal(err)
			}
			start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
			now := start
			m.now = func() time.Time { return now }
			o := account(now, "synthetic")
			if err := m.Observe(context.Background(), o); err != nil {
				b.Fatal(err)
			}
			for i := 0; i < n; i++ {
				m.state.Dedup[key(o.Provider, o.AccountKey, fmt.Sprintf("request-%08d", i))] = start
			}
			if disk {
				if err := m.persist(context.Background(), m.state); err != nil {
					b.Fatal(err)
				}
				m.oldestRequest = start
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				now = now.Add(time.Microsecond)
				o.ObservedAt = now
				if err := m.Observe(context.Background(), o); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// Windows resolves file IDs lazily. Resolve the ID before a possible replacement.
func stateFileID(t *testing.T, dir string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(filepath.Join(dir, "state-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(info, info) {
		t.Fatal("cannot read file identity")
	}
	return info
}

func heartbeatSample(now, reset time.Time) data.Observation {
	o := account(now, "a")
	pct := 20.0
	o.Quotas = []data.Quota{{ID: "weekly", UsedPercent: &pct, ResetsAt: &reset, ObservedAt: now}}
	o.SessionID, o.Activity = "s", "running"
	return o
}

func TestTenMinuteHeartbeats(t *testing.T) {
	m, dir, now := fixture(t)
	m.now = func() time.Time { return now }
	reset := now.Add(time.Hour)
	apply(t, m, heartbeatSample(now, reset))
	initial := stateFileID(t, dir)
	for i := 1; i <= 600; i++ {
		now = now.Add(time.Second)
		apply(t, m, heartbeatSample(now, reset.In(budapest)))
		if !os.SameFile(initial, stateFileID(t, dir)) {
			t.Fatalf("state replaced after %d seconds", i)
		}
	}
	s := m.Snapshot()
	p := s.Providers[0]
	if p.Stale || !p.UpdatedAt.Equal(now) || !p.Quotas[0].ObservedAt.Equal(now) || s.Sessions[0].Stale || !s.Sessions[0].ObservedAt.Equal(now) {
		t.Fatal("heartbeat timestamps did not advance in memory")
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(initial, stateFileID(t, dir)) {
		t.Fatal("close persisted freshness alone")
	}
}

func TestChangePolicy(t *testing.T) {
	const (
		memory = iota
		deferred
		immediate
	)
	for _, tc := range []struct {
		name   string
		policy int
		edit   func(*data.Observation)
	}{
		{"freshness", memory, func(o *data.Observation) {}},
		{"reset", deferred, func(o *data.Observation) { *o.Quotas[0].ResetsAt = o.ObservedAt.Add(2 * time.Hour) }},
		{"quota", deferred, func(o *data.Observation) { *o.Quotas[0].UsedPercent = 30 }},
		{"plan", deferred, func(o *data.Observation) { o.Plan = "plus" }},
		{"title", deferred, func(o *data.Observation) { o.Title = "work" }},
		{"model", deferred, func(o *data.Observation) { o.Model = "synthetic" }},
		{"activity", deferred, func(o *data.Observation) { o.Activity = "idle" }},
		{"authentication", immediate, func(o *data.Observation) { o.AuthMode = "api" }},
		{"connection", immediate, func(o *data.Observation) { o.Connection = "unavailable" }},
		{"account switch", immediate, func(o *data.Observation) { o.AccountKey = "b" }},
		{"disconnect", immediate, func(o *data.Observation) { o.Kind = "disconnect" }},
		{"daily usage", immediate, func(o *data.Observation) {
			o.DailyUsage = []data.DailyBucket{{Date: o.ObservedAt.Format("2006-01-02"), Tokens: 5}}
		}},
		{"context", immediate, func(o *data.Observation) { o.Context = &data.ContextUsage{UsedPercent: o.Quotas[0].UsedPercent} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, dir, now := fixture(t)
			m.now = func() time.Time { return now }
			reset := now.Add(time.Hour)
			apply(t, m, heartbeatSample(now, reset))
			initial := stateFileID(t, dir)
			now = now.Add(time.Second)
			o := heartbeatSample(now, reset)
			tc.edit(&o)
			apply(t, m, o)
			if changed := !os.SameFile(initial, stateFileID(t, dir)); changed != (tc.policy == immediate) {
				t.Errorf("immediate replacement = %v", changed)
			}
			beforeClose := stateFileID(t, dir)
			if err := m.Close(); err != nil {
				t.Fatal(err)
			}
			if changed := !os.SameFile(beforeClose, stateFileID(t, dir)); changed != (tc.policy == deferred) {
				t.Errorf("replacement on close = %v", changed)
			}
		})
	}
}

func TestStateIsolation(t *testing.T) {
	m, dir, now := fixture(t)
	reset := now.Add(time.Hour)
	o := heartbeatSample(now, reset)
	used := int64(10)
	o.Context = &data.ContextUsage{Used: &used}
	apply(t, m, o)
	apply(t, m, usage(now, "a", "s", "initial", 5))
	used = 100
	*o.Quotas[0].UsedPercent = 0
	*o.Quotas[0].ResetsAt = now
	o.Quotas[0].ID = "mutated"

	s := m.Snapshot()
	q := s.Providers[0].Quotas[0]
	if *s.Sessions[0].Context.Used != 10 || *q.UsedPercent != 20 || !q.ResetsAt.Equal(reset) || q.ID != "weekly" {
		t.Fatal("input mutation changed accepted data")
	}
	*s.Sessions[0].Context.Used = 42
	*s.Sessions[0].ConsumedTokens = 42
	*q.ResetsAt = now
	*q.UsedPercent = 42
	s.Providers[0].Quotas[0].ID = "changed"
	before := m.Snapshot()
	saved := before.Providers[0].Quotas[0]
	if *before.Sessions[0].Context.Used != 10 || *before.Sessions[0].ConsumedTokens != 5 || *saved.UsedPercent != 20 || !saved.ResetsAt.Equal(reset) || saved.ID != "weekly" {
		t.Fatal("snapshot mutation escaped to module")
	}
	next := usage(now, "a", "s", "retry", 7)
	next.Title = "new"
	next.Context = o.Context
	m.dir = filepath.Join(dir, "missing")
	if err := m.Observe(context.Background(), next); err == nil {
		t.Fatal("expected persistence failure")
	}
	if !reflect.DeepEqual(before, m.Snapshot()) {
		t.Fatal("failed observation changed state")
	}
	m.dir = dir
	apply(t, m, next)
	after := m.Snapshot()
	if *after.Sessions[0].ConsumedTokens != 12 || *after.Providers[0].WeeklyTokens != 12 {
		t.Fatal("failed observation leaked a request ID or daily tokens")
	}
}

func TestMixedReplayAndLateContext(t *testing.T) {
	m, dir, now := fixture(t)
	m.now = func() time.Time { return now }
	apply(t, m, account(now, "a"))
	u := usage(now, "a", "s", "r", 15)
	used := int64(8)
	u.Context = &data.ContextUsage{Used: &used}
	apply(t, m, u)
	initial := stateFileID(t, dir)
	now = now.Add(2 * time.Minute)
	u.ObservedAt = now
	u.Context = nil
	u.Title = "updated"
	apply(t, m, u)
	if !os.SameFile(initial, stateFileID(t, dir)) {
		t.Error("duplicate forced immediate write for title")
	}
	if m.Snapshot().Sessions[0].Title != "updated" {
		t.Fatal("duplicate suppressed title change")
	}

	// Only the context timestamp advances. Activity is already newer.
	u.ObservedAt = now.Add(-time.Minute)
	u.Title = "old"
	u.Context = &data.ContextUsage{Used: &used}
	apply(t, m, u)
	reopened, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	reopened.now = m.now
	now = now.Add(61 * time.Second)
	s := reopened.Snapshot()
	session := s.Sessions[0]
	if session.Context == nil || *session.Context.Used != 8 || session.Title != "updated" || !session.ObservedAt.Equal(now.Add(-61*time.Second)) {
		t.Fatal("late context or pending title lost after reopen")
	}
	if *session.ConsumedTokens != 15 || *s.Providers[0].WeeklyTokens != 15 {
		t.Fatal("mixed replay inflated usage")
	}
	now = now.Add(time.Minute)
	if reopened.Snapshot().Sessions[0].Context != nil {
		t.Fatal("context inherited activity timestamp")
	}
}

func TestRetentionAtExactCutoff(t *testing.T) {
	m, dir, now := fixture(t)
	apply(t, m, account(now, "a"))
	apply(t, m, usage(now, "a", "s", "r", 5))
	reopened, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	reopened.now = func() time.Time { return now }
	now = now.AddDate(0, 0, 35)
	check := func(want int) {
		t.Helper()
		apply(t, reopened, account(now, "a"))
		b, err := os.ReadFile(filepath.Join(dir, "state-v1.json"))
		if err != nil {
			t.Fatal(err)
		}
		var state diskState
		if err := json.Unmarshal(b, &state); err != nil {
			t.Fatal(err)
		}
		if len(state.Dedup) != want || len(state.Sessions) != want || len(state.Daily) != 0 {
			t.Fatalf("persisted IDs=%d sessions=%d, want %d each and no daily totals, got %d daily maps", len(state.Dedup), len(state.Sessions), want, len(state.Daily))
		}
	}
	check(1)
	now = now.Add(time.Nanosecond)
	check(0)
}
