package httpengine

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDoAuthJSONAndStats(t *testing.T) {
	var gotAuth, gotHeader, gotMethod, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotHeader = r.Header.Get("X-Custom")
		gotMethod = r.Method
		data, _ := io.ReadAll(r.Body)
		gotBody = string(data)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"value":42}`))
	}))
	defer srv.Close()

	eng := New()
	res := eng.Do(context.Background(), Request{
		Method:  "PUT",
		URL:     srv.URL + "/thing",
		Headers: map[string]string{"X-Custom": "hello"},
		Body:    map[string]any{"name": "kitchen"},
		Auth:    &Auth{Type: "bearer", Token: "tok"},
	})
	if !res.OK || res.Status != 200 {
		t.Fatalf("response: %+v", res)
	}
	if gotMethod != "PUT" || gotHeader != "hello" || gotAuth != "Bearer tok" {
		t.Fatalf("request not transmitted: method=%s header=%s auth=%s", gotMethod, gotHeader, gotAuth)
	}
	if !strings.Contains(gotBody, `"kitchen"`) {
		t.Fatalf("body = %q", gotBody)
	}
	obj, ok := res.JSON.(map[string]any)
	if !ok || obj["value"] != int64(42) {
		t.Fatalf("json = %#v", res.JSON)
	}
	st := eng.Stats()
	if st.Requests != 1 || st.Failures != 0 {
		t.Fatalf("stats = %+v", st)
	}
	hs := st.ByHost[strings.TrimPrefix(srv.URL, "http://")]
	if hs.Requests != 1 || hs.Failures != 0 {
		t.Fatalf("host stats = %+v", hs)
	}
}

func TestRetriesOnServerError(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	eng := New()
	res := eng.Do(context.Background(), Request{URL: srv.URL, Retries: 2, RetryDelayMs: 1})
	if !res.OK || res.Attempts != 3 {
		t.Fatalf("unexpected response: %+v", res)
	}
	if st := eng.Stats(); st.Retries != 2 {
		t.Fatalf("retries = %d", st.Retries)
	}
}

func TestDeviceBodyLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", DeviceMaxBody+10)))
	}))
	defer srv.Close()
	res := Default.Do(context.Background(), Request{URL: srv.URL, MaxBodyBytes: DeviceMaxBody})
	if res.OK || !strings.Contains(res.Error, "larger") {
		t.Fatalf("expected size error, got %+v", res)
	}
}

func TestQueueRunsAsync(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(map[string]any{"queued": true})
	}))
	defer srv.Close()

	eng := New()
	eng.EnsureQueue("fast", 2)
	job, err := eng.Enqueue("fast", Request{URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		cur, ok := eng.Job(job.ID)
		if !ok {
			t.Fatal("job disappeared")
		}
		if cur.Status == "done" || cur.Status == "failed" {
			if cur.Status != "done" || cur.Response == nil || !cur.Response.OK {
				t.Fatalf("job failed: %+v", cur)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job did not finish: %+v", cur)
		}
		time.Sleep(10 * time.Millisecond)
	}
	qs := eng.QueueStats()
	if len(qs) != 1 || qs[0].Name != "fast" || qs[0].Workers != 2 || qs[0].Completed != 1 {
		t.Fatalf("queue stats: %+v", qs)
	}
}

func TestValidate(t *testing.T) {
	bad := []Request{
		{URL: ""},
		{URL: "ftp://host/x"},
		{URL: "http://host/x", Method: "TRACE"},
		{URL: "http://host/x", Auth: &Auth{Type: "bearer"}},
		{URL: "http://host/x", Retries: 99},
	}
	for i, req := range bad {
		if err := Validate(&req); err == nil {
			t.Errorf("case %d: expected validation error", i)
		}
	}
	if err := Validate(&Request{URL: "https://example.com", Method: "PATCH"}); err != nil {
		t.Fatal(err)
	}
}
