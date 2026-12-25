package review

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"giteye/internal/gitea"
	"giteye/internal/llm"
	"giteye/internal/prompt"
)

// summarizeResolvedThreads retains the original thread unless its summary is smaller.
func summarizeResolvedThreads(ctx context.Context, d contextData, bot string, limit int, review func(context.Context, string, string, []llm.Tool, func(context.Context, string, map[string]any) (any, error), ...string) (llm.Result, error)) (contextData, llm.Usage) {
	resolved := resolvedBotThreads(d.ReviewComments, bot)
	threads := make(map[string][]gitea.Comment)
	var keys []string
	for _, c := range d.ReviewComments {
		key := threadKey(c)
		if !resolved[key] {
			continue
		}
		if _, ok := threads[key]; !ok {
			keys = append(keys, key)
		}
		threads[key] = append(threads[key], c)
	}
	sort.Strings(keys)
	d.ResolvedSummaries = make(map[string]string)
	var usage llm.Usage
	for _, key := range keys {
		comments := threads[key]
		sort.SliceStable(comments, func(i, j int) bool { return comments[i].CreatedAt < comments[j].CreatedAt })
		var original strings.Builder
		for _, c := range comments {
			original.WriteString(formatReviewComment(c, bot, " (RESOLVED Giteye inline thread)"))
		}
		input := fmt.Sprintf("File: %s\nResolved thread:\n%s", comments[0].Path, original.String())
		if len(input) > limit || ctx.Err() != nil {
			continue
		}
		result, err := review(ctx, prompt.ResolvedSummary, input, nil, nil)
		usage = addUsage(usage, result.Usage)
		if err != nil {
			continue
		}
		summary := strings.TrimSpace(result.Summary)
		formatted := fmt.Sprintf("Resolved Giteye thread on %s: %s\n", comments[0].Path, summary)
		if summary != "" && len(formatted) >= original.Len() {
			result, err = review(ctx, prompt.ResolvedSummary, input, nil, nil,
				fmt.Sprintf(prompt.ResolvedSummaryRetry, original.Len()))
			usage = addUsage(usage, result.Usage)
			if err != nil {
				continue
			}
			summary = strings.TrimSpace(result.Summary)
			formatted = fmt.Sprintf("Resolved Giteye thread on %s: %s\n", comments[0].Path, summary)
		}
		if summary != "" && len(formatted) < original.Len() {
			d.ResolvedSummaries[key] = formatted
		}
	}
	return d, usage
}
