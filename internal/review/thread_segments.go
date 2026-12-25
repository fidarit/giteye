package review

import (
	"context"
	"fmt"
	"strings"

	"giteye/internal/gitea"
	"giteye/internal/llm"
)

func reviewThreadReplyInSegments(
	ctx context.Context,
	system, owner, repo string,
	d contextData,
	root, reply gitea.Comment,
	comments []gitea.Comment,
	limit int,
	tools []llm.Tool,
	call func(context.Context, string, map[string]any) (any, error),
	review func(context.Context, string, string, []llm.Tool, func(context.Context, string, map[string]any) (any, error), ...string) (llm.Result, error),
) (llm.Result, error) {
	baseData := d
	baseData.Diff = ""
	analysisBudget := limit / 5
	const framingBudget = 256
	threadBudget := limit / 3
	activeThread := truncateContextText(threadContext(root, reply, comments), threadBudget)
	historyBudget := limit - len(activeThread) - analysisBudget - framingBudget
	_, base, _, _ := reviewContextWithinLimit(owner, repo, baseData, "", historyBudget)
	base += "\nActive bot thread:\n" + activeThread
	diffBudget := limit - len(base) - analysisBudget - framingBudget
	if diffBudget < 1 {
		return llm.Result{}, fmt.Errorf("PR metadata, review history and active thread exceed the %d-byte safety limit", limit)
	}
	chunks, err := splitDiff(d.Diff, diffBudget)
	if err != nil {
		return llm.Result{}, fmt.Errorf("split oversized inline-file diff: %w", err)
	}
	if len(chunks) == 0 {
		return llm.Result{}, fmt.Errorf("inline comment file %q has no diff to review", root.Path)
	}

	segmentSystem := system + "\n\nUse the pull request history as context for the active inline thread. Review only the supplied diff segment, carry forward relevant findings concisely, and do not claim to have reviewed unseen segments."
	var analysis string
	var combined llm.Result
	seen := make(map[string]struct{})
	for i, chunk := range chunks {
		var user strings.Builder
		user.WriteString(base)
		fmt.Fprintf(&user, "\nDiff segment %d/%d:\n%s", i+1, len(chunks), chunk)
		if analysis != "" {
			user.WriteString("\nPrevious segment findings:\n")
			user.WriteString(analysis)
		}
		if user.Len() > limit {
			return combined, fmt.Errorf("inline-file diff segment %d exceeds the %d-byte safety limit", i+1, limit)
		}

		result, err := reviewWithValidation(ctx, segmentSystem, user.String(), chunk, false, tools, call, review)
		combined.Usage = addUsage(combined.Usage, result.Usage)
		if err != nil {
			return combined, fmt.Errorf("review inline-file diff segment %d of %d: %w", i+1, len(chunks), err)
		}
		var findings strings.Builder
		if result.Summary != "" {
			findings.WriteString(result.Summary)
		}
		for _, comment := range result.Comments {
			key := fmt.Sprintf("%s\x00%d\x00%s", comment.Path, comment.Line, comment.Body)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			combined.Comments = append(combined.Comments, comment)
			fmt.Fprintf(&findings, "\n%s:%d: %s", comment.Path, comment.Line, comment.Body)
		}
		if findings.Len() == 0 {
			fmt.Fprintf(&findings, "No actionable findings in diff segment %d/%d.", i+1, len(chunks))
		}
		analysis = truncateContextText(analysis+"\n"+findings.String(), analysisBudget)
	}

	finalUser := base + "\nConsolidated findings from all diff segments:\n" + analysis + "\nAnswer the active thread using these findings."
	if len(finalUser) > limit {
		return combined, fmt.Errorf("consolidated thread context exceeds the %d-byte safety limit", limit)
	}
	finalSystem := system + "\n\nAnswer the active inline thread using the consolidated findings from all segments. Do not make claims beyond the supplied evidence."
	final, err := reviewWithValidation(ctx, finalSystem, finalUser, d.Diff, true, tools, call, review)
	combined.Usage = addUsage(combined.Usage, final.Usage)
	if err != nil {
		return combined, fmt.Errorf("synthesize inline-thread reply after %d diff segments: %w", len(chunks), err)
	}
	for _, comment := range final.Comments {
		key := fmt.Sprintf("%s\x00%d\x00%s", comment.Path, comment.Line, comment.Body)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		combined.Comments = append(combined.Comments, comment)
	}
	combined.Event = final.Event
	combined.Summary = final.Summary
	combined.ThreadReply = final.ThreadReply
	combined.ResolveThread = final.ResolveThread
	return combined, nil
}

func truncateContextText(text string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(text) <= maxBytes {
		return text
	}
	const marker = "\n[context omitted]\n"
	if maxBytes <= len(marker) {
		end := maxBytes
		for end > 0 && end < len(text) && text[end]&0xC0 == 0x80 {
			end--
		}
		return text[:end]
	}
	available := maxBytes - len(marker)
	first := available / 2
	for first > 0 && first < len(text) && text[first]&0xC0 == 0x80 {
		first--
	}
	start := len(text) - (available - first)
	for start < len(text) && text[start]&0xC0 == 0x80 {
		start++
	}
	return text[:first] + marker + text[start:]
}
