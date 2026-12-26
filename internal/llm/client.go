package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"giteye/internal/prompt"

	openai "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
)

type Config struct {
	BaseURL, APIKey, Model string
	MaxToolRounds          int
	MaxToolResultBytes     int
	LogRequests            bool
	Logger                 *slog.Logger
}

type Comment struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Body string `json:"body"`
}

type Result struct {
	Event           string    `json:"event"`
	Summary         string    `json:"summary"`
	Comments        []Comment `json:"comments"`
	ResolveComments []int64   `json:"resolve_comments"`
	ThreadReply     *string   `json:"thread_reply"`
	ResolveThread   bool      `json:"resolve_thread"`
	Usage           Usage     `json:"-"`
}

type Usage struct {
	ToolCalls             int
	ToolRounds            int
	ToolErrors            int
	ToolResultsOmitted    int
	ToolRoundLimitReached bool
	InputTokens           int64
	OutputTokens          int64
	TotalTokens           int64
	CachedInput           int64
	Available             bool
}

type ToolResponse struct {
	Value   any
	IsError bool
}

func IsContextLimit(err error) bool {
	var apiErr *openai.Error
	return errors.As(err, &apiErr) && (apiErr.Code == "context_length_exceeded" || apiErr.Code == "context_window_exceeded")
}

type Tool struct {
	Type     string   `json:"type"`
	Function Function `json:"function"`
}

type Function struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
}

type Client struct {
	cfg Config
	api *openai.Client
	log *slog.Logger
}

// New creates a client for the configured OpenAI-compatible endpoint.
func New(c Config) *Client {
	if c.MaxToolRounds < 1 {
		c.MaxToolRounds = 6
	}
	if c.MaxToolResultBytes < 1 {
		c.MaxToolResultBytes = 64 << 10
	}
	httpClient := &http.Client{Timeout: 4 * time.Minute}
	api := openai.NewClient(
		option.WithAPIKey(c.APIKey),
		option.WithBaseURL(strings.TrimRight(c.BaseURL, "/")),
		option.WithHTTPClient(httpClient),
	)
	logger := c.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Client{cfg: c, api: &api, log: logger}
}

// Review requests a structured review from the model. Callers can improve
// provider-side prompt caching by keeping stable context before changing input.
func (c *Client) Review(ctx context.Context, system, user string, tools []Tool, call func(context.Context, string, map[string]any) (any, error), additionalInstructions ...string) (Result, error) {
	return c.ReviewWithToolRoundLimit(ctx, system, user, tools, call, c.cfg.MaxToolRounds, additionalInstructions...)
}

// ReviewWithToolRoundLimit runs one review conversation with a caller-provided
// tool round limit. The limit includes every tool call round in the conversation.
func (c *Client) ReviewWithToolRoundLimit(ctx context.Context, system, user string, tools []Tool, call func(context.Context, string, map[string]any) (any, error), maxToolRounds int, additionalInstructions ...string) (Result, error) {
	if len(tools) > 0 {
		if maxToolRounds < 1 {
			maxToolRounds = c.cfg.MaxToolRounds
		}
		additionalInstructions = append([]string{fmt.Sprintf(prompt.ToolRoundLimit, maxToolRounds)}, additionalInstructions...)
	}
	messages := []openai.ChatCompletionMessageParamUnion{openai.SystemMessage(system), openai.UserMessage(user)}
	for _, instruction := range additionalInstructions {
		if strings.TrimSpace(instruction) != "" {
			messages = append(messages, openai.SystemMessage(instruction))
		}
	}
	return c.review(ctx, messages, tools, call, maxToolRounds, nil)
}

// ReviewConversation processes each ordinary model response and continues with
// the next user message until the callback reports that the work is complete.
func (c *Client) ReviewConversation(ctx context.Context, system, user string, tools []Tool, call func(context.Context, string, map[string]any) (any, error), maxToolRounds int, next func(string) (string, bool, error)) (Result, error) {
	messages := []openai.ChatCompletionMessageParamUnion{
		openai.SystemMessage(system),
		openai.UserMessage(user),
		openai.SystemMessage(fmt.Sprintf(prompt.ToolRoundLimit, maxToolRounds)),
	}
	return c.review(ctx, messages, tools, call, maxToolRounds, next)
}

func (c *Client) review(ctx context.Context, messages []openai.ChatCompletionMessageParamUnion, tools []Tool, call func(context.Context, string, map[string]any) (any, error), maxToolRounds int, next func(string) (string, bool, error)) (Result, error) {
	jsonFormat := openai.ResponseFormatJSONObjectParam{Type: "json_object"}
	usage := Usage{}
	for round := 0; ; round++ {
		withTools := len(tools) > 0
		canCallTools := withTools && usage.ToolRounds < maxToolRounds
		if withTools && !canCallTools {
			usage.ToolRoundLimitReached = true
		}
		params := openai.ChatCompletionNewParams{
			Messages:       messages,
			Model:          openai.ChatModel(c.cfg.Model),
			ResponseFormat: openai.ChatCompletionNewParamsResponseFormatUnion{OfJSONObject: &jsonFormat},
		}
		if withTools {
			for _, tool := range tools {
				if tool.Type != "function" {
					continue
				}
				var schema openai.FunctionParameters
				if err := json.Unmarshal(tool.Function.Parameters, &schema); err != nil {
					return Result{Usage: usage}, fmt.Errorf("decode MCP tool schema: %w", err)
				}
				params.Tools = append(params.Tools, openai.ChatCompletionFunctionTool(openai.FunctionDefinitionParam{
					Name:        tool.Function.Name,
					Description: openai.String(tool.Function.Description),
					Parameters:  schema,
				}))
			}
			if !canCallTools {
				// Keep tool definitions stable across rounds for prompt caching.
				params.ToolChoice = openai.ChatCompletionToolChoiceOptionUnionParam{OfAuto: openai.String("none")}
			}
		}

		started := time.Now()
		completion, err := c.api.Chat.Completions.New(ctx, params)
		c.logAPIRequest(params, round+1, started, completion, err)
		if err != nil {
			return Result{Usage: usage}, fmt.Errorf("OpenAI-compatible chat completion: %w", err)
		}
		usage.InputTokens += completion.Usage.PromptTokens
		usage.OutputTokens += completion.Usage.CompletionTokens
		usage.TotalTokens += completion.Usage.TotalTokens
		usage.CachedInput += completion.Usage.PromptTokensDetails.CachedTokens
		usage.Available = usage.Available || completion.Usage.TotalTokens > 0 || completion.Usage.PromptTokens > 0 || completion.Usage.CompletionTokens > 0 || completion.Usage.PromptTokensDetails.CachedTokens > 0
		if len(completion.Choices) == 0 {
			return Result{Usage: usage}, errors.New("AI endpoint returned no choices")
		}
		message := completion.Choices[0].Message
		if len(message.ToolCalls) > 0 && !canCallTools {
			return Result{Usage: usage}, errors.New("AI exceeded the configured tool rounds")
		}
		if len(message.ToolCalls) == 0 {
			if next != nil {
				followup, done, err := next(message.Content)
				if err != nil {
					return Result{Usage: usage}, err
				}
				if done {
					return Result{Usage: usage}, nil
				}
				messages = append(messages, message.ToParam(), openai.UserMessage(followup))
				continue
			}
			var result Result
			if err := json.Unmarshal([]byte(message.Content), &result); err != nil {
				return Result{Usage: usage}, fmt.Errorf("decode AI review JSON: %w", err)
			}
			if result.Event != "APPROVE" {
				result.Event = "COMMENT"
			}
			result.Usage = usage
			return result, nil
		}

		usage.ToolRounds++
		usage.ToolCalls += len(message.ToolCalls)
		messages = append(messages, message.ToParam())
		for _, toolCall := range message.ToolCalls {
			var args map[string]any
			if err := json.Unmarshal([]byte(toolCall.Function.Arguments), &args); err != nil {
				return Result{Usage: usage}, fmt.Errorf("decode MCP tool arguments: %w", err)
			}
			value, callErr := call(ctx, toolCall.Function.Name, args)
			if callErr != nil {
				usage.ToolErrors++
				value = map[string]string{"error": callErr.Error()}
			} else if response, ok := value.(ToolResponse); ok {
				if response.IsError {
					usage.ToolErrors++
				}
				value = response.Value
			}
			limit := c.cfg.MaxToolResultBytes
			content, size, err := toolContent(value, limit)
			if err != nil {
				return Result{Usage: usage}, err
			}
			if size > limit {
				usage.ToolResultsOmitted++
				c.log.Warn("MCP tool result omitted: size limit exceeded", "tool", toolCall.Function.Name, "result_bytes", size, "limit_bytes", c.cfg.MaxToolResultBytes, "round", round+1)
			}
			messages = append(messages, openai.ToolMessage(content, toolCall.ID))
		}
	}
}

func (c *Client) logAPIRequest(params openai.ChatCompletionNewParams, round int, started time.Time, completion *openai.ChatCompletion, err error) {
	if !c.cfg.LogRequests {
		return
	}
	requestBytes := 0
	if encoded, encodeErr := json.Marshal(params); encodeErr == nil {
		requestBytes = len(encoded)
	}
	attrs := []any{
		"provider", "ai", "operation", "chat.completions", "model", c.cfg.Model,
		"round", round, "request_bytes", requestBytes,
		"duration", time.Since(started).Round(time.Millisecond),
	}
	if err != nil {
		attrs = append(attrs, "status", "failed", "error_type", fmt.Sprintf("%T", err))
	} else {
		toolCalls := 0
		if len(completion.Choices) > 0 {
			toolCalls = len(completion.Choices[0].Message.ToolCalls)
		}
		attrs = append(attrs,
			"status", "completed",
			"input_tokens", completion.Usage.PromptTokens,
			"output_tokens", completion.Usage.CompletionTokens,
			"cached_input_tokens", completion.Usage.PromptTokensDetails.CachedTokens,
			"tool_calls", toolCalls,
		)
	}
	c.log.Info("API request", attrs...)
}

func toolContent(value any, maxBytes int) (string, int, error) {
	if text, ok := value.(string); ok {
		if len(text) > maxBytes {
			return fmt.Sprintf(`{"error":"MCP tool result exceeded the %d-byte limit; request a narrower result"}`, maxBytes), len(text), nil
		}
		return text, len(text), nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return "", 0, fmt.Errorf("encode MCP tool result: %w", err)
	}
	if len(data) > maxBytes {
		return fmt.Sprintf(`{"error":"MCP tool result exceeded the %d-byte limit; request a narrower result"}`, maxBytes), len(data), nil
	}
	return string(data), len(data), nil
}
