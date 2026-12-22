// Package httpengine is the shared HTTP client engine used by device polling,
// filter steps and the platform API. It supports authentication, retries,
// timeouts, bounded responses, per-host statistics and named work queues.
package httpengine

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultMaxBody = 4 << 20 // 4 MiB for the generic engine
	// DefaultDeviceMaxBody matches the historical 1 MiB polling limit.
	DeviceMaxBody = 1 << 20
	// DefaultUserAgent is sent unless overridden by headers.
	DefaultUserAgent = "router-matter"
	maxJobHistory    = 200
)

// Auth describes optional request authentication. Type is one of "", "none",
// "basic", "bearer" or "header".
type Auth struct {
	Type     string `json:"type,omitempty"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	Token    string `json:"token,omitempty"`
	Header   string `json:"header,omitempty"`
	Value    string `json:"value,omitempty"`
}

// Request is one HTTP request. Body may be nil, a string (sent verbatim), or
// any JSON-serialisable value (encoded as JSON). Internal callers can set
// RawBody to send exact bytes.
type Request struct {
	Method             string            `json:"method,omitempty"`
	URL                string            `json:"url"`
	Headers            map[string]string `json:"headers,omitempty"`
	Body               any               `json:"body,omitempty"`
	RawBody            []byte            `json:"-"`
	ContentType        string            `json:"contentType,omitempty"`
	Auth               *Auth             `json:"auth,omitempty"`
	TimeoutMs          int               `json:"timeoutMs,omitempty"`
	Retries            int               `json:"retries,omitempty"`
	RetryDelayMs       int               `json:"retryDelayMs,omitempty"`
	MaxBodyBytes       int64             `json:"maxBodyBytes,omitempty"`
	InsecureSkipVerify bool              `json:"insecureSkipVerify,omitempty"`
	FollowRedirects    *bool             `json:"followRedirects,omitempty"`
}

// Response is the normalized result of a request. Error is set both for
// transport failures and for non-2xx responses (OK is false then).
type Response struct {
	Status     int               `json:"status"`
	OK         bool              `json:"ok"`
	Headers    map[string]string `json:"headers,omitempty"`
	Body       string            `json:"body,omitempty"`
	JSON       any               `json:"json,omitempty"`
	DurationMs int64             `json:"durationMs"`
	Attempts   int               `json:"attempts"`
	Error      string            `json:"error,omitempty"`
}

// HostStats aggregates requests to one host.
type HostStats struct {
	Requests  int64  `json:"requests"`
	Failures  int64  `json:"failures"`
	Retries   int64  `json:"retries"`
	TotalMs   int64  `json:"totalMs"`
	InFlight  int64  `json:"inFlight"`
	LastError string `json:"lastError,omitempty"`
}

// Stats is a snapshot of engine counters.
type Stats struct {
	Requests  int64                `json:"requests"`
	Failures  int64                `json:"failures"`
	Retries   int64                `json:"retries"`
	InFlight  int64                `json:"inFlight"`
	TotalMs   int64                `json:"totalMs"`
	ByHost    map[string]HostStats `json:"byHost"`
	Queues    []QueueStats         `json:"queues"`
	JobCount  int                  `json:"jobCount"`
	StartedAt int64                `json:"startedAt"`
}

// QueueStats describes one named queue.
type QueueStats struct {
	Name      string `json:"name"`
	Depth     int    `json:"depth"`
	Active    int    `json:"active"`
	Workers   int    `json:"workers"`
	Completed int64  `json:"completed"`
	Failed    int64  `json:"failed"`
}

// Job is an asynchronous request submitted to a queue.
type Job struct {
	ID         string    `json:"id"`
	Queue      string    `json:"queue"`
	Status     string    `json:"status"` // queued | running | done | failed
	CreatedAt  int64     `json:"createdAt"`
	StartedAt  int64     `json:"startedAt,omitempty"`
	FinishedAt int64     `json:"finishedAt,omitempty"`
	Request    Request   `json:"request"`
	Response   *Response `json:"response,omitempty"`
	Error      string    `json:"error,omitempty"`
}

type queue struct {
	name      string
	mu        sync.Mutex
	ch        chan *Job
	workers   int
	active    int
	completed int64
	failed    int64
	started   bool
	engine    *Engine
}

// Engine executes HTTP requests and queues.
type Engine struct {
	baseTransport *http.Transport
	defaultClient *http.Client

	statsMu   sync.Mutex
	requests  int64
	failures  int64
	retries   int64
	inFlight  int64
	totalMs   int64
	byHost    map[string]*HostStats
	startedAt time.Time

	queuesMu sync.Mutex
	queues   map[string]*queue

	jobsMu   sync.Mutex
	jobs     map[string]*Job
	jobOrder []string
	nextJob  uint64
}

// New creates a ready-to-use engine.
func New() *Engine {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	return &Engine{
		baseTransport: tr,
		defaultClient: &http.Client{Transport: tr},
		byHost:        map[string]*HostStats{},
		queues:        map[string]*queue{},
		jobs:          map[string]*Job{},
		startedAt:     time.Now(),
	}
}

// Default is the process-wide engine.
var Default = New()

// Validate checks a request before execution.
func Validate(req *Request) error {
	if strings.TrimSpace(req.URL) == "" {
		return fmt.Errorf("url is required")
	}
	u, err := url.Parse(strings.TrimSpace(req.URL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("url must be an absolute http:// or https:// URL")
	}
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions:
	default:
		return fmt.Errorf("unsupported method %q", method)
	}
	if req.TimeoutMs < 0 || req.TimeoutMs > 300000 {
		return fmt.Errorf("timeoutMs must be 0..300000")
	}
	if req.Retries < 0 || req.Retries > 10 {
		return fmt.Errorf("retries must be 0..10")
	}
	if req.RetryDelayMs < 0 || req.RetryDelayMs > 60000 {
		return fmt.Errorf("retryDelayMs must be 0..60000")
	}
	if req.MaxBodyBytes < 0 || req.MaxBodyBytes > 64<<20 {
		return fmt.Errorf("maxBodyBytes must be 0..67108864")
	}
	if req.Auth != nil {
		switch req.Auth.Type {
		case "", "none":
		case "basic":
			if req.Auth.Username == "" {
				return fmt.Errorf("auth.username is required for basic auth")
			}
		case "bearer":
			if req.Auth.Token == "" {
				return fmt.Errorf("auth.token is required for bearer auth")
			}
		case "header":
			if req.Auth.Header == "" {
				return fmt.Errorf("auth.header is required for header auth")
			}
		default:
			return fmt.Errorf("auth.type must be none, basic, bearer or header")
		}
	}
	for name := range req.Headers {
		if strings.TrimSpace(name) == "" || strings.ContainsAny(name, "\r\n:") {
			return fmt.Errorf("invalid header name %q", name)
		}
	}
	return nil
}

func encodeBody(req Request) ([]byte, string, error) {
	if req.RawBody != nil {
		return req.RawBody, req.ContentType, nil
	}
	if req.Body == nil {
		return nil, req.ContentType, nil
	}
	switch typed := req.Body.(type) {
	case string:
		return []byte(typed), req.ContentType, nil
	case []byte:
		return typed, req.ContentType, nil
	default:
		data, err := json.Marshal(typed)
		if err != nil {
			return nil, "", err
		}
		ct := req.ContentType
		if ct == "" {
			ct = "application/json"
		}
		return data, ct, nil
	}
}

func applyRequestHeaders(req *http.Request, headers map[string]string) {
	for k, v := range headers {
		if strings.EqualFold(k, "Host") {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
}

func applyAuth(req *http.Request, auth *Auth) error {
	if auth == nil {
		return nil
	}
	switch auth.Type {
	case "", "none":
	case "basic":
		req.SetBasicAuth(auth.Username, auth.Password)
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+auth.Token)
	case "header":
		if strings.TrimSpace(auth.Header) == "" || strings.ContainsAny(auth.Header, "\r\n:") {
			return fmt.Errorf("invalid auth header name")
		}
		req.Header.Set(auth.Header, auth.Value)
	default:
		return fmt.Errorf("unknown auth type %q", auth.Type)
	}
	return nil
}

// Do executes the request synchronously with retries.
func (e *Engine) Do(ctx context.Context, req Request) Response {
	if e == nil {
		e = Default
	}
	started := time.Now()
	res := Response{}
	if err := Validate(&req); err != nil {
		res.Error = err.Error()
		return res
	}
	body, contentType, err := encodeBody(req)
	if err != nil {
		res.Error = "cannot encode body: " + err.Error()
		return res
	}
	host := hostOf(req.URL)
	e.hostStarted(host)
	defer e.hostFinished(host, &res, started)

	maxBody := req.MaxBodyBytes
	if maxBody == 0 {
		maxBody = defaultMaxBody
	}
	timeout := time.Duration(req.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	method := strings.ToUpper(req.Method)
	if method == "" {
		method = http.MethodGet
	}
	delay := time.Duration(req.RetryDelayMs) * time.Millisecond
	if delay <= 0 {
		delay = 200 * time.Millisecond
	}

	client := e.defaultClient
	if req.InsecureSkipVerify || req.FollowRedirects != nil {
		tr := e.baseTransport.Clone()
		if req.InsecureSkipVerify {
			tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} // #nosec G402 - explicit per-request option
		}
		client = &http.Client{Transport: tr}
		if req.FollowRedirects != nil {
			client.CheckRedirect = func(*http.Request, []*http.Request) error {
				if *req.FollowRedirects {
					return nil
				}
				return http.ErrUseLastResponse
			}
		}
	}

	for attempt := 0; attempt <= req.Retries; attempt++ {
		if attempt > 0 {
			e.countRetry(host)
			select {
			case <-ctx.Done():
				res.Error = ctx.Err().Error()
				res.Attempts = attempt
				res.DurationMs = time.Since(started).Milliseconds()
				return res
			case <-time.After(delay):
			}
			// Exponential backoff, capped at 5 s.
			delay *= 2
			if delay > 5*time.Second {
				delay = 5 * time.Second
			}
		}
		res = e.attempt(ctx, client, method, req, body, contentType, timeout, maxBody)
		res.Attempts = attempt + 1
		if res.OK {
			break
		}
		// Retry only on transport errors and retryable status codes.
		if res.Status >= 400 && res.Status < 500 && res.Status != http.StatusTooManyRequests && res.Status != http.StatusRequestTimeout {
			break
		}
		if ctx.Err() != nil {
			break
		}
	}
	res.DurationMs = time.Since(started).Milliseconds()
	return res
}

func (e *Engine) attempt(ctx context.Context, client *http.Client, method string, r Request, body []byte, contentType string, timeout time.Duration, maxBody int64) Response {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	httpReq, err := http.NewRequestWithContext(cctx, method, r.URL, reader)
	if err != nil {
		return Response{Error: err.Error()}
	}
	httpReq.Header.Set("User-Agent", DefaultUserAgent)
	if contentType != "" {
		httpReq.Header.Set("Content-Type", contentType)
	}
	applyRequestHeaders(httpReq, r.Headers)
	if err := applyAuth(httpReq, r.Auth); err != nil {
		return Response{Error: err.Error()}
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		msg := err.Error()
		if errors.Is(cctx.Err(), context.DeadlineExceeded) {
			msg = fmt.Sprintf("timeout after %d ms", timeout.Milliseconds())
		}
		return Response{Error: msg}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return Response{Status: resp.StatusCode, Error: err.Error()}
	}
	if int64(len(data)) > maxBody {
		return Response{Status: resp.StatusCode, Error: fmt.Sprintf("response is larger than %d bytes", maxBody)}
	}
	out := Response{
		Status:  resp.StatusCode,
		OK:      resp.StatusCode >= 200 && resp.StatusCode < 300,
		Headers: map[string]string{},
		Body:    string(data),
	}
	for k := range resp.Header {
		out.Headers[k] = resp.Header.Get(k)
	}
	if len(data) > 0 {
		var decoded any
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		if err := dec.Decode(&decoded); err == nil {
			out.JSON = normalizeJSON(decoded)
		}
	}
	if !out.OK {
		out.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	return out
}

// normalizeJSON converts json.Number values into float64/int64 so responses
// marshal cleanly through the API.
func normalizeJSON(v any) any {
	switch typed := v.(type) {
	case json.Number:
		if i, err := typed.Int64(); err == nil {
			return i
		}
		if f, err := typed.Float64(); err == nil {
			return f
		}
		return typed.String()
	case map[string]any:
		for k, item := range typed {
			typed[k] = normalizeJSON(item)
		}
		return typed
	case []any:
		for i, item := range typed {
			typed[i] = normalizeJSON(item)
		}
		return typed
	default:
		return v
	}
}

func hostOf(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil && u.Host != "" {
		return u.Host
	}
	return "invalid"
}

func (e *Engine) hostStarted(host string) {
	e.statsMu.Lock()
	e.requests++
	e.inFlight++
	hs := e.byHost[host]
	if hs == nil {
		hs = &HostStats{}
		e.byHost[host] = hs
	}
	hs.Requests++
	hs.InFlight++
	e.statsMu.Unlock()
}

func (e *Engine) hostFinished(host string, res *Response, started time.Time) {
	ms := time.Since(started).Milliseconds()
	e.statsMu.Lock()
	e.inFlight--
	e.totalMs += ms
	hs := e.byHost[host]
	if hs == nil {
		hs = &HostStats{}
		e.byHost[host] = hs
	}
	hs.InFlight--
	hs.TotalMs += ms
	if !res.OK {
		e.failures++
		hs.Failures++
		if res.Error != "" {
			hs.LastError = res.Error
		}
	}
	e.statsMu.Unlock()
}

func (e *Engine) countRetry(host string) {
	e.statsMu.Lock()
	e.retries++
	hs := e.byHost[host]
	if hs == nil {
		hs = &HostStats{}
		e.byHost[host] = hs
	}
	hs.Retries++
	e.statsMu.Unlock()
}

// Stats returns a snapshot of engine counters.
func (e *Engine) Stats() Stats {
	if e == nil {
		e = Default
	}
	out := Stats{ByHost: map[string]HostStats{}}
	e.statsMu.Lock()
	out.Requests = e.requests
	out.Failures = e.failures
	out.Retries = e.retries
	out.InFlight = e.inFlight
	out.TotalMs = e.totalMs
	out.StartedAt = e.startedAt.UnixMilli()
	for host, hs := range e.byHost {
		out.ByHost[host] = *hs
	}
	e.statsMu.Unlock()
	out.Queues = e.QueueStats()
	out.JobCount = len(e.jobOrderSnapshot())
	return out
}

// ParseInt is a tiny helper used by clients converting query parameters.
func ParseInt(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}
