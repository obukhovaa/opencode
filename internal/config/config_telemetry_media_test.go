package config

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
)

func TestConfig_TelemetryMediaViperRoundTrip(t *testing.T) {
	v := viper.New()
	v.SetConfigType("json")
	if err := v.ReadConfig(strings.NewReader(`{"telemetry":{"media":{"enabled":true,"agents":["Scenario-*","coder"],"uploadTimeoutSeconds":7}}}`)); err != nil {
		t.Fatal(err)
	}
	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Telemetry == nil || cfg.Telemetry.Media == nil {
		t.Fatal("media config dropped")
	}
	m := cfg.Telemetry.Media
	if !m.Enabled || !equalStrings(m.Agents, []string{"Scenario-*", "coder"}) || m.UploadTimeout() != 7*time.Second {
		t.Fatalf("media config mismatch: %#v", m)
	}
}

func TestConfig_TelemetryMediaDefaultsAndNegativeTimeout(t *testing.T) {
	var absent *MediaTelemetryConfig
	if absent.UploadTimeout() != 15*time.Second {
		t.Fatal("wrong default")
	}
	for _, seconds := range []int{0, -1} {
		m := &MediaTelemetryConfig{UploadTimeoutSeconds: seconds}
		if err := validateTelemetryConfig(&TelemetryConfig{Media: m}); err != nil {
			t.Fatal(err)
		}
		if m.Enabled || len(m.Agents) != 0 || m.UploadTimeout() != 15*time.Second {
			t.Fatalf("invalid defaults: %#v", m)
		}
	}
}

func TestMediaTimeoutSaturatesWithoutOverflow(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("duration boundary exceeds 32-bit integer configuration")
	}
	const maxDuration = time.Duration(1<<63 - 1)
	boundary := int64(maxDuration / time.Second)
	for _, seconds := range []int64{boundary - 1, boundary, boundary + 1, 1<<63 - 1} {
		got := (&MediaTelemetryConfig{UploadTimeoutSeconds: int(seconds)}).UploadTimeout()
		want := maxDuration
		if seconds <= boundary {
			want = time.Duration(seconds) * time.Second
		}
		if got != want || got <= 0 {
			t.Fatalf("seconds=%d duration=%v want=%v", seconds, got, want)
		}
	}
}
