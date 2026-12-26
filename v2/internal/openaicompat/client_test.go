package openaicompat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const validCompletion = `{"object":"chat.completion","model":"served-model","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"  exact output\n"}}]}`

func testClient(t *testing.T, handler http.HandlerFunc, timeout time.Duration) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := New(Config{Endpoint: server.URL, Model: "served-model", Timeout: timeout})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func TestWireParametersAndExactContent(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("ALL_PROXY", "http://127.0.0.1:1")
	var calls atomic.Int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" && r.Method == http.MethodGet {
			fmt.Fprint(w, `{"object":"list","data":[{"id":"served-model","object":"model"}]}`)
			return
		}
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			t.Error("unexpected route")
		}
		if r.Header.Get("X-Request-Id") != "owned-id-123" {
			t.Error("request ID not forwarded")
		}
		var input map[string]any
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
		}
		if input["model"] != "served-model" || input["temperature"] != float64(0) || input["top_p"] != float64(1) ||
			input["max_tokens"] != float64(256) || input["stream"] != false || len(input) != 6 {
			t.Errorf("wire params: %v", input)
		}
		messages := input["messages"].([]any)
		if len(messages) != 1 || messages[0].(map[string]any)["content"] != "original prompt" || messages[0].(map[string]any)["role"] != "user" {
			t.Error("chat content changed")
		}
		w.Header().Set("X-Request-Id", "owned-id-123")
		fmt.Fprint(w, validCompletion)
	}, time.Second)
	if err := client.Probe(t.Context()); err != nil {
		t.Fatal(err)
	}
	result, err := client.Generate(WithRequestID(t.Context(), "owned-id-123"), "original prompt")
	if err != nil || result.Content != "  exact output\n" || result.RequestID != "owned-id-123" {
		t.Fatalf("result=%#v err=%v", result, err)
	}
	if calls.Load() != 2 {
		t.Fatal("unexpected retry")
	}
}

func TestInvalidLoopbackConfiguration(t *testing.T) {
	for _, endpoint := range []string{"", "http://localhost:8000", "http://192.168.1.1:8000", "https://127.0.0.1:8000", "http://127.0.0.1", "http://127.0.0.1:8000/v1", "http://user@127.0.0.1:8000", "http://127.0.0.1:8000?", "http://[::ffff:127.0.0.1]:8000", " http://127.0.0.1:8000"} {
		if _, err := New(Config{Endpoint: endpoint, Model: "m", Timeout: time.Second}); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("accepted %q", endpoint)
		}
	}
	for _, timeout := range []time.Duration{0, -time.Second, 61 * time.Second} {
		if _, err := New(Config{Endpoint: "http://127.0.0.1:8000", Model: "m", Timeout: timeout}); !errors.Is(err, ErrInvalidConfig) {
			t.Fatal("invalid timeout accepted")
		}
	}
	for _, model := range []string{"", " m", "m\n", strings.Repeat("m", 256)} {
		if _, err := New(Config{Endpoint: "http://127.0.0.1:8000", Model: model, Timeout: time.Second}); !errors.Is(err, ErrInvalidConfig) {
			t.Fatal("invalid model accepted")
		}
	}
}

func TestRejectsInvalidAndIncompleteProtocolWithoutRetry(t *testing.T) {
	for name, raw := range map[string]string{
		"trailing": validCompletion + `{}`, "duplicate": strings.Replace(validCompletion, `"model":`, `"model":"served-model","model":`, 1),
		"alias":          strings.Replace(validCompletion, `"content":`, `"Content":`, 1),
		"case duplicate": strings.Replace(validCompletion, `"model":`, `"Model":"served-model","model":`, 1),
		"length stop":    strings.Replace(validCompletion, `"stop"`, `"length"`, 1),
		"wrong model":    strings.Replace(validCompletion, `"served-model"`, `"other"`, 1),
		"empty choices":  `{"object":"chat.completion","model":"served-model","choices":[]}`,
		"null content":   strings.Replace(validCompletion, `"  exact output\n"`, `null`, 1),
		"empty content":  strings.Replace(validCompletion, `"  exact output\n"`, `" "`, 1),
		"refusal":        strings.Replace(validCompletion, `"role":`, `"refusal":"no","role":`, 1),
		"tools":          strings.Replace(validCompletion, `"role":`, `"tool_calls":[{}],"role":`, 1),
		"error":          `{"error":{"message":"private provider detail"}}`, "utf8": "\xff", "nesting": strings.Repeat("[", 34) + "0" + strings.Repeat("]", 34),
	} {
		t.Run(name, func(t *testing.T) {
			var count atomic.Int32
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				count.Add(1)
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, raw)
			}, time.Second)
			if _, err := client.Generate(t.Context(), "prompt"); !errors.Is(err, ErrProtocol) {
				t.Fatalf("error=%v", err)
			}
			if count.Load() != 1 {
				t.Fatal("retried model request")
			}
		})
	}
}

func TestRedirectSizeHTTPErrorAndProbeMismatch(t *testing.T) {
	var redirected atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected.Add(1) }))
	defer target.Close()
	for name, handler := range map[string]http.HandlerFunc{
		"redirect": func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 302) },
		"status":   func(w http.ResponseWriter, r *http.Request) { http.Error(w, "private provider body", 500) },
		"size": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, strings.Repeat(" ", maxResponseBytes+1))
		},
		"media": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, validCompletion)
		},
	} {
		t.Run(name, func(t *testing.T) {
			client := testClient(t, handler, time.Second)
			if _, err := client.Generate(t.Context(), "prompt"); err == nil || strings.Contains(err.Error(), "private provider body") {
				t.Fatalf("error=%v", err)
			}
		})
	}
	if redirected.Load() != 0 {
		t.Fatal("followed redirect")
	}
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"object":"list","data":[{"id":"other"}]}`)
	}, time.Second)
	if err := client.Probe(t.Context()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("probe=%v", err)
	}
}

func TestCancellationTimeoutAndRequestBounds(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
		}
	}, 50*time.Millisecond)
	started := time.Now()
	if _, err := client.Generate(t.Context(), "prompt"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout=%v", err)
	}
	if time.Since(started) > time.Second {
		t.Fatal("timeout was not bounded")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := client.Generate(ctx, "prompt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel=%v", err)
	}
	if _, err := client.Generate(nil, "prompt"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("nil=%v", err)
	}
	for _, prompt := range []string{"", " ", "\xff", strings.Repeat("x", MaxPromptBytes+1)} {
		if _, err := client.Generate(t.Context(), prompt); !errors.Is(err, ErrInvalidRequest) {
			t.Fatal("invalid prompt accepted")
		}
	}
}

func TestRejectsMismatchedUpstreamRequestID(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-Id", "another-request")
		fmt.Fprint(w, validCompletion)
	}, time.Second)
	if _, err := client.Generate(WithRequestID(t.Context(), "owned-request"), "prompt"); !errors.Is(err, ErrProtocol) {
		t.Fatalf("mismatched ID accepted: %v", err)
	}
}

func TestCancellationInterruptsIncompleteResponseBody(t *testing.T) {
	entered := make(chan struct{})
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"object":`)
		w.(http.Flusher).Flush()
		close(entered)
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
		}
	}, time.Second)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan error, 1)
	go func() { _, err := client.Generate(ctx, "prompt"); finished <- err }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("request did not reach provider")
	}
	cancel()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled response body did not return")
	}
}
