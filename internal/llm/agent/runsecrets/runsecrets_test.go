package runsecrets

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	val8k := strings.Repeat("a", MaxValueBytes)
	// {"A":"<8192>","B":"<n>"} encodes to exactly MaxEncodedBytes.
	n := MaxEncodedBytes - len(`{"A":"`) - MaxValueBytes - len(`","B":"`) - len(`"}`)
	atLimit := `{"A":"` + val8k + `","B":"` + strings.Repeat("b", n) + `"}`

	cases := []struct {
		name    string
		raw     string
		wantErr bool
		wantKey string
		wantLen int
	}{
		{name: "absent", raw: ``},
		{name: "null", raw: `null`},
		{name: "empty object", raw: `{}`},
		{name: "one key", raw: `{"KEY":"secret-K1"}`, wantLen: 1},
		{name: "value of exactly 8 bytes", raw: `{"KEY":"12345678"}`, wantLen: 1},
		{name: "at the limits", raw: atLimit, wantLen: 2},
		{name: "bad name", raw: `{"tls.crt":"secret-K1"}`, wantErr: true, wantKey: "tls.crt"},
		{name: "dash in name", raw: `{"api-key":"secret-K1"}`, wantErr: true, wantKey: "api-key"},
		{name: "leading digit", raw: `{"1KEY":"secret-K1"}`, wantErr: true, wantKey: "1KEY"},
		{name: "short value", raw: `{"TENANT":"42"}`, wantErr: true, wantKey: "TENANT"},
		{name: "empty value", raw: `{"EMPTY":""}`, wantErr: true, wantKey: "EMPTY"},
		{name: "value over 8 KiB", raw: `{"BIG":"` + val8k + `x"}`, wantErr: true, wantKey: "BIG"},
		{name: "number value", raw: `{"NUM":123456789}`, wantErr: true, wantKey: "NUM"},
		{name: "not an object", raw: `["secret-K1"]`, wantErr: true},
		{name: "string", raw: `"secret-K1"`, wantErr: true},
		{name: "map over 16 KiB encoded", raw: `{"A":"` + val8k + `","B":"` + strings.Repeat("b", n+1) + `"}`, wantErr: true},
		// HTML characters grow under json.Marshal: 3000 '<' are 18000 bytes.
		{name: "escapes count toward the cap", raw: `{"A":"` + strings.Repeat("<", 3000) + `"}`, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Parse(json.RawMessage(tc.raw))
			if tc.wantErr {
				var verr *ValidationError
				if !errors.As(err, &verr) {
					t.Fatalf("err = %v, want a ValidationError", err)
				}
				if verr.Key != tc.wantKey {
					t.Errorf("key = %q, want %q", verr.Key, tc.wantKey)
				}
				for _, v := range []string{"secret-K1", "123456789", val8k} {
					if strings.Contains(err.Error(), v) {
						t.Errorf("error quotes a value: %s", err)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) != tc.wantLen {
				t.Errorf("len = %d, want %d", len(got), tc.wantLen)
			}
		})
	}
}

func TestParseKeepsValuesAsSent(t *testing.T) {
	got, err := Parse(json.RawMessage(`{"KEY":"  secret-K1\n"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got["KEY"] != "  secret-K1\n" {
		t.Errorf("value altered: %q", got["KEY"])
	}
}

func TestExpand(t *testing.T) {
	t.Setenv("FROM_ENV", "env-value-123")
	t.Setenv("BOTH", "env-loses-to-secret")
	secrets := map[string]string{"KEY": "secret-K1", "BOTH": "secret-wins"}
	cases := []struct {
		in, want    string
		wantFromEnv []string
	}{
		{in: "Bearer $KEY", want: "Bearer secret-K1"},
		{in: "Bearer $FROM_ENV", want: "Bearer env-value-123", wantFromEnv: []string{"env-value-123"}},
		{in: "$BOTH", want: "secret-wins"},
		{in: "Bearer $MISSING_NAME_X", want: "Bearer $MISSING_NAME_X"},
		{in: "no refs", want: "no refs"},
		{in: "$KEY-$KEY", want: "secret-K1-secret-K1"},
		{in: "cost $5", want: "cost $5"},
		{in: "trailing $", want: "trailing $"},
		{in: "$KEYS", want: "$KEYS"},
	}
	for _, tc := range cases {
		got, fromEnv := Expand(tc.in, secrets)
		if got != tc.want {
			t.Errorf("Expand(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if strings.Join(fromEnv, ",") != strings.Join(tc.wantFromEnv, ",") {
			t.Errorf("Expand(%q) fromEnv = %v, want %v", tc.in, fromEnv, tc.wantFromEnv)
		}
	}
}

func TestReferences(t *testing.T) {
	got := References("Bearer $KEY and $OTHER_1 and $KEY again, $5")
	if strings.Join(got, ",") != "KEY,OTHER_1" {
		t.Errorf("References = %v", got)
	}
}

func TestReplacerRedactsRawEscapedAndNestedValues(t *testing.T) {
	r := NewReplacer([]string{"abc-secret", "abc-secret-long", `a&b"c-xyz`, "42"})
	cases := []struct{ in, want string }{
		{"x abc-secret-long y", "x [redacted] y"},
		{"x abc-secret y", "x [redacted] y"},
		{`{"v":"a&b\"c-xyz"}`, `{"v":"[redacted]"}`},
		{`{"v":"a&b\"c-xyz"}`, `{"v":"[redacted]"}`},
		{`raw a&b"c-xyz`, `raw [redacted]`},
		// Too short to be a secret: never redacted.
		{"answer 42", "answer 42"},
	}
	for _, tc := range cases {
		if got := r.Replace(tc.in); got != tc.want {
			t.Errorf("Replace(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if NewReplacer([]string{"", "short"}) != nil {
		t.Error("a replacer was built from values under the minimum")
	}
}

func TestRedactUsesContextCurrentAndEnvValues(t *testing.T) {
	t.Cleanup(func() { SetCurrent(nil) })
	ctx := WithSecrets(context.Background(), map[string]string{"KEY": "ctx-secret-1"})
	SetCurrent(map[string]string{"OTHER": "current-secret-2"})
	NoteResolved([]string{"env-secret-3", "tiny"})

	got := Redact(ctx, "a ctx-secret-1 b current-secret-2 c env-secret-3 d tiny")
	if got != "a [redacted] b [redacted] c [redacted] d tiny" {
		t.Errorf("Redact = %q", got)
	}
	SetCurrent(nil)
	if got := Redact(context.Background(), "current-secret-2"); got != "current-secret-2" {
		t.Errorf("a cleared map still redacts: %q", got)
	}
}

func TestWithSecretsCopiesAndSkipsEmpty(t *testing.T) {
	base := context.Background()
	if WithSecrets(base, nil) != base {
		t.Error("nil map changed the context")
	}
	m := map[string]string{"KEY": "secret-K1"}
	ctx := WithSecrets(base, m)
	m["KEY"] = "mutated"
	if FromContext(ctx)["KEY"] != "secret-K1" {
		t.Error("context shares the caller's map")
	}
}
