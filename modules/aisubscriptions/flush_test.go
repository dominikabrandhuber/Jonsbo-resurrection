package aisubscriptions

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	data "github.com/kawapiki/Jonsbo-resurrection/pkg/aisubscriptions"
)

func TestFlushWindow(t *testing.T) {
	m, dir, now := fixture(t)
	apply(t, m, account(now, "a"))
	before := stateFileID(t, dir)
	m.now = func() time.Time { return now }
	o := account(now, "a")
	for i := 0; i <= 60; i++ {
		o.ObservedAt = now
		o.Plan = now.String()
		apply(t, m, o)
		if !os.SameFile(before, stateFileID(t, dir)) {
			t.Fatalf("early write at %ds", i)
		}
		if m.Snapshot().Providers[0].Plan != o.Plan {
			t.Fatal("RAM lagged behind observation")
		}
		if err := m.flush(context.Background(), now, false); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Second)
	}
	after := stateFileID(t, dir)
	if os.SameFile(before, after) {
		t.Fatal("continuous changes postponed flush")
	}
	original := o.Plan
	o.Plan = "temporary"
	o.ObservedAt = now
	apply(t, m, o)
	o.Plan = original
	apply(t, m, o)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(after, stateFileID(t, dir)) {
		t.Fatal("reverted change caused a write")
	}
}

func TestFlushFailureThenUsage(t *testing.T) {
	m, dir, now := fixture(t)
	apply(t, m, account(now, "a"))
	o := account(now, "a")
	o.Plan = "changed"
	apply(t, m, o)
	m.dir = filepath.Join(dir, "missing")
	ctx := context.Background()
	if m.flush(ctx, now.Add(time.Minute), false) == nil {
		t.Fatal("missing directory accepted")
	}
	if m.Observe(ctx, usage(now, "a", "s", "r", 50)) == nil || m.Snapshot().Providers[0].WeeklyTokens != nil {
		t.Fatal("failed usage published")
	}
	m.dir = dir
	apply(t, m, usage(now, "a", "s", "r", 50))
	other, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	other.now = m.now
	apply(t, other, usage(now, "a", "s", "r", 50))
	p := other.Snapshot().Providers[0]
	if p.Plan != "changed" || p.WeeklyTokens == nil || *p.WeeklyTokens != 50 {
		t.Fatal("durable event failed to commit pending state and replay key")
	}
}

func TestConcurrentCloseAndFlush(t *testing.T) {
	m, dir, now := fixture(t)
	apply(t, m, account(now, "a"))
	o := account(now, "a")
	o.Plan = "latest"
	apply(t, m, o)
	ch := make(chan error, 3)
	go func() { ch <- m.flush(context.Background(), now.Add(time.Minute), false) }()
	go func() { ch <- m.Close() }()
	go func() { ch <- m.Close() }()
	for range 3 {
		if err := <-ch; err != nil {
			t.Fatal(err)
		}
	}
	other, err := New(dir)
	if err != nil || other.Snapshot().Providers[0].Plan != "latest" {
		t.Fatal("lost update", err)
	}
}

func TestExpiredDailyReplay(t *testing.T) {
	m, dir, now := fixture(t)
	now = now.Add(11 * time.Hour)
	m.now = func() time.Time { return now }
	o := account(now, "a")
	o.DailyUsage = []data.DailyBucket{{Date: now.AddDate(0, 0, -34).Format(time.DateOnly), Tokens: 2}, {Date: now.Format(time.DateOnly), Tokens: 10}}
	apply(t, m, o)
	before := stateFileID(t, dir)
	apply(t, m, o)
	if !os.SameFile(before, stateFileID(t, dir)) || len(m.state.Accounts[key(o.Provider, "a")].Daily) != 1 {
		t.Fatal("expired UTC day caused writes after Budapest midnight")
	}
}

func TestRejectedEventDoesNotCommitCleanup(t *testing.T) {
	m, dir, now := fixture(t)
	m.now = func() time.Time { return now }
	apply(t, m, account(now, "a"))
	apply(t, m, usage(now, "a", "s", "r", 50))
	before := stateFileID(t, dir)
	now = now.AddDate(0, 0, 36)
	if err := m.Observe(context.Background(), usage(now, "unknown", "s", "r", 50)); err == nil {
		t.Fatal("unverified account accepted")
	}
	if !os.SameFile(before, stateFileID(t, dir)) {
		t.Fatal("rejected update committed partial work")
	}
}

func TestDiskWriteBudget(t *testing.T) {
	m, dir, now := fixture(t)
	m.now = func() time.Time { return now }
	for i := range 25672 {
		m.state.Dedup[key("synthetic", "a", fmt.Sprint(i))] = now
	}
	reset := now.Add(time.Hour)
	apply(t, m, heartbeatSample(now, reset))
	current := stateFileID(t, dir)
	writes := 0
	var total int64
	measure := func() {
		next := stateFileID(t, dir)
		if !os.SameFile(current, next) {
			writes++
			total += next.Size()
			current = next
		}
	}
	for i := range 1200 {
		now = now.Add(time.Second)
		o := heartbeatSample(now, reset)
		if i >= 600 {
			*o.Quotas[0].UsedPercent = float64(1 + i%99)
		}
		apply(t, m, o)
		measure()
		if err := m.flush(context.Background(), now, false); err != nil {
			t.Fatal(err)
		}
		measure()
		if i == 599 && writes != 0 {
			t.Fatal("idle writes", writes)
		}
	}
	if err := m.flush(context.Background(), now, true); err != nil {
		t.Fatal(err)
	}
	measure()
	if writes != 10 {
		t.Fatal("quota writes", writes)
	}
	t.Logf("600 stable samples: 0 replacements; 600 changing quotas including final flush: %d replacements, %d bytes", writes, total)
	apply(t, m, usage(now, "a", "s", "new", 25))
	measure()
	if writes != 11 {
		t.Fatal("durable writes", writes-10)
	}
	t.Logf("new request: %d bytes", current.Size())
}

func TestEncodedSizeTracking(t *testing.T) {
	m, _, now := fixture(t)
	m.now = func() time.Time { return now }
	for i := range 10 {
		now = now.Add(time.Nanosecond)
		o := heartbeatSample(now, now.Add(time.Hour))
		o.Title = fmt.Sprint(i, "<&>")
		o.SessionID = fmt.Sprint(i % 3)
		if i == 0 {
			o.Kind = "session"
			o.AccountKey = ""
		}
		apply(t, m, o)
		b, err := json.Marshal(m.state)
		if err != nil || len(b) != m.encodedSize {
			t.Fatalf("encoded size %d want %d, err=%v", m.encodedSize, len(b), err)
		}
	}
}
func TestOlderQuotaCannotReplaceFreshValue(t *testing.T) {
	m, _, now := fixture(t)
	m.now = func() time.Time { return now }
	apply(t, m, account(now, "a"))
	o := heartbeatSample(now, now.Add(time.Hour))
	o.Kind = "quota"
	now = now.Add(200 * time.Second)
	o.ObservedAt = now
	o.Quotas[0].ObservedAt = now
	apply(t, m, o)
	o.Quotas[0].ObservedAt = now.Add(-199 * time.Second)
	*o.Quotas[0].UsedPercent = 1
	apply(t, m, o)
	q := m.Snapshot().Providers[0].Quotas[0]
	if *q.UsedPercent != 20 || !q.ObservedAt.Equal(now) {
		t.Fatal("late quota replaced current reading")
	}
}
func TestFlushBackoffAndShutdown(t *testing.T) {
	m, dir, now := fixture(t)
	m.now = func() time.Time { return now }
	o := account(now, "a")
	apply(t, m, o)
	o.Plan = "changed"
	apply(t, m, o)
	m.dir = filepath.Join(dir, "missing")
	now = now.Add(time.Minute)
	for _, delay := range []time.Duration{5, 15, 60, 60} {
		if err := m.flush(context.Background(), now, false); err == nil {
			t.Fatal("missing failure")
		}
		now = now.Add(delay * time.Second)
		if err := m.flush(context.Background(), now.Add(-time.Nanosecond), false); err != nil {
			t.Fatal("early retry", err)
		}
	}
	m.dir = dir
	now = now.Add(-time.Second)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := New(dir)
	if err != nil || next.Snapshot().Providers[0].Plan != "changed" {
		t.Fatal("shutdown ignored pending retry", err)
	}
}

func TestSnapshotDuringDiskCommit(t *testing.T) {
	m, _, now := fixture(t)
	apply(t, m, account(now, "a"))
	done := make(chan error, 1)
	go func() {
		for i := range 20 {
			if err := m.Observe(context.Background(), usage(now, "a", "s", fmt.Sprint(i), 1)); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			if n := m.Snapshot().Providers[0].WeeklyTokens; n == nil || *n != 20 {
				t.Fatal("lost usage")
			}
			return
		default:
			s := m.Snapshot()
			n := s.Providers[0].WeeklyTokens
			if n != nil && (len(s.Sessions) != 1 || *s.Sessions[0].ConsumedTokens != *n) {
				t.Fatal("partial transaction visible")
			}
		}
	}
}
