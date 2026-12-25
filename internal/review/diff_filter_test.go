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
