package gitea

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	sdk "gitea.dev/sdk"
)

type timelineTransport func(*http.Request) (*http.Response, error)

func (t timelineTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t(req)
}

func TestIssueTimelinePaginationAndEventDetails(t *testing.T) {
	var pages []string
	httpClient := &http.Client{Transport: timelineTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/api/v1/repos/o/r/issues/12/timeline" {
			t.Fatalf("unexpected request: %s", req.URL.Path)
		}
		page := req.URL.Query().Get("page")
		pages = append(pages, page)
		var body string
		if page == "1" {
			items := make([]string, 50)
			for i := range items {
				items[i] = fmt.Sprintf(`{"id":%d,"type":"comment","body":"ordinary"}`, i+1)
			}
			body = "[" + strings.Join(items, ",") + "]"
		} else {
			body = `[{"id":99,"type":"pull_push","body":"{\"is_force_push\":false,\"commit_ids\":[\"abc\"]}","created_at":"2026-12-25T12:49:54Z","user":{"login":"alice"}},{"id":100,"type":"review_request","assignee":{"login":"bot"}},{"id":101,"type":"change_target_branch"},{"id":102,"type":"unknown_event"}]`
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	api, err := sdk.NewClient("http://example.test", sdk.SetHTTPClient(httpClient))
	if err != nil {
		t.Fatal(err)
	}
	client := &Client{api: api}
	events, err := client.IssueTimeline(context.Background(), "o", "r", 12)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(pages, ",") != "1,2" || len(events) != 2 || events[0].Type != "pull_push" || !strings.Contains(events[0].Body, "abc") || events[0].User.Login != "alice" || events[1].Type != "change_target_branch" {
		t.Fatalf("unexpected timeline pages %v, events %+v", pages, events)
	}
}

func TestPullCommitMessagesPaginates(t *testing.T) {
	var pages []string
	httpClient := &http.Client{Transport: timelineTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/api/v1/repos/o/r/pulls/12/commits" {
			t.Fatalf("unexpected request: %s", req.URL.Path)
		}
		page := req.URL.Query().Get("page")
		pages = append(pages, page)
		body := `[{"sha":"last","commit":{"message":"fix: last"}}]`
		if page == "1" {
			items := make([]string, 50)
			for i := range items {
				items[i] = fmt.Sprintf(`{"sha":"sha-%d","commit":{"message":"change"}}`, i)
			}
			body = "[" + strings.Join(items, ",") + "]"
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	api, err := sdk.NewClient("http://example.test", sdk.SetHTTPClient(httpClient))
	if err != nil {
		t.Fatal(err)
	}
	messages, err := (&Client{api: api}).PullCommitMessages(context.Background(), "o", "r", 12)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(pages, ",") != "1,2" || len(messages) != 51 || messages["last"] != "fix: last" {
		t.Fatalf("unexpected pages %v or messages %+v", pages, messages)
	}
}
