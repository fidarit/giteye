package review

import (
	"context"
	"errors"
	"strings"
	"testing"

	"giteye/internal/gitea"
	"giteye/internal/llm"
)

func TestSummarizeResolvedThreadsUsesOnlyShorterResults(t *testing.T) {
	root := gitea.Comment{ID: 1, ReviewID: 2, Path: "file.go", Position: 3, Body: strings.Repeat("finding ", 40), User: gitea.User{Login: "bot"}, Resolver: &gitea.User{Login: "alice"}}
	reply := gitea.Comment{ID: 4, ReviewID: 2, Path: root.Path, Position: root.Position, Body: "fixed by checking the input", User: gitea.User{Login: "alice"}}
	d := contextData{ReviewComments: []gitea.Comment{root, reply}}
	for _, tc := range []struct {
		name        string
		summary     string
		err         error
		wantSummary bool
	}{
		{name: "shorter", summary: "input validation was fixed", wantSummary: true},
		{name: "larger", summary: strings.Repeat("long ", 1000)},
		{name: "empty"},
		{name: "error", err: errors.New("unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			review := func(_ context.Context, _, _ string, _ []llm.Tool, _ func(context.Context, string, map[string]any) (any, error), _ ...string) (llm.Result, error) {
				return llm.Result{Summary: tc.summary}, tc.err
			}
			got, _ := summarizeResolvedThreads(context.Background(), d, "bot", 10000, review)
			text := reviewContext("owner", "repo", got, "bot", true)
			if tc.wantSummary {
				if !strings.Contains(text, tc.summary) || strings.Contains(text, reply.Body) {
					t.Fatalf("expected the summary in context: %s", text)
				}
			} else if !strings.Contains(text, root.Body) || !strings.Contains(text, reply.Body) {
				t.Fatalf("original thread was not retained: %s", text)
			}
		})
	}
}
