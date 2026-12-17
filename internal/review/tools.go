package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"giteye/internal/llm"
	mcpbridge "giteye/internal/mcp"
)

func (s *Service) reviewTools(session *mcpbridge.Session, tools []llm.Tool, toolNames map[string]string) ([]llm.Tool, func(context.Context, string, map[string]any) (any, error)) {
	noteName := openAIToolName("giteye_save_note", toolNames)
	tools = append(tools, llm.Tool{Type: "function", Function: llm.Function{
		Name:        noteName,
		Description: "Save a brief private working note in this review conversation. Distinguish verified facts from hypotheses; include what still needs checking. Notes are not published and do not persist across separate review conversations.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"note":{"type":"string","maxLength":2000}},"required":["note"]}`),
	}})

	call := func(ctx context.Context, name string, args map[string]any) (any, error) {
		if name == noteName {
			note, ok := args["note"].(string)
			if !ok || strings.TrimSpace(note) == "" || len(note) > 8000 {
				return nil, errors.New("note must be non-empty and at most 8000 bytes")
			}
			return "Working note recorded in this conversation.", nil
		}

		if session == nil {
			return nil, errors.New("unknown tool")
		}
		actual, ok := toolNames[name]
		if !ok || actual == "" {
			return nil, fmt.Errorf("unknown MCP tool")
		}

		callCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		value, isError, err := mcpbridge.Call(callCtx, session, actual, args)
		if err != nil {
			s.log.Warn("MCP tool call failed", "tool", actual, "cause", s.safeError(err))
		}
		return llm.ToolResponse{Value: value, IsError: isError}, err
	}
	return tools, call
}
