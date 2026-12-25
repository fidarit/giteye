package review

import (
	"strings"
	"testing"
)

func TestDiffForPathKeepsAllHunksForMatchingFileOnly(t *testing.T) {
	diff := "diff --git a/first.go b/first.go\n--- a/first.go\n+++ b/first.go\n" +
		"@@ -1 +1 @@\n-old\n+new\n@@ -10 +10 @@\n-oldAgain\n+newAgain\n" +
		"diff --git a/second.go b/second.go\n--- a/second.go\n+++ b/second.go\n" +
		"@@ -1 +1 @@\n-old\n+new\n"

	got := diffForPath(diff, "first.go")
	if strings.Contains(got, "second.go") {
		t.Fatalf("filtered diff includes another file:\n%s", got)
	}
	if strings.Count(got, "@@ ") != 2 {
		t.Fatalf("filtered diff has %d hunks, want both hunks:\n%s", strings.Count(got, "@@ "), got)
	}
	if !strings.Contains(got, "newAgain") {
		t.Fatalf("filtered diff lost a later hunk:\n%s", got)
	}
}

func TestDiffForPathHandlesRenamesAndDeletedFiles(t *testing.T) {
	diff := "diff --git a/old.go b/new.go\n--- a/old.go\n+++ b/new.go\n" +
		"@@ -1 +1 @@\n-old\n+new\n" +
		"diff --git a/deleted.go b/deleted.go\n--- a/deleted.go\n+++ /dev/null\n" +
		"@@ -1 +0,0 @@\n-removed\n"

	if got := diffForPath(diff, "new.go"); !strings.Contains(got, "diff --git a/old.go b/new.go") || strings.Contains(got, "deleted.go") {
		t.Fatalf("rename diff selection is incorrect:\n%s", got)
	}
	if got := diffForPath(diff, "deleted.go"); !strings.Contains(got, "diff --git a/deleted.go b/deleted.go") {
		t.Fatalf("deleted-file diff selection is incorrect:\n%s", got)
	}
}

func TestDiffForPathReturnsEmptyWhenFileIsAbsent(t *testing.T) {
	diff := "diff --git a/first.go b/first.go\n--- a/first.go\n+++ b/first.go\n"
	if got := diffForPath(diff, "missing.go"); got != "" {
		t.Fatalf("diffForPath() = %q, want empty", got)
	}
}

func TestDiffForFindingSelectsUniqueMatchingHunk(t *testing.T) {
	prefix := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n"
	first := "@@ -1,2 +1,2 @@\n context\n-old\n+new\n"
	second := "@@ -20 +20 @@\n-other\n+changed\n"
	fileDiff := prefix + first + second
	original := "@@ -10,2 +10,2 @@\n context\n-old\n+new"
	if got := diffForFinding(fileDiff, original); got != prefix+first {
		t.Fatalf("expected the matching hunk after line number changes, got %q", got)
	}
}

func TestDiffForFindingFallsBackWhenSnippetIsMissingOrAmbiguous(t *testing.T) {
	prefix := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n"
	hunk := "@@ -1 +1 @@\n-old\n+new\n"
	for _, tc := range []struct{ name, diff, original string }{
		{"missing", prefix + hunk, "@@ -1 +1 @@\n-old\n+changed\n"},
		{"ambiguous", prefix + hunk + "@@ -20 +20 @@\n-old\n+new\n", hunk},
		{"empty", prefix + hunk, ""},
		{"partial line", prefix + "@@ -1 +1 @@\n-old\n+newSuffix\n", "@@ -1 +1 @@\n-old\n+new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := diffForFinding(tc.diff, tc.original); got != tc.diff {
				t.Fatalf("expected complete file diff, got %q", got)
			}
		})
	}
}

func TestDiffForFindingHandlesGiteaSnippetWithoutFinalNewline(t *testing.T) {
	prefix := "diff --git a/a.cs b/a.cs\n--- a/a.cs\n+++ b/a.cs\n"
	lines := "+            TransitionPlatformBackSupport = result.NeedsBackLegSupport;\n+\n+            if (result.ExtraLength != 0)\n+                PlatformLength += result.ExtraLength;"
	first := "@@ -0,0 +522,4 @@\n" + lines + "\n"
	other := "@@ -30 +34 @@\n-old\n+new\n"
	if got := diffForFinding(prefix+first+other, "@@ -0,0 +525,4 @@\n"+lines); got != prefix+first {
		t.Fatalf("expected the matching hunk, got %q", got)
	}
}
