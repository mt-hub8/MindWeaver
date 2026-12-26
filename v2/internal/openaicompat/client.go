// Package openaicompat implements the assistant's bounded local chat protocol.
// It has no dependency on an OpenAI account, SDK, proxy, or remote service.
package openaicompat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const MaxPromptBytes = 64 << 10
const maxResponseBytes = 1 << 20

var (
	ErrInvalidConfig    = errors.New("openai-compatible: invalid configuration")
	ErrInvalidRequest   = errors.New("openai-compatible: invalid request")
	ErrProtocol         = errors.New("openai-compatible: invalid response protocol")
	ErrUnavailable      = errors.New("openai-compatible: service unavailable")
	ErrResponseTooLarge = errors.New("openai-compatible: response exceeds size limit")
)

type Config struct {
	Endpoint string
	Model    string
	Timeout  time.Duration
}

type Client struct {
	origin    string
	model     string
	http      *http.Client
	transport *http.Transport
}

type Completion struct {
	Content   string
	RequestID string
}

type requestIDKey struct{}

func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

func printable(s string, max int) bool {
	return s != "" && len(s) <= max && utf8.ValidString(s) && strings.TrimSpace(s) == s &&
		strings.IndexFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) < 0
}

func New(config Config) (*Client, error) {
	u, err := url.Parse(config.Endpoint)
	if err != nil || config.Endpoint != strings.TrimSpace(config.Endpoint) || u.Scheme != "http" || u.Opaque != "" ||
		u.User != nil || (u.Path != "" && u.Path != "/") || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, ErrInvalidConfig
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil || !ip.IsLoopback() || ip.Is4In6() || ip.Zone() != "" {
		return nil, ErrInvalidConfig
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 || !printable(config.Model, 255) ||
		config.Timeout < time.Millisecond || config.Timeout > 60*time.Second {
		return nil, ErrInvalidConfig
	}
	address := net.JoinHostPort(ip.String(), strconv.Itoa(port))
	dialer := &net.Dialer{Timeout: min(config.Timeout, 5*time.Second), KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy: nil, DisableCompression: true, MaxConnsPerHost: 2, MaxIdleConnsPerHost: 2,
		IdleConnTimeout: 30 * time.Second, MaxResponseHeaderBytes: 64 << 10, ResponseHeaderTimeout: config.Timeout,
		DialContext: func(ctx context.Context, network, target string) (net.Conn, error) {
			if target != address || (network != "tcp" && network != "tcp4" && network != "tcp6") {
				return nil, ErrInvalidConfig
			}
			return dialer.DialContext(ctx, network, address)
		},
	}
	return &Client{origin: "http://" + address, model: config.Model, transport: tr,
		http: &http.Client{Transport: tr, Timeout: config.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return ErrProtocol }}}, nil
}

func (c *Client) CloseIdleConnections() { c.transport.CloseIdleConnections() }

// Probe verifies that the configured served-model name is advertised.
func (c *Client) Probe(ctx context.Context) error {
	body, _, err := c.request(ctx, http.MethodGet, "/v1/models", nil)
	if err != nil {
		return err
	}
	if body["object"] != "list" {
		return ErrProtocol
	}
	models, ok := body["data"].([]any)
	if !ok || len(models) > 1000 {
		return ErrProtocol
	}
	found := false
	for _, value := range models {
		model, ok := value.(map[string]any)
		if !ok {
			return ErrProtocol
		}
		id, ok := model["id"].(string)
		if !ok || !printable(id, 255) {
			return ErrProtocol
		}
		found = found || id == c.model
	}
	if !found {
		return ErrUnavailable
	}
	return nil
}

// Generate returns the exact content string. Plan validation belongs to assistant.
func (c *Client) Generate(ctx context.Context, prompt string) (Completion, error) {
	if !utf8.ValidString(prompt) || strings.TrimSpace(prompt) == "" || len(prompt) > MaxPromptBytes {
		return Completion{}, ErrInvalidRequest
	}
	input := map[string]any{"model": c.model, "messages": []map[string]string{{"role": "user", "content": prompt}},
		"temperature": 0, "top_p": 1, "max_tokens": 256, "stream": false}
	body, requestID, err := c.request(ctx, http.MethodPost, "/v1/chat/completions", input)
	if err != nil {
		return Completion{}, err
	}
	if body["object"] != "chat.completion" || body["model"] != c.model {
		return Completion{}, ErrProtocol
	}
	choices, ok := body["choices"].([]any)
	if !ok || len(choices) != 1 {
		return Completion{}, ErrProtocol
	}
	choice, ok := choices[0].(map[string]any)
	if !ok || choice["finish_reason"] != "stop" || choice["index"] != json.Number("0") {
		return Completion{}, ErrProtocol
	}
	message, ok := choice["message"].(map[string]any)
	if !ok || message["role"] != "assistant" {
		return Completion{}, ErrProtocol
	}
	content, ok := message["content"].(string)
	if !ok || strings.TrimSpace(content) == "" {
		return Completion{}, ErrProtocol
	}
	if refusal := message["refusal"]; refusal != nil && refusal != "" {
		return Completion{}, ErrProtocol
	}
	if calls := message["tool_calls"]; calls != nil {
		items, ok := calls.([]any)
		if !ok || len(items) != 0 {
			return Completion{}, ErrProtocol
		}
	}
	if message["function_call"] != nil {
		return Completion{}, ErrProtocol
	}
	return Completion{Content: content, RequestID: requestID}, nil
}

func (c *Client) request(ctx context.Context, method, path string, input any) (map[string]any, string, error) {
	if ctx == nil {
		return nil, "", ErrInvalidRequest
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	var encoded []byte
	if input != nil {
		encoded, _ = json.Marshal(input)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.origin+path, bytes.NewReader(encoded))
	if err != nil {
		return nil, "", ErrInvalidRequest
	}
	req.Header.Set("Accept", "application/json")
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if id, ok := ctx.Value(requestIDKey{}).(string); ok {
		if !printable(id, 128) {
			return nil, "", ErrInvalidRequest
		}
		req.Header.Set("X-Request-Id", id)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, "", context.DeadlineExceeded
		}
		return nil, "", ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", ErrUnavailable
	}
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || resp.Header.Get("Content-Encoding") != "" {
		return nil, "", ErrProtocol
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, "", context.DeadlineExceeded
		}
		return nil, "", ErrUnavailable
	}
	if len(data) > maxResponseBytes {
		return nil, "", ErrResponseTooLarge
	}
	if !utf8.Valid(data) {
		return nil, "", ErrProtocol
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	budget := 32768
	value, err := readValue(decoder, 0, &budget)
	if err != nil {
		return nil, "", ErrProtocol
	}
	if _, err = decoder.Token(); err != io.EOF {
		return nil, "", ErrProtocol
	}
	body, ok := value.(map[string]any)
	if !ok || body["error"] != nil {
		return nil, "", ErrProtocol
	}
	id := resp.Header.Get("X-Request-Id")
	if id != "" && (!printable(id, 128) || (req.Header.Get("X-Request-Id") != "" && id != req.Header.Get("X-Request-Id"))) {
		return nil, "", ErrProtocol
	}
	return body, id, nil
}

// Bound depth/tokens and reject duplicate or mis-cased duplicate names before
// materializing the protocol envelope. Exact lookups reject aliases for required fields.
func readValue(d *json.Decoder, depth int, budget *int) (any, error) {
	*budget--
	if depth > 32 || *budget < 0 {
		return nil, ErrProtocol
	}
	token, err := d.Token()
	if err != nil {
		return nil, err
	}
	delim, composite := token.(json.Delim)
	if !composite {
		return token, nil
	}
	switch delim {
	case '{':
		result := map[string]any{}
		seen := map[string]bool{}
		for d.More() {
			keyToken, err := d.Token()
			key, ok := keyToken.(string)
			if err != nil || !ok || seen[strings.ToLower(key)] {
				return nil, ErrProtocol
			}
			seen[strings.ToLower(key)] = true
			result[key], err = readValue(d, depth+1, budget)
			if err != nil {
				return nil, err
			}
		}
		if end, err := d.Token(); err != nil || end != json.Delim('}') {
			return nil, ErrProtocol
		}
		return result, nil
	case '[':
		result := []any{}
		for d.More() {
			value, err := readValue(d, depth+1, budget)
			if err != nil {
				return nil, err
			}
			result = append(result, value)
		}
		if end, err := d.Token(); err != nil || end != json.Delim(']') {
			return nil, ErrProtocol
		}
		return result, nil
	default:
		return nil, ErrProtocol
	}
}
