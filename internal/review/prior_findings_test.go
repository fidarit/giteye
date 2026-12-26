package review

import (
	"strings"
	"testing"

	"giteye/internal/gitea"
)

func TestPriorFindingContextContainsCompleteDiffAndReplies(t *testing.T) {
	root := gitea.Comment{ID: 1, ReviewID: 2, Path: "file.go", Position: 3, Body: "finding"}
	diff := "diff --git a/file.go b/file.go\n--- a/file.go\n+++ b/file.go\n@@ -1 +1 @@\n-old\n+" + strings.Repeat("x", 100000) + "\n"
	reply := gitea.Comment{ID: 4, ReviewID: 2, Path: root.Path, Position: 3, Body: "author reply"}
	got := priorFindingContext("owner", "repo", contextData{Diff: diff}, root, []gitea.Comment{root, reply})
	if !strings.Contains(got, diff) || !strings.Contains(got, reply.Body) {
		t.Fatal("finding context lost the file diff or thread reply")
	}
}

func TestHasBotReplyMatchesThreadAuthorAndBody(t *testing.T) {
	root := gitea.Comment{ID: 1, ReviewID: 2, Path: "file.go", Position: 3}
	reply := gitea.Comment{ID: 4, ReviewID: 2, Path: root.Path, Position: 3, Body: "answer", User: gitea.User{Login: "bot"}}
	if !hasBotReply([]gitea.Comment{root, reply}, root, "bot", "answer") {
		t.Fatal("existing reply was not found")
	}
	reply.Position++
	if hasBotReply([]gitea.Comment{reply}, root, "bot", "answer") {
		t.Fatal("reply in another thread matched")
	}
}

func TestReviewContextWithinLimitKeepsOpenFinding(t *testing.T) {
	root := gitea.Comment{ID: 1, ReviewID: 2, Path: "file.go", Position: 3, Body: "open finding", User: gitea.User{Login: "bot"}}
	d := contextData{ReviewComments: []gitea.Comment{root}, IssueComments: []gitea.Comment{{Body: strings.Repeat("irrelevant", 1000)}}}
	_, text, _, _ := reviewContextWithinLimit("owner", "repo", d, "bot", 1000)
	if !strings.Contains(text, root.Body) || strings.Contains(text, "irrelevant") {
		t.Fatal("history reduction lost the open finding or retained the oversized discussion")
	}
}

func TestReviewContextWithinLimitKeepsResolvedThread(t *testing.T) {
	root := gitea.Comment{ID: 1, ReviewID: 2, Path: "file.go", Position: 3, Body: "finding", User: gitea.User{Login: "bot"}, Resolver: &gitea.User{Login: "alice"}}
	reply := gitea.Comment{ID: 4, ReviewID: 2, Path: root.Path, Position: root.Position, Body: "decision explanation", User: gitea.User{Login: "alice"}}
	d := contextData{ReviewComments: []gitea.Comment{root, reply}, IssueComments: []gitea.Comment{{Body: strings.Repeat("irrelevant", 1000)}}}
	_, text, _, _ := reviewContextWithinLimit("owner", "repo", d, "bot", 1000)
	if !strings.Contains(text, root.Body) || !strings.Contains(text, reply.Body) || !strings.Contains(text, "RESOLVED Giteye inline thread") || strings.Contains(text, "irrelevant") {
		t.Fatal("history reduction lost the resolved thread or retained the oversized discussion")
	}
}

func TestPriorFindingHistoryIncludesAllDiscussionsWithoutDiff(t *testing.T) {
	d := contextData{
		Diff:          "secret diff marker",
		Reviews:       []gitea.Review{{ID: 1, Body: "review history"}},
		IssueComments: []gitea.Comment{{ID: 2, Body: "discussion"}},
		ReviewComments: []gitea.Comment{
			{ID: 3, ReviewID: 1, Path: "a.go", Position: 10, Body: "first thread", User: gitea.User{Login: "bot"}},
			{ID: 4, ReviewID: 2, Path: "b.go", Position: 20, Body: "second thread", User: gitea.User{Login: "bot"}, Resolver: &gitea.User{Login: "alice"}},
		},
	}
	got := priorFindingHistory(d, "bot")
	for _, part := range []string{"review history", "discussion", "first thread", "second thread", "path: a.go, position: 10", "path: b.go, position: 20", "OPEN Giteye", "RESOLVED Giteye"} {
		if !strings.Contains(got, part) {
			t.Errorf("history missing %q", part)
		}
	}
	if strings.Contains(got, d.Diff) {
		t.Fatal("history contains the PR diff")
	}
}

func TestValidatePriorFindingDecision(t *testing.T) {
	tests := []struct {
		name     string
		decision map[string]any
		valid    bool
	}{
		{"wrong ID", map[string]any{"comment_id": float64(8), "action": "leave"}, false},
		{"invalid action", map[string]any{"comment_id": float64(7), "action": "close"}, false},
		{"empty reply", map[string]any{"comment_id": float64(7), "action": "reply", "reply": " "}, false},
		{"valid reply", map[string]any{"comment_id": float64(7), "action": "reply", "reply": "Details"}, true},
		{"leave", map[string]any{"comment_id": float64(7), "action": "leave"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validatePriorFindingDecision(tt.decision, 7)
			if (err == nil) != tt.valid {
				t.Fatalf("validation error = %v", err)
			}
		})
	}
}
