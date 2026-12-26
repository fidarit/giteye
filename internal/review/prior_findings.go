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

	current := 0
	replied := make(map[int64]bool)
	processed := make(map[int64]bool)
	process := func(args map[string]any) (string, error) {
		if current >= len(roots) {
			return "", nil
		}

		root := roots[current]
		action := args["action"].(string)
		if action == "resolve" || action == "reply" {
			currentPR, err := s.gitea.Pull(ctx, owner, repo, d.PR.Number)
			if err != nil {
				return "", err
			}
			if currentPR.Head.SHA != d.PR.Head.SHA || currentPR.Base.SHA != d.PR.Base.SHA {
				return "", errors.New("pull request changed while reviewing prior inline findings")
			}
		}

		var actionResult string
		switch action {
		case "resolve":
			if body, ok := args["reply"].(string); ok && strings.TrimSpace(body) != "" && !replied[root.ID] && !hasBotReply(d.ReviewComments, root, s.cfg.Gitea.BotUsername, body) {
				if err := s.gitea.Reply(ctx, owner, repo, d.PR.Number, root.ID, body); err != nil {
					return "", err
				}
				replied[root.ID] = true
			}
			if err := s.gitea.ResolveReviewComment(ctx, owner, repo, root.ID); err != nil {
				return "", err
			}
			actionResult = "resolved"
		case "reply":
			body, _ := args["reply"].(string)
			if !hasBotReply(d.ReviewComments, root, s.cfg.Gitea.BotUsername, body) {
				if err := s.gitea.Reply(ctx, owner, repo, d.PR.Number, root.ID, body); err != nil {
					return "", err
				}
			}
			actionResult = "replied"
		case "leave":
			actionResult = "left open"
		default:
			return "", errors.New("action must be resolve, reply, or leave")
		}
		s.log.Info("processed prior Giteye inline finding", "pr", fmt.Sprintf("%s/%s#%d", owner, repo, d.PR.Number), "comment_id", root.ID, "action", action)

		processed[root.ID] = true
		current++
		if current == len(roots) {
			s.log.Info("processed prior Giteye inline findings", "pr", fmt.Sprintf("%s/%s#%d", owner, repo, d.PR.Number), "count", current)
			return actionResult, nil
		}
		return actionResult, nil
	}

	priorSystem := system + "\n\n" + prompt.PriorFindings
	var usage llm.Usage
	for current < len(roots) {
		start := current
		// TODO: Reduce history if it exceeds the model context. For now, keep
		// the full history and report an error if the first request cannot fit.
		user := priorFindingHistory(d, s.cfg.Gitea.BotUsername) + "\n" + priorFindingContext(owner, repo, d, roots[current], d.ReviewComments)
		maxRounds := max(s.cfg.MaxToolRounds-usage.ToolRounds, 0)
		retries := 0
		result, err := s.ai.ReviewConversation(ctx, priorSystem, user, tools, call, maxRounds, func(content string) (string, bool, error) {
			var decision map[string]any
			err := json.Unmarshal([]byte(content), &decision)
			if err == nil {
				err = validatePriorFindingDecision(decision, roots[current].ID)
			}
			if err != nil {
				if retries >= 1 {
					return "", false, fmt.Errorf("invalid prior finding decision after retry: %w", err)
				}
				retries++
				return "Invalid decision: " + err.Error() + ". Correct your JSON response for the current finding.", false, nil
			}
			retries = 0
			value, err := process(decision)
			if err != nil {
				return "", false, err
			}
			if current == len(roots) {
				return "", true, nil
			}
			return "Previous finding: " + value + "\n\n" + priorFindingContext(owner, repo, d, roots[current], d.ReviewComments), false, nil
		})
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

func validatePriorFindingDecision(decision map[string]any, id int64) error {
	requestedID, ok := decision["comment_id"].(float64)
	if !ok || requestedID != float64(id) {
		return fmt.Errorf("process the current finding ID: %d", id)
	}
	action, ok := decision["action"].(string)
	if !ok || (action != "resolve" && action != "reply" && action != "leave") {
		return errors.New("action must be resolve, reply, or leave")
	}
	if action == "reply" {
		body, ok := decision["reply"].(string)
		if !ok || strings.TrimSpace(body) == "" {
			return errors.New("reply must be non-empty")
		}
	}
	return nil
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
