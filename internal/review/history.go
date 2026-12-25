package review

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"giteye/internal/gitea"
)

type historyEntry struct {
	at   string
	text string
}

// reviewHistory merges the timeline with inline comments, which Gitea's
// timeline endpoint does not include. Thread coordinates link replies.
func reviewHistory(d contextData, bot string) string {
	var entries []historyEntry
	for _, event := range d.Timeline {
		entries = append(entries, historyEntry{event.CreatedAt, formatTimelineEvent(event, d.CommitMessages)})
	}
	for _, review := range d.Reviews {
		entries = append(entries, historyEntry{review.SubmittedAt, fmt.Sprintf("Review ID: %d by %s [%s]: %s\n", review.ID, userName(review.User), review.State, review.Body)})
	}
	for _, comment := range d.IssueComments {
		entries = append(entries, historyEntry{comment.CreatedAt, formatReviewComment(comment, bot, "")})
	}
	open := make(map[int64]bool)
	for _, comment := range unresolvedBotCommentRoots(d.ReviewComments, bot) {
		open[comment.ID] = true
	}
	resolved := resolvedBotThreads(d.ReviewComments, bot)
	resolvedAny := make(map[string]bool)
	for _, comment := range d.ReviewComments {
		if comment.Resolver != nil {
			resolvedAny[threadKey(comment)] = true
		}
	}
	written := make(map[string]bool)
	comments := append([]gitea.Comment(nil), d.ReviewComments...)
	sort.SliceStable(comments, func(i, j int) bool { return comments[i].CreatedAt < comments[j].CreatedAt })
	for _, comment := range comments {
		key := threadKey(comment)
		if resolved[key] && d.ResolvedSummaries[key] != "" {
			if !written[key] {
				entries = append(entries, historyEntry{comment.CreatedAt, d.ResolvedSummaries[key]})
				written[key] = true
			}
			continue
		}
		marker := ""
		if open[comment.ID] {
			marker = " (OPEN Giteye inline finding; do not duplicate if the same issue remains)"
		} else if resolved[key] {
			marker = " (RESOLVED Giteye inline thread)"
		} else if resolvedAny[key] {
			marker = " (RESOLVED inline thread)"
		}
		text := formatReviewComment(comment, bot, marker)
		text = strings.TrimSuffix(text, "\n") + fmt.Sprintf(" [review ID: %d, path: %s, position: %d]\n", comment.ReviewID, comment.Path, comment.Position)
		entries = append(entries, historyEntry{comment.CreatedAt, text})
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].at < entries[j].at })
	var b strings.Builder
	b.WriteString("Prior reviews and discussion (use as history; do not repeat resolved findings blindly):\n")
	for _, entry := range entries {
		if entry.at != "" {
			fmt.Fprintf(&b, "[%s] ", entry.at)
		}
		b.WriteString(entry.text)
	}
	return b.String()
}

func formatTimelineEvent(event gitea.TimelineEvent, messages map[string]string) string {
	var b strings.Builder
	if event.Type == "pull_push" {
		var push struct {
			Force   bool     `json:"is_force_push"`
			Commits []string `json:"commit_ids"`
		}
		if json.Unmarshal([]byte(event.Body), &push) == nil && len(push.Commits) > 0 {
			action := "pushed"
			if push.Force {
				action = "force-pushed"
			}
			fmt.Fprintf(&b, "%s %s:", userName(event.User), action)
			for _, sha := range push.Commits {
				fmt.Fprintf(&b, "\n  Commit %s", sha)
				if message := strings.TrimSpace(messages[sha]); message != "" {
					fmt.Fprintf(&b, ": %s", message)
				}
			}
			b.WriteByte('\n')
			return b.String()
		}
	}
	fmt.Fprintf(&b, "%s [%s]: %s\n", userName(event.User), event.Type, event.Body)
	return b.String()
}
