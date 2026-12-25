package llm

import (
	"errors"
	"fmt"
	"testing"

	openai "github.com/openai/openai-go/v3"
)

func TestIsContextLimit(t *testing.T) {
	if !IsContextLimit(fmt.Errorf("request: %w", &openai.Error{Code: "context_length_exceeded"})) {
		t.Fatal("context limit error was not recognized")
	}
	if IsContextLimit(&openai.Error{Code: "rate_limit_exceeded"}) || IsContextLimit(errors.New("context_length_exceeded")) {
		t.Fatal("unrelated error was treated as a context limit")
	}
}
