package review

import (
	"strings"
	"testing"

	"giteye/internal/gitea"
)

func TestReviewHistoryChronologyAndPushCommit(t *testing.T) {
	d := contextData{
		Timeline:       []gitea.TimelineEvent{{ID: 1, Type: "pull_push", Body: `{"is_force_push":false,"commit_ids":["abc"]}`, CreatedAt: "2026-01-01T10:00:00Z"}},
		CommitMessages: map[string]string{"abc": "fix: validate input"},
		IssueComments:  []gitea.Comment{{ID: 2, Body: "discussion after push", CreatedAt: "2026-01-01T11:00:00Z"}},
		ReviewComments: []gitea.Comment{{ID: 3, ReviewID: 4, Path: "x.go", Position: 10, Body: "inline before push", User: gitea.User{Login: "bot"}, CreatedAt: "2026-01-01T09:00:00Z"}},
	}
	got := reviewHistory(d, "bot")
	a := strings.Index(got, "inline before push")
	b := strings.Index(got, "Commit abc: fix: validate input")
	c := strings.Index(got, "discussion after push")
	if a < 0 || b <= a || c <= b {
		t.Fatalf("events not in chronological order: %s", got)
	}
	if !strings.Contains(got, "review ID: 4, path: x.go, position: 10") {
		t.Fatalf("inline thread coordinates missing: %s", got)
	}
}

func TestTimelinePushKeepsUnknownCommit(t *testing.T) {
	e := gitea.TimelineEvent{Type: "pull_push", Body: `{"is_force_push":true,"commit_ids":["old-sha"]}`}
	got := formatTimelineEvent(e, nil)
	if !strings.Contains(got, "force-pushed") || !strings.Contains(got, "old-sha") {
		t.Fatalf("push information was lost: %s", got)
	}
}

func TestTimelineRegularPushOmitsForceAndEventID(t *testing.T) {
	e := gitea.TimelineEvent{ID: 42, Type: "pull_push", Body: `{"is_force_push":false,"commit_ids":["sha"]}`, User: gitea.User{Login: "alice"}}
	got := formatTimelineEvent(e, nil)
	if got != "alice pushed:\n  Commit sha\n" {
		t.Fatalf("unexpected push representation: %q", got)
	}
}
