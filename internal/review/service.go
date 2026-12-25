package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"

	"giteye/internal/config"
	"giteye/internal/diffvalidate"
	"giteye/internal/gitea"
	"giteye/internal/llm"
	mcpbridge "giteye/internal/mcp"
	"giteye/internal/prompt"
	"giteye/internal/webhook"
)

var errNotBotThread = errors.New("comment does not belong to a Giteye review thread")

type Service struct {
	cfg     config.Config
	gitea   *gitea.Client
	ai      *llm.Client
	manager *Manager
	log     *slog.Logger
	ctx     context.Context
	cancel  context.CancelFunc
}

// NewService creates a review service using the supplied configuration.
func NewService(c config.Config, logger *slog.Logger) (*Service, error) {
	c.Limits = c.Limits.WithDefaults()
	if logger == nil {
		logger = slog.Default()
	}
	giteaClient, err := gitea.New(c.Gitea.URL, c.Gitea.Token, c.Limits.GiteaReviewCommentsBytes)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Service{
		cfg:   c,
		gitea: giteaClient,
		ai: llm.New(llm.Config{
			BaseURL: c.AI.BaseURL, APIKey: c.AI.APIKey, Model: c.AI.Model,
			MaxToolRounds: c.MaxToolRounds, MaxToolResultBytes: c.Limits.MCPToolResultBytes,
			LogRequests: c.LogAPIRequests, Logger: logger,
		}),
		manager: NewManager(c.MaxConcurrentReviews),
		log:     logger,
		ctx:     ctx,
		cancel:  cancel,
	}, nil
}

// Shutdown stops accepting review work and waits for active reviews to finish.
func (s *Service) Shutdown(ctx context.Context) error {
	s.cancel()
	return s.manager.Shutdown(ctx)
}

// Handler returns the HTTP handler for health checks and Gitea webhooks.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.Handle("POST /webhook", webhook.Handler(s.cfg.Webhook.Secret, int64(s.cfg.Limits.WebhookPayloadBytes), func(w http.ResponseWriter, r *http.Request, body []byte) { s.accept(w, r, body) }))
	return mux
}

func (s *Service) accept(w http.ResponseWriter, r *http.Request, body []byte) {
	e, err := webhook.Decode(body)
	if err != nil {
		http.Error(w, "invalid payload", http.StatusBadRequest)
		return
	}
	kind := webhook.Classify(r.Header.Get("X-Gitea-Event-Type"), e, s.cfg.Gitea.BotUsername)
	if kind == webhook.TriggerIgnore {
		if e.IsPull && e.Comment.ID > 0 {
			s.log.Info("PR comment webhook ignored", "event_type", r.Header.Get("X-Gitea-Event-Type"), "action", e.Action, "comment_id", e.Comment.ID)
		}
		w.WriteHeader(http.StatusOK)
		return
	}
	owner, repo := e.Repository.Owner.Login, e.Repository.Name
	if e.Repository.FullName != "" {
		parts := strings.SplitN(e.Repository.FullName, "/", 2)
		if len(parts) == 2 {
			owner, repo = parts[0], parts[1]
		}
	}
	n := e.Number
	if n == 0 {
		n = e.PullRequest.Number
	}
	if owner == "" || repo == "" || n < 1 {
		w.WriteHeader(http.StatusOK)
		return
	}
	key := fmt.Sprintf("%s/%s#%d", owner, repo, n)
	if kind == webhook.TriggerThreadReply {
		_, comments, err := s.gitea.ReviewsWithComments(r.Context(), owner, repo, n)
		if err != nil {
			s.log.Warn("could not validate PR thread reply", "pr", key, "cause", s.safeError(err))
			http.Error(w, "temporary Gitea API error", http.StatusServiceUnavailable)
			return
		}
		if !isBotThreadReply(e.Comment, webhook.Username(e.Sender), comments, s.cfg.Gitea.BotUsername) {
			s.log.Info("PR comment webhook ignored", "pr", key, "comment_id", e.Comment.ID)
			w.WriteHeader(http.StatusOK)
			return
		}
	}
	delivery := r.Header.Get("X-Gitea-Delivery")
	if delivery == "" {
		digest := sha256.Sum256(body)
		delivery = hex.EncodeToString(digest[:])
	}
	scheduled := s.manager.Start(s.ctx, key, delivery, func(ctx context.Context) {
		started := time.Now()
		s.log.Info("review started", "pr", key, "kind", kind.String(), "model", s.cfg.AI.Model)
		usage, err := s.run(ctx, owner, repo, n, kind, e)
		attrs := []any{"pr", key, "kind", kind.String(), "model", s.cfg.AI.Model, "duration", time.Since(started).Round(time.Millisecond), "tool_calls", usage.ToolCalls, "tool_rounds", usage.ToolRounds, "tool_errors", usage.ToolErrors, "tool_results_omitted", usage.ToolResultsOmitted, "tool_round_limit_reached", usage.ToolRoundLimitReached, "usage_available", usage.Available}
		if usage.Available {
			attrs = append(attrs,
				"input_tokens", usage.InputTokens,
				"output_tokens", usage.OutputTokens,
				"total_tokens", usage.TotalTokens,
				"cached_input_tokens", usage.CachedInput,
			)
		}
		if err == nil {
			s.log.Info("review finished", append(attrs, "status", "completed")...)
			return
		}
		if ctx.Err() != nil {
			s.log.Info("review finished", append(attrs, "status", "canceled")...)
			return
		}
		if errors.Is(err, errNotBotThread) {
			s.log.Info("review finished", append(attrs, "status", "ignored")...)
			return
		}
		cause := s.safeError(err)
		s.log.Error("review finished", append(attrs, "status", "failed", "cause", cause)...)
		if s.cfg.ForRepo(owner, repo).NotifyOnFailure {
			if commentErr := s.gitea.FailureComment(ctx, owner, repo, n, failureComment()); commentErr != nil {
				s.log.Error("failure comment could not be posted", "pr", key, "cause", s.safeError(commentErr))
			}
		}
	})
	if !scheduled {
		s.log.Debug("review event was not scheduled", "pr", key)
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Service) safeError(err error) string {
	if err == nil {
		return "unknown error"
	}
	cause := strings.TrimSpace(err.Error())
	for _, secret := range []string{s.cfg.Gitea.Token, s.cfg.Webhook.Secret, s.cfg.AI.APIKey, s.cfg.MCP.Token} {
		if secret != "" {
			cause = strings.ReplaceAll(cause, secret, "[redacted]")
		}
	}
	if cause == "" {
		return "unknown error"
	}
	return cause
}

func failureComment() string {
	return "Giteye could not complete this review. Check the service logs for the cause, fix it, then retry the review request."
}

type contextData struct {
	PR                            gitea.PullRequest
	Diff                          string
	Reviews                       []gitea.Review
	IssueComments, ReviewComments []gitea.Comment
	Timeline                      []gitea.TimelineEvent
	CommitMessages                map[string]string
	ResolvedSummaries             map[string]string
}

func (s *Service) load(ctx context.Context, o, r string, n int64, includeDiscussion bool) (contextData, error) {
	var d contextData
	var err error
	if d.PR, err = s.gitea.Pull(ctx, o, r, n); err != nil {
		return d, err
	}
	if d.Diff, err = s.gitea.Diff(ctx, o, r, n); err != nil {
		return d, err
	}
	d.Reviews, d.ReviewComments, err = s.gitea.ReviewsWithComments(ctx, o, r, n)
	if err != nil {
		return d, err
	}
	if includeDiscussion {
		if d.Timeline, err = s.gitea.IssueTimeline(ctx, o, r, n); err != nil {
			return d, err
		}
		for _, event := range d.Timeline {
			if event.Type == "pull_push" {
				d.CommitMessages, err = s.gitea.PullCommitMessages(ctx, o, r, n)
				if err != nil {
					s.log.Warn("could not load pull request commit messages", "pr", fmt.Sprintf("%s/%s#%d", o, r, n), "cause", s.safeError(err))
				}
				break
			}
		}
		if d.IssueComments, err = s.gitea.IssueComments(ctx, o, r, n); err != nil {
			return d, err
		}
		d.IssueComments = filterIssueComments(d.IssueComments, s.cfg.Gitea.IgnoredCommentAuthors)
	}
	return d, nil
}

func filterIssueComments(comments []gitea.Comment, ignored []string) []gitea.Comment {
	filtered := make([]gitea.Comment, 0, len(comments))
	for _, comment := range comments {
		skip := false
		for _, author := range ignored {
			if strings.EqualFold(userName(comment.User), strings.TrimSpace(author)) {
				skip = true
				break
			}
		}
		if !skip {
			filtered = append(filtered, comment)
		}
	}
	return filtered
}

func (s *Service) run(ctx context.Context, o, r string, n int64, kind webhook.Trigger, e webhook.Event) (llm.Usage, error) {
	includeHistory := true
	d, err := s.load(ctx, o, r, n, includeHistory)
	if err != nil {
		return llm.Usage{}, err
	}
	var targetID int64
	var threadRoot, threadReply gitea.Comment
	if kind == webhook.TriggerThreadReply {
		var ok bool
		threadRoot, threadReply, ok = resolveThreadReply(e.Comment, webhook.Username(e.Sender), d.ReviewComments, s.cfg.Gitea.BotUsername)
		if !ok {
			return llm.Usage{}, errNotBotThread
		}
		targetID = threadRoot.ID
		fullDiffBytes := len(d.Diff)
		fileDiff := diffForPath(d.Diff, threadRoot.Path)
		if fileDiff != "" {
			d.Diff = fileDiff
			s.log.Info("limited thread reply diff to inline comment file", "pr", fmt.Sprintf("%s/%s#%d", o, r, n),
				"path", threadRoot.Path, "full_diff_bytes", fullDiffBytes, "file_diff_bytes", len(fileDiff))
		} else {
			s.log.Warn("inline comment file not found in current PR diff; keeping full diff", "pr", fmt.Sprintf("%s/%s#%d", o, r, n), "path", threadRoot.Path)
		}
	}
	settings := s.cfg.ForRepo(o, r)
	system := prompt.Build(settings.SystemPromptOverride, settings.SystemPromptAddition, settings.Language)
	session, tools, toolNames, err := s.discoverMCPTools(ctx)
	if err != nil {
		s.log.Warn("MCP unavailable; continuing without MCP tools", "cause", s.safeError(err))
		session, tools, toolNames = nil, nil, nil
	}
	if session != nil {
		defer func() {
			if err := session.Close(); err != nil {
				s.log.Warn("close MCP session failed", "cause", s.safeError(err))
			}
		}()
	}
	tools, call := s.reviewTools(session, tools, toolNames)
	var priorUsage llm.Usage
	if kind != webhook.TriggerThreadReply {
		roots := unresolvedBotCommentRoots(d.ReviewComments, s.cfg.Gitea.BotUsername)
		if len(roots) > 0 {
			priorUsage, err = s.reviewPriorFindings(ctx, o, r, d, roots, system, tools, call)
			if err != nil {
				return priorUsage, err
			}
			d, err = s.load(ctx, o, r, n, includeHistory)
			if err != nil {
				return priorUsage, err
			}
		}
	}
	if kind != webhook.TriggerThreadReply {
		system += "\n\n" + prompt.FullReview
	}
	user := reviewContext(o, r, d, s.cfg.Gitea.BotUsername, includeHistory)
	if kind != webhook.TriggerThreadReply && len(user) > s.cfg.Limits.ReviewContextBytes {
		var summaryUsage llm.Usage
		d, summaryUsage = summarizeResolvedThreads(ctx, d, s.cfg.Gitea.BotUsername, s.cfg.Limits.ReviewContextBytes, s.ai.Review)
		priorUsage = addUsage(priorUsage, summaryUsage)
		if err := ctx.Err(); err != nil {
			return priorUsage, err
		}
		user = reviewContext(o, r, d, s.cfg.Gitea.BotUsername, includeHistory)
	}
	omittedHistory := 0
	omittedHistoryBytes := 0
	contextTooLarge := false
	if len(user) > s.cfg.Limits.ReviewContextBytes && includeHistory {
		_, user, omittedHistory, omittedHistoryBytes = reviewContextWithinLimit(o, r, d, s.cfg.Gitea.BotUsername, s.cfg.Limits.ReviewContextBytes)
		contextTooLarge = len(user) > s.cfg.Limits.ReviewContextBytes
		if omittedHistory > 0 {
			s.log.Warn("omitted review history entries to reduce context size", "pr", fmt.Sprintf("%s/%s#%d", o, r, n), "count", omittedHistory, "bytes", omittedHistoryBytes)
		}
	}
	threadContextTooLarge := false
	if kind == webhook.TriggerThreadReply {
		user += "\n\nActive bot thread:\n" + threadContext(threadRoot, threadReply, d.ReviewComments)
		threadContextTooLarge = len(user) > s.cfg.Limits.ReviewContextBytes
	}
	if len(user) > s.cfg.Limits.ReviewContextBytes && !threadContextTooLarge && (kind == webhook.TriggerThreadReply || !contextTooLarge) {
		return priorUsage, fmt.Errorf("review context is %d bytes and exceeds the %d-byte safety limit", len(user), s.cfg.Limits.ReviewContextBytes)
	}
	var result llm.Result
	if threadContextTooLarge {
		result, err = reviewThreadReplyInSegments(ctx, system, o, r, d, threadRoot, threadReply, d.ReviewComments,
			s.cfg.Limits.ReviewContextBytes, tools, call, s.ai.Review)
	} else if contextTooLarge {
		result, err = s.reviewLargeDiff(ctx, system, o, r, d, tools, call)
	} else {
		if kind == webhook.TriggerThreadReply {
			system += "\n\n" + prompt.ThreadReply
		}
		result, err = reviewWithValidation(ctx, system, user, d.Diff, kind == webhook.TriggerThreadReply, tools, call, s.ai.Review)
	}
	result.Usage = addUsage(priorUsage, result.Usage)
	if err != nil {
		return result.Usage, err
	}
	if kind == webhook.TriggerThreadReply {
		comments := diffvalidate.GiteaComments(d.Diff, toDiffComments(result.Comments))
		threadReply := result.Summary
		if result.ThreadReply != nil && strings.TrimSpace(*result.ThreadReply) != "" {
			threadReply = *result.ThreadReply
		}
		if strings.TrimSpace(threadReply) == "" {
			return result.Usage, errors.New("AI returned an empty thread reply")
		}
		if len(comments) > 0 {
			if err := s.gitea.CreateReview(ctx, o, r, n, d.PR.Head.SHA, gitea.ReviewEventComment, result.Summary, comments); err != nil {
				return result.Usage, err
			}
		}
		if err := s.gitea.Reply(ctx, o, r, n, targetID, threadReply); err != nil {
			return result.Usage, err
		}
		if result.ResolveThread {
			if err := s.gitea.ResolveReviewComment(ctx, o, r, targetID); err != nil {
				return result.Usage, err
			}
			reviewUsage, err := s.reviewIfAllBotThreadsResolved(ctx, o, r, n, e)
			result.Usage = addUsage(result.Usage, reviewUsage)
			if err != nil {
				return result.Usage, err
			}
		}
		return result.Usage, nil
	}
	comments := diffvalidate.GiteaComments(d.Diff, toDiffComments(result.Comments))
	if err := validateReviewOutput(result.Event, result.Summary, comments); err != nil {
		return result.Usage, err
	}
	event := gitea.ReviewEventComment
	if result.Event == "APPROVE" && len(comments) == 0 {
		event = gitea.ReviewEventApprove
	}
	if err := s.gitea.CreateReview(ctx, o, r, n, d.PR.Head.SHA, event, result.Summary, comments); err != nil {
		return result.Usage, err
	}
	return result.Usage, nil
}

func (s *Service) reviewLargeDiff(ctx context.Context, system, owner, repo string, d contextData, tools []llm.Tool, call func(context.Context, string, map[string]any) (any, error)) (llm.Result, error) {
	base := d
	base.Diff = ""
	base, historyContext, _, _ := reviewContextWithinLimit(owner, repo, base, s.cfg.Gitea.BotUsername, s.cfg.Limits.ReviewContextBytes)
	if len(historyContext) > s.cfg.Limits.ReviewContextBytes {
		return llm.Result{}, fmt.Errorf("PR metadata exceeds the %d-byte safety limit", s.cfg.Limits.ReviewContextBytes)
	}
	contextLimit := s.cfg.Limits.ReviewContextBytes - len(historyContext)
	chunks, err := splitDiff(d.Diff, contextLimit)
	if err != nil {
		return llm.Result{}, err
	}
	s.log.Info("reviewing oversized diff in segments", "pr", fmt.Sprintf("%s/%s#%d", owner, repo, d.PR.Number), "segments", len(chunks), "context_limit_bytes", s.cfg.Limits.ReviewContextBytes)
	chunkSystem := system + "\n\n" + prompt.ReviewSegment
	var combined llm.Result
	combined.Event = "APPROVE"
	seen := make(map[string]struct{})
	type chunkResult struct {
		result llm.Result
	}
	results := make([]chunkResult, 0, len(chunks))
	for i, diffChunk := range chunks {
		chunkData := d
		chunkData.Reviews = base.Reviews
		chunkData.IssueComments = base.IssueComments
		chunkData.ReviewComments = base.ReviewComments
		chunkData.Timeline = base.Timeline
		chunkData.Diff = diffChunk
		_, user, _, _ := reviewContextWithinLimit(owner, repo, chunkData, s.cfg.Gitea.BotUsername, s.cfg.Limits.ReviewContextBytes)
		if len(user) > s.cfg.Limits.ReviewContextBytes {
			return combined, fmt.Errorf("review diff chunk %d of %d exceeds the %d-byte safety limit", i+1, len(chunks), s.cfg.Limits.ReviewContextBytes)
		}
		result, err := reviewWithValidation(ctx, chunkSystem, user, diffChunk, false, tools, call, s.ai.Review)
		combined.Usage = addUsage(combined.Usage, result.Usage)
		if err != nil {
			return combined, fmt.Errorf("review diff chunk %d of %d: %w", i+1, len(chunks), err)
		}
		if result.Event != "APPROVE" || strings.TrimSpace(result.Summary) != "" || len(result.Comments) > 0 {
			combined.Event = "COMMENT"
		}
		results = append(results, chunkResult{result: result})
		for _, comment := range result.Comments {
			key := fmt.Sprintf("%s\x00%d\x00%s", comment.Path, comment.Line, comment.Body)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			combined.Comments = append(combined.Comments, comment)
		}
		if strings.TrimSpace(result.Summary) != "" {
			base.IssueComments = append(base.IssueComments, gitea.Comment{Body: fmt.Sprintf("Earlier diff segment %d/%d summary: %s", i+1, len(chunks), result.Summary)})
		}
		if len(result.Comments) > 0 {
			var findings strings.Builder
			for _, comment := range result.Comments {
				fmt.Fprintf(&findings, "\n%s:%d: %s", comment.Path, comment.Line, comment.Body)
			}
			base.IssueComments = append(base.IssueComments, gitea.Comment{Body: fmt.Sprintf("Earlier diff segment %d/%d findings:%s", i+1, len(chunks), findings.String())})
		}
	}
	chunkResults := make([]llm.Result, len(results))
	for i, item := range results {
		chunkResults[i] = item.result
	}
	combined.Summary = aggregateChunkSummaries(chunkResults)
	return combined, nil
}

func aggregateChunkSummaries(results []llm.Result) string {
	var summary string
	for i, result := range results {
		if strings.TrimSpace(result.Summary) == "" {
			continue
		}
		segmentSummary := fmt.Sprintf("Diff segment %d/%d: %s", i+1, len(results), strings.TrimSpace(result.Summary))
		summary = appendSummary(summary, segmentSummary)
	}
	return summary
}

func appendSummary(current, next string) string {
	if current == "" {
		return next
	}
	return current + "\n\n" + next
}

func (s *Service) reviewIfAllBotThreadsResolved(ctx context.Context, owner, repo string, number int64, event webhook.Event) (llm.Usage, error) {
	d, err := s.load(ctx, owner, repo, number, false)
	if err != nil {
		return llm.Usage{}, err
	}
	if d.PR.State != "open" || d.PR.Draft || hasUnresolvedBotComments(d.ReviewComments, s.cfg.Gitea.BotUsername) {
		return llm.Usage{}, nil
	}
	return s.run(ctx, owner, repo, number, webhook.TriggerReviewRequest, event)
}

func hasUnresolvedBotComments(comments []gitea.Comment, bot string) bool {
	resolvedThreads := make(map[string]bool)
	for _, comment := range comments {
		if !strings.EqualFold(userName(comment.User), bot) {
			continue
		}
		key := threadKey(comment)
		if comment.Resolver != nil {
			resolvedThreads[key] = true
		}
	}
	for _, comment := range comments {
		if strings.EqualFold(userName(comment.User), bot) && !resolvedThreads[threadKey(comment)] {
			return true
		}
	}
	return false
}

func resolvableBotCommentIDs(comments []gitea.Comment, bot string, requested []int64) []int64 {
	eligible := make(map[int64]struct{})
	for _, comment := range unresolvedBotCommentRoots(comments, bot) {
		eligible[comment.ID] = struct{}{}
	}
	seen := make(map[int64]struct{}, len(requested))
	var out []int64
	for _, id := range requested {
		if _, ok := eligible[id]; !ok {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func unresolvedBotCommentRoots(comments []gitea.Comment, bot string) []gitea.Comment {
	roots := make(map[string]gitea.Comment)
	resolved := make(map[string]bool)
	for _, comment := range comments {
		if !strings.EqualFold(userName(comment.User), bot) || comment.ID <= 0 || comment.ReviewID <= 0 || comment.Path == "" || comment.Position <= 0 {
			continue
		}
		key := threadKey(comment)
		if comment.Resolver != nil {
			resolved[key] = true
		}
		root, exists := roots[key]
		if !exists || (comment.CreatedAt != "" && (root.CreatedAt == "" || comment.CreatedAt < root.CreatedAt)) || (comment.CreatedAt == root.CreatedAt && comment.ID < root.ID) {
			roots[key] = comment
		}
	}
	var out []gitea.Comment
	for key, root := range roots {
		if !resolved[key] {
			out = append(out, root)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func threadKey(comment gitea.Comment) string {
	return fmt.Sprintf("%d/%s/%d", comment.ReviewID, comment.Path, comment.Position)
}

func addUsage(a, b llm.Usage) llm.Usage {
	a.ToolCalls += b.ToolCalls
	a.ToolRounds += b.ToolRounds
	a.ToolErrors += b.ToolErrors
	a.ToolResultsOmitted += b.ToolResultsOmitted
	a.ToolRoundLimitReached = a.ToolRoundLimitReached || b.ToolRoundLimitReached
	a.InputTokens += b.InputTokens
	a.OutputTokens += b.OutputTokens
	a.TotalTokens += b.TotalTokens
	a.CachedInput += b.CachedInput
	a.Available = a.Available || b.Available
	return a
}

func validateReviewOutput(event, summary string, comments []gitea.InlineComment) error {
	if len(comments) == 0 && strings.TrimSpace(summary) == "" && event != "APPROVE" {
		return errors.New("AI returned neither a review summary nor valid inline comments")
	}
	return nil
}

func reviewWithValidation(ctx context.Context, system, user, diff string, threadReply bool, tools []llm.Tool, call func(context.Context, string, map[string]any) (any, error), review func(context.Context, string, string, []llm.Tool, func(context.Context, string, map[string]any) (any, error), ...string) (llm.Result, error)) (llm.Result, error) {
	var totalUsage llm.Usage
	var retryInstruction string
	for attempt := 0; attempt < 2; attempt++ {
		result, err := review(ctx, system, user, tools, call, retryInstruction)
		totalUsage = addUsage(totalUsage, result.Usage)
		if err != nil {
			result.Usage = totalUsage
			return result, err
		}
		comments := diffvalidate.GiteaComments(diff, toDiffComments(result.Comments))
		valid := validateReviewOutput(result.Event, result.Summary, comments) == nil
		if threadReply {
			reply := result.Summary
			if result.ThreadReply != nil && strings.TrimSpace(*result.ThreadReply) != "" {
				reply = *result.ThreadReply
			}
			valid = strings.TrimSpace(reply) != ""
		}
		if valid {
			result.Usage = totalUsage
			return result, nil
		} else if attempt == 0 {
			if threadReply {
				retryInstruction = prompt.RetryThreadReply
			} else {
				retryInstruction = prompt.RetryReview
			}
		}
	}
	if threadReply {
		return llm.Result{Usage: totalUsage}, errors.New("AI returned an empty thread reply after retry")
	}
	return llm.Result{Usage: totalUsage}, errors.New("AI returned neither a review summary nor valid inline comments after retry")
}

func (s *Service) discoverMCPTools(ctx context.Context) (*mcpbridge.Session, []llm.Tool, map[string]string, error) {
	if s.cfg.MCP.URL == "" {
		return nil, nil, nil, nil
	}
	bridge := mcpbridge.Client{
		URL: s.cfg.MCP.URL, Token: s.cfg.MCP.Token, AuthHeader: s.cfg.MCP.AuthHeader,
		LogRequests: s.cfg.LogAPIRequests, Logger: s.log,
	}
	session, err := bridge.Connect(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	limits := s.cfg.Limits
	discovered, err := mcpbridge.List(ctx, session, limits.MCPToolListPages, limits.MCPDiscoveredTools)
	if err != nil {
		closeErr := session.Close()
		return nil, nil, nil, errors.Join(fmt.Errorf("list MCP tools: %w", err), closeErr)
	}
	if len(discovered) == 0 {
		if err := session.Close(); err != nil {
			return nil, nil, nil, fmt.Errorf("close MCP session: %w", err)
		}
		return nil, nil, nil, nil
	}
	allowedTools := make(map[string]struct{}, len(s.cfg.MCP.AllowedTools))
	for _, name := range s.cfg.MCP.AllowedTools {
		allowedTools[name] = struct{}{}
	}
	var enabledTools map[string]struct{}
	if s.cfg.MCP.EnabledTools != nil {
		enabledTools = make(map[string]struct{}, len(s.cfg.MCP.EnabledTools))
		for _, name := range s.cfg.MCP.EnabledTools {
			enabledTools[name] = struct{}{}
		}
	}

	tools := make([]llm.Tool, 0, len(discovered))
	toolNames := make(map[string]string, len(discovered))
	var schemaBytes int
	for _, discoveredTool := range discovered {
		if !mcpToolSelected(discoveredTool.Name, enabledTools) {
			continue
		}
		_, explicitlyAllowed := allowedTools[discoveredTool.Name]
		if !discoveredTool.ReadOnly && !explicitlyAllowed {
			s.log.Warn("skipping MCP tool without read-only annotation", "tool", discoveredTool.Name)
			continue
		}
		schema, err := json.Marshal(discoveredTool.InputSchema)
		if err != nil {
			closeErr := session.Close()
			return nil, nil, nil, errors.Join(fmt.Errorf("encode schema for MCP tool %q: %w", discoveredTool.Name, err), closeErr)
		}
		if len(schema) == 0 || string(schema) == "null" {
			schema = json.RawMessage(`{"type":"object"}`)
		}
		if len(schema) > limits.MCPToolSchemaBytes || schemaBytes+len(schema) > limits.MCPTotalSchemaBytes || len(tools) >= limits.MCPExposedTools {
			s.log.Warn("skipping MCP tool that exceeds schema limits", "tool", discoveredTool.Name)
			continue
		}
		schemaBytes += len(schema)
		name := openAIToolName(discoveredTool.Name, toolNames)
		toolNames[name] = discoveredTool.Name
		tools = append(tools, llm.Tool{
			Type: "function",
			Function: llm.Function{
				Name: name, Description: discoveredTool.Description,
				Parameters: schema,
			},
		})
	}
	if len(tools) == 0 {
		if err := session.Close(); err != nil {
			return nil, nil, nil, fmt.Errorf("close MCP session: %w", err)
		}
		return nil, nil, nil, nil
	}
	return session, tools, toolNames, nil
}

func mcpToolSelected(name string, enabled map[string]struct{}) bool {
	if enabled != nil {
		if _, ok := enabled[name]; !ok {
			return false
		}
	}
	return true
}

func openAIToolName(name string, used map[string]string) string {
	var b strings.Builder
	for _, r := range name {
		if r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
		if b.Len() >= 48 {
			break
		}
	}
	base := strings.Trim(b.String(), "_")
	if base == "" {
		base = "mcp_tool"
	}
	candidate := base
	for suffix := 2; used[candidate] != "" && used[candidate] != name; suffix++ {
		candidate = fmt.Sprintf("%s_%d", base, suffix)
	}
	return candidate
}

func toDiffComments(in []llm.Comment) []diffvalidate.Comment {
	out := make([]diffvalidate.Comment, 0, len(in))
	for _, c := range in {
		out = append(out, diffvalidate.Comment{Path: c.Path, Line: c.Line, Body: c.Body})
	}
	return out
}
func reviewContext(owner, repo string, d contextData, bot string, includeHistory bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Repository: %s/%s\nPull request: #%d %s\nURL: %s\nBase: %s (%s)\nHead: %s (%s)\nDescription:\n%s\n", owner, repo, d.PR.Number, d.PR.Title, d.PR.HTMLURL, d.PR.Base.Ref, d.PR.Base.SHA, d.PR.Head.Ref, d.PR.Head.SHA, d.PR.Body)
	if !includeHistory {
		fmt.Fprintf(&b, "\nDiff:\n%s\n", d.Diff)
		return b.String()
	}
	b.WriteString("\n")
	b.WriteString(reviewHistory(d, bot))
	fmt.Fprintf(&b, "\nDiff:\n%s\n", d.Diff)
	return b.String()
}

func formatReviewComment(c gitea.Comment, bot, marker string) string {
	return fmt.Sprintf("Comment ID: %d by %s%s%s: %s\n", c.ID, userName(c.User), botSuffix(c.User, bot), marker, c.Body)
}

func resolvedBotThreads(comments []gitea.Comment, bot string) map[string]bool {
	botThreads := make(map[string]bool)
	resolved := make(map[string]bool)
	for _, comment := range comments {
		if comment.ReviewID <= 0 || comment.Path == "" || comment.Position <= 0 {
			continue
		}
		key := threadKey(comment)
		if strings.EqualFold(userName(comment.User), bot) {
			botThreads[key] = true
		}
		if comment.Resolver != nil {
			resolved[key] = true
		}
	}
	for key := range resolved {
		if !botThreads[key] {
			delete(resolved, key)
		}
	}
	return resolved
}

func reviewContextWithinLimit(owner, repo string, d contextData, bot string, limit int) (contextData, string, int, int) {
	d.Timeline = append([]gitea.TimelineEvent(nil), d.Timeline...)
	d.Reviews = append([]gitea.Review(nil), d.Reviews...)
	d.IssueComments = append([]gitea.Comment(nil), d.IssueComments...)
	d.ReviewComments = append([]gitea.Comment(nil), d.ReviewComments...)
	protected := make(map[int64]bool)
	for _, root := range unresolvedBotCommentRoots(d.ReviewComments, bot) {
		protected[root.ID] = true
	}
	resolvedThreads := resolvedBotThreads(d.ReviewComments, bot)
	for _, comment := range d.ReviewComments {
		if resolvedThreads[threadKey(comment)] {
			protected[comment.ID] = true
		}
	}
	omittedCount, omittedBytes := 0, 0
	for {
		user := reviewContext(owner, repo, d, bot, true)
		if len(user) <= limit {
			return d, user, omittedCount, omittedBytes
		}

		// Drop the largest history entry first, preserving shorter discussion
		// that may still help review the current changes.
		group, index, largest := -1, -1, -1
		for i, event := range d.Timeline {
			if len(event.Body) > largest {
				group, index, largest = 3, i, len(event.Body)
			}
		}
		for i, review := range d.Reviews {
			if len(review.Body) > largest {
				group, index, largest = 0, i, len(review.Body)
			}
		}
		for i, comment := range d.IssueComments {
			if len(comment.Body) > largest {
				group, index, largest = 1, i, len(comment.Body)
			}
		}
		for i, comment := range d.ReviewComments {
			if !protected[comment.ID] && len(comment.Body) > largest {
				group, index, largest = 2, i, len(comment.Body)
			}
		}
		if group < 0 {
			return d, user, omittedCount, omittedBytes
		}
		switch group {
		case 3:
			omittedBytes += len(d.Timeline[index].Body)
			d.Timeline = append(d.Timeline[:index], d.Timeline[index+1:]...)
		case 0:
			omittedBytes += len(d.Reviews[index].Body)
			d.Reviews = append(d.Reviews[:index], d.Reviews[index+1:]...)
		case 1:
			omittedBytes += len(d.IssueComments[index].Body)
			d.IssueComments = append(d.IssueComments[:index], d.IssueComments[index+1:]...)
		case 2:
			omittedBytes += len(d.ReviewComments[index].Body)
			d.ReviewComments = append(d.ReviewComments[:index], d.ReviewComments[index+1:]...)
		}
		omittedCount++
	}
}

func botSuffix(u gitea.User, bot string) string {
	if strings.EqualFold(userName(u), bot) {
		return " (Giteye)"
	}
	return ""
}
func userName(u gitea.User) string {
	if u.Login != "" {
		return u.Login
	}
	return u.Username
}

func resolveThreadReply(eventComment webhook.Comment, actor string, comments []gitea.Comment, bot string) (gitea.Comment, gitea.Comment, bool) {
	var reply gitea.Comment
	for _, c := range comments {
		if c.ID == eventComment.ID && (actor == "" || strings.EqualFold(userName(c.User), actor)) {
			reply = c
			break
		}
	}
	if reply.ID == 0 || reply.ReviewID == 0 || reply.Path == "" || reply.Position <= 0 {
		return gitea.Comment{}, gitea.Comment{}, false
	}
	var root gitea.Comment
	for _, c := range comments {
		if c.ID == reply.ID || c.ReviewID != reply.ReviewID || c.Path != reply.Path || c.Position != reply.Position || !strings.EqualFold(userName(c.User), bot) {
			continue
		}
		if c.CreatedAt != "" && reply.CreatedAt != "" && c.CreatedAt > reply.CreatedAt {
			continue
		}
		if root.ID == 0 || (c.CreatedAt != "" && (root.CreatedAt == "" || c.CreatedAt < root.CreatedAt)) || (c.CreatedAt == root.CreatedAt && c.ID < root.ID) {
			root = c
		}
	}
	return root, reply, root.ID != 0
}

func isBotThreadReply(eventComment webhook.Comment, actor string, comments []gitea.Comment, bot string) bool {
	_, _, ok := resolveThreadReply(eventComment, actor, comments, bot)
	return ok
}

func threadContext(root, reply gitea.Comment, comments []gitea.Comment) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Root comment ID: %d by Giteye: %s\n", root.ID, root.Body)
	var thread []gitea.Comment
	for _, comment := range comments {
		if comment.ID == root.ID || comment.ReviewID != root.ReviewID || comment.Path != root.Path || comment.Position != root.Position {
			continue
		}
		thread = append(thread, comment)
	}
	sort.SliceStable(thread, func(i, j int) bool { return thread[i].CreatedAt < thread[j].CreatedAt })
	foundReply := false
	for _, c := range thread {
		marker := ""
		if c.ID == reply.ID {
			marker = " (current reply)"
			foundReply = true
		}
		fmt.Fprintf(&b, "Reply ID: %d by %s%s: %s\n", c.ID, userName(c.User), marker, c.Body)
	}
	if !foundReply {
		fmt.Fprintf(&b, "Current reply by %s: %s\n", userName(reply.User), reply.Body)
	}
	return b.String()
}
