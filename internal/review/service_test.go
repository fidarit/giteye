package review

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"giteye/internal/config"
	"giteye/internal/diffvalidate"
	"giteye/internal/gitea"
	"giteye/internal/llm"
	"giteye/internal/webhook"
)

func TestHealthz(t *testing.T) {
	service, err := NewService(config.Config{
		Gitea: config.Gitea{URL: "https://gitea.example.test", Token: "token"},
		AI:    config.AI{BaseURL: "https://ai.example.test/v1", APIKey: "key", Model: "test-model"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	service.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/healthz", nil))
	if response.Code != 200 {
		t.Fatalf("health endpoint returned %d", response.Code)
	}
}

func TestValidateReviewOutput(t *testing.T) {
	tests := []struct {
		name     string
		event    string
		summary  string
		comments []gitea.InlineComment
		wantErr  bool
	}{
		{name: "empty approval is valid", event: "APPROVE"},
		{name: "empty comment is invalid", event: "COMMENT", wantErr: true},
		{name: "summary is valid", event: "COMMENT", summary: "Looks good"},
		{name: "inline finding is valid", event: "COMMENT", comments: []gitea.InlineComment{{Path: "main.go", Line: 1, Body: "Bug"}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateReviewOutput(test.event, test.summary, test.comments)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateReviewOutput() error = %v, wantErr %v", err, test.wantErr)
			}
		})
	}
}

func TestReviewWithValidationRetriesInvalidOutput(t *testing.T) {
	var calls int
	var retryInstruction string
	review := func(_ context.Context, _, _ string, _ []llm.Tool, _ func(context.Context, string, map[string]any) (any, error), instructions ...string) (llm.Result, error) {
		calls++
		if calls == 2 {
			retryInstruction = strings.Join(instructions, " ")
			return llm.Result{Event: "APPROVE"}, nil
		}
		return llm.Result{Event: "COMMENT"}, nil
	}
	result, err := reviewWithValidation(context.Background(), "system", "user", "", false, nil, nil, review)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("review called %d times, want 2", calls)
	}
	if !strings.Contains(retryInstruction, "Retry once") {
		t.Fatalf("retry instruction %q does not explain the invalid response", retryInstruction)
	}
	if result.Event != "APPROVE" {
		t.Fatalf("result event = %q, want APPROVE", result.Event)
	}
}

func TestReviewWithValidationAcceptsThreadReply(t *testing.T) {
	calls := 0
	review := func(_ context.Context, _, _ string, _ []llm.Tool, _ func(context.Context, string, map[string]any) (any, error), _ ...string) (llm.Result, error) {
		calls++
		reply := "This is a valid thread reply."
		return llm.Result{Event: "COMMENT", ThreadReply: &reply}, nil
	}
	result, err := reviewWithValidation(context.Background(), "system", "user", "", true, nil, nil, review)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("review called %d times, want 1", calls)
	}
	if result.ThreadReply == nil || *result.ThreadReply != "This is a valid thread reply." {
		t.Fatalf("thread reply = %v, want valid reply", result.ThreadReply)
	}
}

func TestSegmentedReviewSummariesStayScoped(t *testing.T) {
	tests := []struct {
		name    string
		results []llm.Result
		want    []string
	}{
		{
			name: "empty segment alongside finding",
			results: []llm.Result{
				{Summary: "No actionable problems found in the shown segment."},
				{Summary: "The changed path can panic.", Comments: []llm.Comment{{Path: "main.go", Line: 12, Body: "This can panic."}}},
			},
			want: []string{"Diff segment 1/2: No actionable problems found in the shown segment.", "Diff segment 2/2: The changed path can panic."},
		},
		{
			name: "no findings in any segment",
			results: []llm.Result{
				{Summary: "No actionable problems found in the shown segment."},
				{Summary: "No actionable issues found."},
			},
			want: []string{"Diff segment 1/2: No actionable problems found in the shown segment.", "Diff segment 2/2: No actionable issues found."},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := aggregateChunkSummaries(test.results)
			for _, want := range test.want {
				if !strings.Contains(got, want) {
					t.Errorf("combined summary %q does not contain %q", got, want)
				}
			}
			if test.name == "empty segment alongside finding" && strings.Count(got, "Diff segment") != 2 {
				t.Errorf("combined summary %q does not keep both segment scopes", got)
			}
		})
	}
}

func TestReviewContextPutsHistoryBeforeDiff(t *testing.T) {
	d := contextData{
		Diff:    "diff-marker",
		Reviews: []gitea.Review{{Body: "history-marker"}},
	}
	context := reviewContext("owner", "repo", d, "bot", true)
	if strings.Index(context, "history-marker") > strings.Index(context, "diff-marker") {
		t.Fatal("review context puts the diff before review history")
	}
}

func TestFilterIssueComments(t *testing.T) {
	comments := []gitea.Comment{
		{ID: 1, User: gitea.User{Login: "CI-Bot"}},
		{ID: 2, User: gitea.User{Login: "alice"}},
	}
	filtered := filterIssueComments(comments, []string{"ci-bot"})
	if len(filtered) != 1 || filtered[0].ID != 2 {
		t.Fatalf("unexpected filtered comments: %+v", filtered)
	}
}

func TestSplitDiffPreservesChangedLineAnchors(t *testing.T) {
	diff := "diff --git a/main.go b/main.go\nindex 000..111 100644\n--- a/main.go\n+++ b/main.go\n" +
		"@@ -1,2 +1,3 @@\n package main\n+func first() {}\n \n" +
		"@@ -10,2 +11,3 @@ function\n func existing() {}\n+func second() {}\n end\n"
	chunks, err := splitDiff(diff, 145)
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) < 2 {
		t.Fatalf("splitDiff() returned %d chunks, want multiple", len(chunks))
	}
	want := diffvalidate.DiffLines(diff)
	got := make(map[string]map[int]struct{})
	for _, chunk := range chunks {
		if len(chunk) > 145 {
			t.Errorf("chunk has %d bytes, exceeds limit", len(chunk))
		}
		for path, lines := range diffvalidate.DiffLines(chunk) {
			if got[path] == nil {
				got[path] = make(map[int]struct{})
			}
			for line := range lines {
				got[path][line] = struct{}{}
			}
		}
	}
	for path, lines := range want {
		for line := range lines {
			if _, ok := got[path][line]; !ok {
				t.Errorf("split chunks lost changed line %s:%d", path, line)
			}
		}
	}
}

func TestSplitDiffRejectsImpossibleBudgets(t *testing.T) {
	if _, err := splitDiff("", 100); err == nil {
		t.Fatal("splitDiff() accepted an empty diff")
	}
	diff := "diff --git a/main.go b/main.go\n--- a/main.go\n+++ b/main.go\n@@ -1 +1 @@\n-old\n+new\n"
	if _, err := splitDiff(diff, 8); err == nil {
		t.Fatal("splitDiff() accepted a hunk larger than the available context")
	}
}

func TestSplitDiffPreservesZeroLengthHunkStarts(t *testing.T) {
	tests := []struct {
		name string
		hunk string
		line string
		want string
	}{
		{name: "insertion", hunk: "@@ -3,0 +4,1 @@", line: "+added\n", want: "@@ -3,0 +4,1 @@"},
		{name: "deletion", hunk: "@@ -4,1 +3,0 @@", line: "-removed\n", want: "@@ -4,1 +3,0 @@"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			diff := "diff --git a/file.txt b/file.txt\n--- a/file.txt\n+++ b/file.txt\n" + test.hunk + "\n" + test.line
			chunks, err := splitDiff(diff, 1024)
			if err != nil {
				t.Fatal(err)
			}
			if len(chunks) != 1 {
				t.Fatalf("splitDiff() returned %d chunks, want 1", len(chunks))
			}
			if !strings.Contains(chunks[0], test.want) {
				t.Errorf("split hunk header = %q, want %q", chunks[0], test.want)
			}
		})
	}
}

func TestHasUnresolvedBotComments(t *testing.T) {
	resolver := &gitea.User{Login: "alice"}
	tests := []struct {
		name     string
		comments []gitea.Comment
		want     bool
	}{
		{name: "no bot comments"},
		{name: "unresolved bot finding", comments: []gitea.Comment{{User: gitea.User{Login: "giteye"}, ReviewID: 1, Path: "a.go", Position: 4}}, want: true},
		{name: "resolved thread including bot reply", comments: []gitea.Comment{
			{User: gitea.User{Login: "giteye"}, ReviewID: 1, Path: "a.go", Position: 4, Resolver: resolver},
			{User: gitea.User{Login: "giteye"}, ReviewID: 1, Path: "a.go", Position: 4},
		}},
		{name: "another unresolved bot thread", comments: []gitea.Comment{
			{User: gitea.User{Login: "giteye"}, ReviewID: 1, Path: "a.go", Position: 4, Resolver: resolver},
			{User: gitea.User{Login: "giteye"}, ReviewID: 2, Path: "b.go", Position: 8},
		}, want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := hasUnresolvedBotComments(test.comments, "giteye"); got != test.want {
				t.Fatalf("hasUnresolvedBotComments() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestResolvableBotCommentIDs(t *testing.T) {
	resolver := &gitea.User{Login: "alice"}
	comments := []gitea.Comment{
		{ID: 10, Body: "old finding", User: gitea.User{Login: "giteye"}, ReviewID: 1, Path: "a.go", Position: 4, CreatedAt: "2026-11-17T04:40:00Z"},
		{ID: 11, Body: "bot reply", User: gitea.User{Login: "giteye"}, ReviewID: 1, Path: "a.go", Position: 4, CreatedAt: "2026-11-17T04:45:00Z"},
		{ID: 20, Body: "already resolved", User: gitea.User{Login: "giteye"}, ReviewID: 2, Path: "b.go", Position: 8, Resolver: resolver},
		{ID: 30, Body: "user finding", User: gitea.User{Login: "alice"}, ReviewID: 3, Path: "c.go", Position: 12},
	}
	requested := []int64{10, 11, 20, 30, 999, 10}
	got := resolvableBotCommentIDs(comments, "giteye", requested)
	if len(got) != 1 || got[0] != 10 {
		t.Fatalf("resolvableBotCommentIDs() = %v, want [10]", got)
	}
}

func TestReviewContextMarksOnlyOpenBotFindingRoots(t *testing.T) {
	resolver := &gitea.User{Login: "alice"}
	d := contextData{
		ReviewComments: []gitea.Comment{
			{ID: 10, Body: "open finding", User: gitea.User{Login: "giteye"}, ReviewID: 1, Path: "a.go", Position: 4},
			{ID: 11, Body: "bot reply", User: gitea.User{Login: "giteye"}, ReviewID: 1, Path: "a.go", Position: 4},
			{ID: 20, Body: "resolved finding", User: gitea.User{Login: "giteye"}, ReviewID: 2, Path: "b.go", Position: 8, Resolver: resolver},
		},
	}
	got := reviewContext("owner", "repo", d, "giteye", true)
	if !strings.Contains(got, "Comment ID: 10 by giteye (Giteye) (OPEN Giteye inline finding; do not duplicate if the same issue remains): open finding") {
		t.Fatalf("open finding root was not marked in review context:\n%s", got)
	}
	if strings.Contains(got, "Comment ID: 11 by giteye (Giteye) (OPEN Giteye inline finding") || strings.Contains(got, "Comment ID: 20 by giteye (Giteye) (OPEN Giteye inline finding") {
		t.Fatalf("bot reply or resolved finding was marked as an open root:\n%s", got)
	}
}

func TestReplyLookupRequiresBotCommentAtSameReviewPosition(t *testing.T) {
	comments := []gitea.Comment{
		{ID: 10, Body: "bot finding", User: gitea.User{Login: "giteye"}, ReviewID: 7, Path: "main.go", Position: 14, CreatedAt: "2026-11-17T04:40:00Z"},
		{ID: 11, Body: "user reply", User: gitea.User{Login: "alice"}, ReviewID: 7, Path: "main.go", Position: 14, CreatedAt: "2026-11-17T04:48:23Z"},
	}
	root, reply, ok := resolveThreadReply(webhook.Comment{ID: 11}, "alice", comments, "giteye")
	if !ok || root.ID != 10 || reply.ID != 11 {
		t.Fatalf("expected root/reply 10/11, got %#v/%#v, %v", root, reply, ok)
	}
	if context := threadContext(root, reply, comments); !strings.Contains(context, "current reply") {
		t.Fatalf("thread context did not include the current reply: %s", context)
	}
	comments[0].User = gitea.User{Login: "mallory"}
	if _, _, ok := resolveThreadReply(webhook.Comment{ID: 11}, "alice", comments, "giteye"); ok {
		t.Fatal("reply to non-bot comment was treated as an active bot thread")
	}
	comments[0].User = gitea.User{Login: "giteye"}
	comments = append(comments,
		gitea.Comment{ID: 12, Body: "first bot reply", User: gitea.User{Login: "giteye"}, ReviewID: 7, Path: "main.go", Position: 14, CreatedAt: "2026-11-17T04:49:00Z"},
		gitea.Comment{ID: 13, Body: "later user reply", User: gitea.User{Login: "alice"}, ReviewID: 7, Path: "main.go", Position: 14, CreatedAt: "2026-11-17T04:50:00Z"},
	)
	root, reply, ok = resolveThreadReply(webhook.Comment{ID: 13}, "alice", comments, "giteye")
	if !ok || root.ID != 10 || reply.ID != 13 {
		t.Fatalf("expected original bot finding/current user reply 10/13, got %#v/%#v, %v", root, reply, ok)
	}
	context := threadContext(root, reply, comments)
	for _, expected := range []string{
		"Root comment ID: 10 by Giteye: bot finding",
		"Reply ID: 11 by alice: user reply",
		"Reply ID: 12 by giteye: first bot reply",
		"Reply ID: 13 by alice (current reply): later user reply",
	} {
		if !strings.Contains(context, expected) {
			t.Errorf("thread context missing %q:\n%s", expected, context)
		}
	}
	if strings.Index(context, "#11") > strings.Index(context, "#12") || strings.Index(context, "#12") > strings.Index(context, "#13") {
		t.Errorf("thread replies are not chronological:\n%s", context)
	}
}

func TestUnrelatedCommentDoesNotPreemptActiveReview(t *testing.T) {
	comments := []gitea.Comment{{
		ID: 11, User: gitea.User{Login: "alice"}, ReviewID: 7, Path: "main.go", Position: 14,
	}}
	if isBotThreadReply(webhook.Comment{ID: 11}, "alice", comments, "giteye") {
		t.Fatal("comment without a Giteye root was accepted as a thread reply")
	}

	manager := NewManager(1)
	started := make(chan struct{})
	canceled := make(chan struct{}, 1)
	manager.Start(context.Background(), "repo#1", "review", func(ctx context.Context) {
		close(started)
		<-ctx.Done()
		canceled <- struct{}{}
	})
	wait(t, started)

	// Invalid thread replies are filtered before Manager.Start, so the active
	// review must remain running.
	if isBotThreadReply(webhook.Comment{ID: 11}, "alice", comments, "giteye") {
		manager.Start(context.Background(), "repo#1", "comment", func(context.Context) {})
	}

	select {
	case <-canceled:
		t.Fatal("unrelated comment canceled the active review")
	case <-time.After(20 * time.Millisecond):
	}
	manager.Shutdown(context.Background())
}

func TestReviewWithValidationRejectsRepeatedEmptyComment(t *testing.T) {
	calls := 0
	review := func(_ context.Context, _, _ string, _ []llm.Tool, _ func(context.Context, string, map[string]any) (any, error), _ ...string) (llm.Result, error) {
		calls++
		return llm.Result{Event: "COMMENT"}, nil
	}
	_, err := reviewWithValidation(context.Background(), "system", "user", "", false, nil, nil, review)
	if err == nil || calls != 2 {
		t.Fatalf("expected failure after two empty comments, got calls=%d, error=%v", calls, err)
	}
}
