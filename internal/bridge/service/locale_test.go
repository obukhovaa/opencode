package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/opencode-ai/opencode/internal/bridge"
)

func TestBridgeLocale(t *testing.T) {
	svc := &Service{app: twoAgentApp(&stubSessions{}, &busyRetryStubAgent{}, &busyRetryStubAgent{})}
	for _, tc := range []struct{ locale, title, marker, done string }{
		{"", "Available agents", "active", "✓ Done · 0 tool calls · 4s"},
		{"unknown", "Available agents", "active", "✓ Done · 0 tool calls · 4s"},
		{"ru", "Доступные агенты", "активен", "✓ Готово · Вызовов инструментов: 0 · 4 с"},
	} {
		t.Setenv("OPENCODE_BRIDGE_LOCALE", tc.locale)
		r := svc.cmdAgent(context.Background(), bridge.Inbound{})
		if r.Hint.Title != tc.title || r.Hint.ActiveLabel != tc.marker || r.Hint.Items[0].Marker != tc.marker || r.Hint.Items[1].Marker != "" || !strings.Contains(r.Text, "coder ("+tc.marker+")") {
			t.Fatalf("locale %q: %#v", tc.locale, r)
		}
		p := fixedClock(4 * time.Second)
		p.final = progressStatusOK
		if got := p.headerLocked(); got != tc.done {
			t.Fatalf("got %q, want %q", got, tc.done)
		}
	}
}
func TestRussianBridgeProgress(t *testing.T) {
	t.Setenv("OPENCODE_BRIDGE_LOCALE", "ru")
	p := fixedClock(72 * time.Second)
	if p.headerLocked() != "⏳ Обдумываю…" {
		t.Fatal(p.headerLocked())
	}
	p.toolStarted("1", "read", "")
	if got := p.headerLocked(); !strings.Contains(got, "Выполняется read") || !strings.HasSuffix(got, "1 мин 12 с") {
		t.Fatal(got)
	}
	p.toolStarted("2", "edit", "")
	if !strings.Contains(p.headerLocked(), "инструментов: 2") {
		t.Fatal(p.headerLocked())
	}
	p.final = progressStatusError
	p.failed = 1
	p.runErrorReason = "detail"
	if got := p.headerLocked(); !strings.HasPrefix(got, "✗ Ошибка выполнения") || !strings.Contains(got, "Ошибок: 1") || !strings.HasSuffix(got, "detail") {
		t.Fatal(got)
	}
	p.final = progressStatusStopped
	if !strings.HasPrefix(p.headerLocked(), "■ Остановлено") {
		t.Fatal(p.headerLocked())
	}
}
