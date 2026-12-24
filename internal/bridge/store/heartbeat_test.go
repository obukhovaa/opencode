package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/opencode-ai/opencode/internal/heartbeat"
)

func TestHeartbeatRoundTrip(t *testing.T) {
	s, _ := newTestStore(t)
	heartbeatRoundTrip(t, s)
}

// heartbeatRoundTrip is shared with the MySQL integration test.
func heartbeatRoundTrip(t *testing.T, s Store) {
	t.Helper()
	ctx := context.Background()

	if _, err := s.GetHeartbeat(ctx, "p", "slack", "app", "D1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing row: want ErrNotFound, got %v", err)
	}

	next := time.Date(2026, 10, 1, 11, 0, 0, 0, time.UTC)
	h := Heartbeat{ProjectID: "p", Channel: "slack", IdentityID: "app", PeerID: "D1"}
	h.State = heartbeat.StateOn
	h.Every = 30 * time.Minute
	h.Window = &heartbeat.Window{Start: 300, End: 1260}
	h.WeekdaysOnly = true
	h.Model = "model-a"
	h.AgendaFile = "notes/agenda.md"
	h.NextBeatAt = next
	if err := s.PutHeartbeat(ctx, h); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetHeartbeat(ctx, "p", "slack", "app", "D1")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != heartbeat.StateOn || got.Every != 30*time.Minute || got.Window == nil ||
		*got.Window != *h.Window || !got.WeekdaysOnly || got.Model != "model-a" ||
		got.AgendaFile != "notes/agenda.md" || !got.NextBeatAt.Equal(next) ||
		!got.LastBeatAt.IsZero() || !got.RemindedAt.IsZero() {
		t.Fatalf("round trip mismatch: %+v", got)
	}

	// Overwrite: defaults back to NULL, bookkeeping set.
	got.Every, got.Window, got.WeekdaysOnly, got.Model, got.AgendaFile = 0, nil, false, "", ""
	got.LastBeatAt, got.LastStatus, got.LastError = next, heartbeat.OutcomeError, "boom"
	if err := s.PutHeartbeat(ctx, got); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListHeartbeats(ctx, "p")
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %v %d", err, len(list))
	}
	r := list[0]
	if r.Every != 0 || r.Window != nil || r.WeekdaysOnly || r.Model != "" || r.AgendaFile != "" ||
		r.LastStatus != heartbeat.OutcomeError || r.LastError != "boom" || !r.LastBeatAt.Equal(next) {
		t.Fatalf("overwrite mismatch: %+v", r)
	}
	if other, _ := s.ListHeartbeats(ctx, "q"); len(other) != 0 {
		t.Fatalf("other project sees %d rows", len(other))
	}
}

func TestHeartbeatSlotClaim(t *testing.T) {
	s, _ := newTestStore(t)
	heartbeatSlotClaim(t, s)
}

// Exercise both the default NULL values and explicit settings on each backend.
func heartbeatSlotClaim(t *testing.T, s Store) {
	t.Helper()
	ctx := context.Background()
	h := Heartbeat{ProjectID: "proj", Channel: "mattermost", IdentityID: "default", PeerID: "peer-1"}
	h.State = heartbeat.StateOn
	h.NextBeatAt = time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	if _, err := s.UpsertBinding(ctx, Binding{ProjectID: h.ProjectID, Channel: h.Channel, IdentityID: h.IdentityID, PeerID: h.PeerID, SessionID: "S1"}); err != nil {
		t.Fatal(err)
	}
	claim := func(row Heartbeat, sessionID string, want bool) {
		t.Helper()
		claimed, err := s.ClaimHeartbeat(ctx, row, sessionID, row.NextBeatAt.Add(time.Hour))
		if err != nil || claimed != want {
			t.Fatalf("claim = %t, %v; want %t", claimed, err, want)
		}
	}
	if err := s.PutHeartbeat(ctx, h); err != nil {
		t.Fatal(err)
	}
	claim(h, "other", false)
	claim(h, "S1", true)
	claim(h, "S1", false)
	h.NextBeatAt = h.NextBeatAt.Add(time.Hour)
	stale := h
	h.Every = 30 * time.Minute
	h.AgendaFile = "reports.md"
	h.Window = &heartbeat.Window{Start: 180, End: 1250}
	h.WeekdaysOnly = true
	h.Model = "test-model"
	if err := s.PutHeartbeat(ctx, h); err != nil {
		t.Fatal(err)
	}
	claim(stale, "S1", false)
	claim(h, "S1", true)
	h.NextBeatAt = h.NextBeatAt.Add(time.Hour)
	off := h
	off.State = heartbeat.StateOff
	if err := s.PutHeartbeat(ctx, off); err != nil {
		t.Fatal(err)
	}
	claim(h, "S1", false)
}
