package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestConversationContinuesAfterToolLimit(t *testing.T) {
	var requests []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		requests = append(requests, request)
		w.Header().Set("Content-Type", "application/json")
		if len(requests) == 1 {
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"research","arguments":"{}"}}]}}]}`)
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"{\"action\":\"leave\"}"}}]}`)
	}))
	defer server.Close()

	client := New(Config{BaseURL: server.URL, APIKey: "test", Model: "test"})
	tools := []Tool{{Type: "function", Function: Function{Name: "research", Parameters: json.RawMessage(`{"type":"object"}`)}}}
	decisions := 0
	result, err := client.ReviewConversation(context.Background(), "system", "first", tools,
		func(context.Context, string, map[string]any) (any, error) { return "data", nil }, 1,
		func(content string) (string, bool, error) {
			decisions++
			return "next finding", decisions == 2, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if decisions != 2 || result.Usage.ToolRounds != 1 || !result.Usage.ToolRoundLimitReached {
		t.Fatalf("decisions = %d, usage = %+v", decisions, result.Usage)
	}
	if !reflect.DeepEqual(requests[0]["tools"], requests[1]["tools"]) || !reflect.DeepEqual(requests[1]["tools"], requests[2]["tools"]) {
		t.Fatal("tool definitions changed")
	}
	if requests[1]["tool_choice"] != "none" || requests[2]["tool_choice"] != "none" {
		t.Fatal("tools remained available after the limit")
	}
	messages := requests[2]["messages"].([]any)
	last := messages[len(messages)-1].(map[string]any)
	if last["role"] != "user" || last["content"] != "next finding" {
		t.Fatalf("next message = %v", last)
	}
}
