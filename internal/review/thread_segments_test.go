package review

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"giteye/internal/gitea"
	"giteye/internal/llm"
)

func TestReviewThreadReplyInSegmentsSynthesizesReplyWithinLimit(t *testing.T) {
	var diff strings.Builder
	diff.WriteString("diff --git a/file.go b/file.go\n--- a/file.go\n+++ b/file.go\n@@ -0,0 +1,80 @@\n")
	for line := range 80 {
		fmt.Fprintf(&diff, "+func added%d() {}\n", line)
	}
	root := gitea.Comment{ID: 10, Body: "Check this change", User: gitea.User{Login: "giteye"}, ReviewID: 2, Path: "file.go", Position: 4}
	reply := gitea.Comment{ID: 11, Body: "I fixed it", User: gitea.User{Login: "alice"}, ReviewID: 2, Path: "file.go", Position: 4}
	const historyMarker = "Earlier review history"
	const limit = 1400
	calls := 0
	var finalReply = "The changes address the finding."
	review := func(_ context.Context, system, user string, _ []llm.Tool, _ func(context.Context, string, map[string]any) (any, error), _ ...string) (llm.Result, error) {
		calls++
		if len(user) > limit {
			t.Fatalf("model input is %d bytes, exceeds limit %d", len(user), limit)
		}
		if !strings.Contains(user, historyMarker) {
			t.Fatalf("model input is missing prior review history: %s", user)
		}
		if strings.Contains(system, "Answer the active inline thread") {
			return llm.Result{Event: "COMMENT", ThreadReply: &finalReply}, nil
		}
		return llm.Result{Event: "COMMENT", Summary: "Reviewed this segment."}, nil
	}

	result, err := reviewThreadReplyInSegments(context.Background(), "system", "owner", "repo", contextData{
		PR:      gitea.PullRequest{Number: 4, Title: "Change"},
		Diff:    diff.String(),
		Reviews: []gitea.Review{{Body: historyMarker, User: gitea.User{Login: "bob"}, State: "COMMENTED"}},
	}, root, reply, []gitea.Comment{root, reply}, limit, nil, nil, review)
	if err != nil {
		t.Fatal(err)
	}
	if calls < 3 {
		t.Fatalf("model called %d times, want multiple segment reviews and synthesis", calls)
	}
	if result.ThreadReply == nil || *result.ThreadReply != finalReply {
		t.Fatalf("thread reply = %v, want %q", result.ThreadReply, finalReply)
	}
}
