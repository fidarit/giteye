package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"giteye/internal/gitea"
	"giteye/internal/llm"
	"giteye/internal/prompt"
)

func (s *Service) reviewPriorFindings(
	ctx context.Context,
	owner, repo string,
	d contextData,
	roots []gitea.Comment,
	system string,
	tools []llm.Tool,
	call func(context.Context, string, map[string]any) (any, error),
) (llm.Usage, error) {
	if len(roots) == 0 {
		return llm.Usage{}, nil
	}

	usedNames := make(map[string]string, len(tools))
	for _, tool := range tools {
		usedNames[tool.Function.Name] = "existing tool"
	}
	toolName := openAIToolName("giteye_process_prior_inline_finding", usedNames)
	tool := llm.Tool{Type: "function", Function: llm.Function{
		Name:        toolName,
		Description: prompt.PriorFindingTool,
		Parameters:  json.RawMessage(`{"type":"object","properties":{"comment_id":{"type":"integer"},"action":{"type":"string","enum":["resolve","reply","leave"]},"reply":{"type":"string"}},"required":["comment_id","action"],"additionalProperties":false}`),
	}}
	tools = append(append([]llm.Tool(nil), tools...), tool)

	current := 0
	replied := make(map[int64]bool)
	processed := make(map[int64]bool)
	wrappedCall := func(ctx context.Context, name string, args map[string]any) (any, error) {
		if name != toolName {
			return call(ctx, name, args)
		}
		if current >= len(roots) {
			return map[string]string{"status": "all open findings were processed"}, nil
		}

		root := roots[current]
		requestedID, ok := args["comment_id"].(float64)
		if !ok || requestedID != float64(root.ID) {
			return nil, fmt.Errorf("process the current finding ID: %d before requesting another", root.ID)
		}
		action, ok := args["action"].(string)
		if !ok {
			return nil, errors.New("action must be resolve, reply, or leave")
		}
		if action == "resolve" || action == "reply" {
			currentPR, err := s.gitea.Pull(ctx, owner, repo, d.PR.Number)
			if err != nil {
				return nil, err
			}
			if currentPR.Head.SHA != d.PR.Head.SHA || currentPR.Base.SHA != d.PR.Base.SHA {
				return nil, errors.New("pull request changed while reviewing prior inline findings")
			}
		}

		var actionResult string
		switch action {
		case "resolve":
			if body, ok := args["reply"].(string); ok && strings.TrimSpace(body) != "" && !replied[root.ID] && !hasBotReply(d.ReviewComments, root, s.cfg.Gitea.BotUsername, body) {
				if err := s.gitea.Reply(ctx, owner, repo, d.PR.Number, root.ID, body); err != nil {
					return nil, err
				}
				replied[root.ID] = true
			}
			if err := s.gitea.ResolveReviewComment(ctx, owner, repo, root.ID); err != nil {
				return nil, err
			}
			actionResult = "resolved"
		case "reply":
			body, ok := args["reply"].(string)
			if !ok || strings.TrimSpace(body) == "" {
				return nil, errors.New("reply must be non-empty")
			}
			if !hasBotReply(d.ReviewComments, root, s.cfg.Gitea.BotUsername, body) {
				if err := s.gitea.Reply(ctx, owner, repo, d.PR.Number, root.ID, body); err != nil {
					return nil, err
				}
			}
			actionResult = "replied"
		case "leave":
			actionResult = "left open"
		default:
			return nil, errors.New("action must be resolve, reply, or leave")
		}
		s.log.Info("processed prior Giteye inline finding", "pr", fmt.Sprintf("%s/%s#%d", owner, repo, d.PR.Number), "comment_id", root.ID, "action", action)

		processed[root.ID] = true
		current++
		if current == len(roots) {
			s.log.Info("processed prior Giteye inline findings", "pr", fmt.Sprintf("%s/%s#%d", owner, repo, d.PR.Number), "count", current)
			return map[string]string{"result": actionResult, "status": "all open findings were processed"}, nil
		}
		return llm.ServiceToolResponse{Value: map[string]string{
			"result":       actionResult,
			"next_finding": priorFindingContext(owner, repo, d, roots[current], d.ReviewComments),
		}}, nil
	}

	priorSystem := system + "\n\n" + fmt.Sprintf(prompt.PriorFindings, toolName)
	var usage llm.Usage
	for current < len(roots) {
		start := current
		// TODO: Reduce history if it exceeds the model context. For now, keep
		// the full history and report an error if the first request cannot fit.
		user := priorFindingHistory(d, s.cfg.Gitea.BotUsername) + "\n" + priorFindingContext(owner, repo, d, roots[current], d.ReviewComments)
		maxRounds := len(roots) - current + s.cfg.MaxToolRounds + 1
		result, err := s.ai.ReviewWithToolRoundLimit(ctx, priorSystem, user, tools, wrappedCall, maxRounds)
		usage = addUsage(usage, result.Usage)
		if err == nil {
			if current != len(roots) {
				return usage, fmt.Errorf("AI stopped after processing %d of %d prior inline findings", current, len(roots))
			}
			break
		}
		if !llm.IsContextLimit(err) || current == start {
			return usage, fmt.Errorf("review prior inline findings: %w", err)
		}
		s.log.Info("restarting prior findings conversation after context limit", "pr", fmt.Sprintf("%s/%s#%d", owner, repo, d.PR.Number), "processed", len(processed))
		updated, loadErr := s.load(ctx, owner, repo, d.PR.Number, true)
		if loadErr != nil {
			return usage, loadErr
		}
		if updated.PR.Head.SHA != d.PR.Head.SHA || updated.PR.Base.SHA != d.PR.Base.SHA {
			return usage, errors.New("pull request changed while reviewing prior inline findings")
		}
		d = updated
		roots = nil
		for _, root := range unresolvedBotCommentRoots(d.ReviewComments, s.cfg.Gitea.BotUsername) {
			if !processed[root.ID] {
				roots = append(roots, root)
			}
		}
		current = 0
	}
	return usage, nil
}

func priorFindingHistory(d contextData, bot string) string {
	return reviewHistory(d, bot)
}

func priorFindingContext(owner, repo string, d contextData, root gitea.Comment, comments []gitea.Comment) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Repository: %s/%s\nPull request: #%d %s\nURL: %s\nBase: %s (%s)\nHead: %s (%s)\nDescription:\n%s\n",
		owner, repo, d.PR.Number, d.PR.Title, d.PR.HTMLURL, d.PR.Base.Ref, d.PR.Base.SHA, d.PR.Head.Ref, d.PR.Head.SHA, d.PR.Body)
	fmt.Fprintf(&b, "\nCurrent open Giteye finding ID: %d on %s:\n%s\n", root.ID, root.Path, root.Body)

	thread := make([]gitea.Comment, 0)
	for _, comment := range comments {
		if comment.ID != root.ID && threadKey(comment) == threadKey(root) {
			thread = append(thread, comment)
		}
	}
	sort.SliceStable(thread, func(i, j int) bool { return thread[i].CreatedAt < thread[j].CreatedAt })
	if len(thread) > 0 {
		b.WriteString("\nThread replies:\n")
		for _, comment := range thread {
			fmt.Fprintf(&b, "%s: %s\n", userName(comment.User), comment.Body)
		}
	}

	fileDiff := diffForPath(d.Diff, root.Path)
	if fileDiff == "" {
		b.WriteString("\nCurrent diff for this file: no diff section for this path. Verify the current finding from available repository context; absence from the diff alone is not proof that it is fixed.\n")
	} else {
		selected := diffForFinding(fileDiff, root.DiffHunk)
		if selected != fileDiff {
			b.WriteString("\nMatching current diff hunk (other changes in the file omitted):\n")
		} else {
			b.WriteString("\nCurrent diff for this file:\n")
		}
		b.WriteString(selected)
	}
	return b.String()
}

func hasBotReply(comments []gitea.Comment, root gitea.Comment, bot, body string) bool {
	for _, comment := range comments {
		if comment.ID != root.ID && threadKey(comment) == threadKey(root) && strings.EqualFold(userName(comment.User), bot) && strings.TrimSpace(comment.Body) == strings.TrimSpace(body) {
			return true
		}
	}
	return false
}
