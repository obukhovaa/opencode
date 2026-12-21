package langfuse

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel/attribute"
)

// Langfuse v4 aggregates individual observations. Filtering by either user
// or session must include the generation that owns the usage and cost.
func TestObservationAttribution(t *testing.T) {
	c, recorder := newTestClient()
	params := TraceParams{
		Name:              "turn",
		SessionID:         "conversation",
		UserID:            "user",
		Release:           "v1",
		Tags:              []string{"team:test", "flow:demo"},
		MetadataNamespace: "app",
		Metadata: map[string]any{
			"requester": "owner", "flow_id": "demo",
			"payload": "private", "other.team": "private",
		},
		Input: "prompt",
	}
	ctx := c.TraceStart(context.Background(), params)
	params.Tags[0] = "changed"
	params.Metadata["requester"] = "changed"
	gen := c.GenerationStart(ctx, GenerationParams{Name: "model", Model: "example"})
	gen.SetUsage(&Usage{Input: 4, Output: 3, Total: 7, TotalCost: 0.125})
	gen.End()
	tool := c.ToolStart(ctx, ToolParams{Name: "wrapper"})
	c.ToolStart(context.Background(), ToolParams{Name: "nested", Parent: tool}).End()
	tool.End()
	c.BackgroundWaitStart(ctx, BackgroundWaitParams{SessionID: "local"}).End()
	child := c.TraceStart(ctx, TraceParams{
		Name: "child", IsChild: true, SessionID: "local", UserID: "other",
		MetadataNamespace: "app",
		Metadata:          map[string]any{"requester": "subagent", "agent_id": "explorer"},
	})
	c.GenerationStart(child, GenerationParams{Name: "child-model"}).End()
	c.TraceEnd(child)
	c.TraceEnd(ctx)

	spans := recorder.Ended()
	if len(spans) != 7 {
		t.Fatalf("got %d spans, want 7", len(spans))
	}
	for _, s := range spans {
		attrs := attribute.NewSet(s.Attributes()...)
		for key, want := range map[attribute.Key]string{
			"langfuse.session.id": "conversation", "langfuse.user.id": "user", "langfuse.release": "v1",
			"langfuse.trace.name": "turn",
		} {
			if v, ok := attrs.Value(key); !ok || v.AsString() != want {
				t.Errorf("%s: %s = %v, want %q", s.Name(), key, v, want)
			}
		}
		if tags, ok := attrs.Value("langfuse.trace.tags"); !ok || !slices.Equal(tags.AsStringSlice(), []string{"team:test", "flow:demo"}) {
			t.Errorf("%s: wrong tags %v", s.Name(), tags)
		}
		if s.Name() != "turn" {
			for k, want := range map[string]string{"app.requester": "owner", "app.flow_id": "demo"} {
				if v, ok := attrs.Value(attribute.Key("langfuse.trace.metadata." + k)); !ok || v.AsString() != want {
					t.Errorf("%s: lost trace attribution %s", s.Name(), k)
				}
			}
			for _, k := range []attribute.Key{"langfuse.trace.input", "langfuse.trace.metadata.app.payload", "langfuse.trace.metadata.app.other.team"} {
				if attrs.HasValue(k) {
					t.Errorf("%s: copied root payload %s", s.Name(), k)
				}
			}
		}
		if s.Name() == "child" && attrs.HasValue("langfuse.trace.metadata.app.agent_id") {
			t.Error("nested agent metadata escaped to trace scope")
		}
		for _, k := range []attribute.Key{"langfuse.observation.usage_details", "langfuse.observation.cost_details"} {
			if attrs.HasValue(k) != (s.Name() == "model") {
				t.Errorf("%s: incorrect ownership of %s", s.Name(), k)
			}
		}
	}
	if v, _ := attrValue(spans, "child", "langfuse.observation.metadata.app.requester"); v != "subagent" {
		t.Errorf("child requester = %q", v)
	}
}

// Explicit tool parents determine both trace topology and attribution, even
// if the caller now has another run's context.
func TestObservationAttributionIsolation(t *testing.T) {
	c, recorder := newTestClient()
	a := c.TraceStart(context.Background(), TraceParams{Name: "first", SessionID: "first", UserID: "one"})
	b := c.TraceStart(a, TraceParams{Name: "second", SessionID: "second"})
	parent := c.ToolStart(a, ToolParams{Name: "parent"})
	c.ToolStart(b, ToolParams{Name: "explicit", Parent: parent}).End()
	parent.End()
	c.GenerationStart(b, GenerationParams{Name: "new-root"}).End()
	c.TraceEnd(b)
	c.TraceEnd(a)
	detached := c.TraceStart(context.Background(), TraceParams{Name: "detached", IsChild: true, SessionID: "own"})
	c.GenerationStart(detached, GenerationParams{Name: "own-model"}).End()
	c.TraceEnd(detached)
	c.GenerationStart(context.Background(), GenerationParams{Name: "unbound"}).End()
	for _, tt := range []struct{ name, session, user, traceName string }{
		{"explicit", "first", "one", "first"},
		{"new-root", "second", "", "second"},
		{"own-model", "own", "", "detached"},
		{"unbound", "", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for k, want := range map[string]string{"langfuse.session.id": tt.session, "langfuse.user.id": tt.user, "langfuse.trace.name": tt.traceName} {
				got, ok := attrValue(recorder.Ended(), tt.name, k)
				if got != want || ok != (want != "") {
					t.Errorf("%s = %q, present %v, want %q", k, got, ok, want)
				}
			}
		})
	}
}

func TestConcurrentObservationAttribution(t *testing.T) {
	c, recorder := newTestClient()
	var wg sync.WaitGroup
	const runs = 16
	for i := range runs {
		wg.Go(func() {
			id := fmt.Sprint(i)
			ctx := c.TraceStart(context.Background(), TraceParams{Name: "turn", SessionID: id})
			c.GenerationStart(ctx, GenerationParams{Name: id}).End()
			c.TraceEnd(ctx)
		})
	}
	wg.Wait()
	spans := recorder.Ended()
	if len(spans) != 2*runs {
		t.Fatalf("got %d spans, want %d", len(spans), 2*runs)
	}
	for _, s := range spans {
		if s.Name() == "turn" {
			continue
		}
		attrs := attribute.NewSet(s.Attributes()...)
		if id, ok := attrs.Value("langfuse.session.id"); !ok || id.AsString() != s.Name() {
			t.Errorf("generation %q attributed to %v", s.Name(), id)
		}
	}
}

func TestObservationAttributionRedaction(t *testing.T) {
	withRedaction(t, nil)
	c, record := newTestClient()
	ctx := c.TraceStart(context.Background(), TraceParams{Name: "turn", Metadata: map[string]any{"requester": fakePAT}})
	c.GenerationStart(ctx, GenerationParams{Name: "model"}).End()
	c.TraceEnd(ctx)
	root, _ := attrValue(record.Ended(), "turn", "langfuse.trace.metadata.requester")
	got, ok := attrValue(record.Ended(), "model", "langfuse.trace.metadata.requester")
	if !ok || got == "" || got != root || strings.Contains(got, fakePAT) {
		t.Error("generation must reuse the redacted requester")
	}
}
