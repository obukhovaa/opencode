package dialog

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	questionpkg "github.com/opencode-ai/opencode/internal/question"
)

func TestQuestionDialogWidthIncludesBordersAndWrapsLongText(t *testing.T) {
	for _, width := range []int{40, 80, 121, 256} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			q := NewQuestionDialogCmp()
			// The terminal normally resizes before any question has arrived.
			q.Update(tea.WindowSizeMsg{Width: width, Height: 100})
			q.SetQuestion(questionpkg.Request{ID: "q", Questions: []questionpkg.Prompt{{
				Question: strings.Repeat("Long question with 日本語 and emoji 🧭. ", 12),
				Options:  []questionpkg.Option{{Label: strings.Repeat("label", 30), Description: strings.Repeat("A description with spaces. ", 15)}},
			}}})
			for _, custom := range []bool{false, true} {
				if custom {
					q.Update(tea.KeyPressMsg{Code: tea.KeyTab})
					q.(*questionDialogCmp).customInput.SetValue(strings.Repeat("custom answer ", 30))
				}
				view := ansi.Strip(q.View().Content)
				want := width * 4 / 5
				if got := lipgloss.Width(view); got != want {
					t.Fatalf("custom=%v: dialog width %d, want %d", custom, got, want)
				}
				lines := strings.Split(view, "\n")
				for i, line := range lines {
					if lipgloss.Width(line) != want {
						t.Fatalf("row %d has wrong width: %q", i, line)
					}
					if i > 0 && i < len(lines)-1 && (!strings.HasPrefix(line, "│") || !strings.HasSuffix(line, "│")) {
						t.Fatalf("row %d lost a border: %q", i, line)
					}
				}
			}
			q.Update(tea.WindowSizeMsg{Width: 100, Height: 100})
			if got := lipgloss.Width(q.View().Content); got != 80 {
				t.Fatalf("resize: width %d", got)
			}
		})
	}
}

func TestQuestionDialogShowsMessageAboveQuestion(t *testing.T) {
	q := NewQuestionDialogCmp()
	q.Update(tea.WindowSizeMsg{Width: 100, Height: 60})
	q.SetQuestion(questionpkg.Request{ID: "q", Message: "Your setup is on step 3: configure the paywall.", Questions: []questionpkg.Prompt{{
		Question: "Take you there?",
		Options:  []questionpkg.Option{{Label: "Yes", Description: "Open it"}},
	}}})
	view := ansi.Strip(q.View().Content)
	msgAt := strings.Index(view, "Your setup is on step 3")
	questionAt := strings.Index(view, "Take you there?")
	if msgAt < 0 || questionAt < 0 || msgAt > questionAt {
		t.Fatalf("message at %d, question at %d; want the message above the question:\n%s", msgAt, questionAt, view)
	}
	want := 100 * 4 / 5
	for i, line := range strings.Split(view, "\n") {
		if lipgloss.Width(line) != want {
			t.Fatalf("row %d has width %d, want %d: %q", i, lipgloss.Width(line), want, line)
		}
	}
}

func TestQuestionDialogCapsLongMessage(t *testing.T) {
	for _, height := range []int{20, 24, 40} {
		t.Run(fmt.Sprint(height), func(t *testing.T) {
			q := NewQuestionDialogCmp()
			q.Update(tea.WindowSizeMsg{Width: 100, Height: height})
			q.SetQuestion(questionpkg.Request{ID: "q", Message: strings.Repeat("A finding paragraph that wraps across the dialog width.\n\n", 30), Questions: []questionpkg.Prompt{{
				Question: "Take you there?",
				Options:  []questionpkg.Option{{Label: "Yes", Description: "Open it"}, {Label: "No", Description: "Stay"}},
			}}})
			view := ansi.Strip(q.View().Content)
			if got := lipgloss.Height(view); got > height {
				t.Fatalf("dialog height %d exceeds window height %d:\n%s", got, height, view)
			}
			for _, want := range []string{"Question", "A finding paragraph", "…", "Take you there?", "Yes", "esc dismiss"} {
				if !strings.Contains(view, want) {
					t.Errorf("view lacks %q:\n%s", want, view)
				}
			}
			for i, line := range strings.Split(view, "\n") {
				if lipgloss.Width(line) != 80 {
					t.Fatalf("row %d has width %d, want 80: %q", i, lipgloss.Width(line), line)
				}
			}
		})
	}
}
