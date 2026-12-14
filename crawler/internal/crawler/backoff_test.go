package crawler

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 14, 17, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		header string
		want   time.Duration
		ok     bool
	}{
		{"seconds", "120", 120 * time.Second, true},
		{"imgflip's real value", "1619", 1619 * time.Second, true},
		{"http date", now.Add(30 * time.Second).Format(http.TimeFormat), 30 * time.Second, true},
		{"date in the past means now", now.Add(-time.Minute).Format(http.TimeFormat), 0, true},
		{"missing", "", 0, false},
		{"garbage", "soon", 0, false},
		{"negative", "-5", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseRetryAfter(tt.header, now)
			if got != tt.want || ok != tt.ok {
				t.Errorf("parseRetryAfter(%q) = %v, %v; want %v, %v", tt.header, got, ok, tt.want, tt.ok)
			}
		})
	}
}

// tooManyThenOK answers 429 with the given Retry-After on the first request,
// then 200. hits counts every request that reached the server.
func tooManyThenOK(retryAfter string, hits *int64) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt64(hits, 1) == 1 {
			if retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			http.Error(w, "slow down", http.StatusTooManyRequests)
			return
		}
		w.Write([]byte("ok"))
	}))
}

func TestGetWithRetryWaitsForRetryAfter(t *testing.T) {
	var hits int64
	srv := tooManyThenOK("1", &hits)
	defer srv.Close()

	c := newTestCrawler("test-agent")
	c.config.MaxBackoff = 5 * time.Second

	start := time.Now()
	resp, err := c.getWithRetry(srv.URL+"/page", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200 after waiting out the 429", resp.StatusCode)
	}
	if elapsed := time.Since(start); elapsed < time.Second {
		t.Errorf("retried after %v; the server asked for 1s", elapsed)
	}
	if got := atomic.LoadInt64(&hits); got != 2 {
		t.Errorf("server saw %d requests, want 2", got)
	}
}

func TestGetWithRetrySkipsHostWhenWaitExceedsMaxBackoff(t *testing.T) {
	var hits int64
	srv := tooManyThenOK("3600", &hits)
	defer srv.Close()

	c := newTestCrawler("test-agent")
	c.config.MaxBackoff = 2 * time.Second

	start := time.Now()
	if _, err := c.getWithRetry(srv.URL+"/a", nil); !errors.Is(err, errHostBackedOff) {
		t.Errorf("err = %v, want errHostBackedOff", err)
	}
	// Any later request to the same host, from any worker, must not reach it.
	if _, err := c.getWithRetry(srv.URL+"/b", nil); !errors.Is(err, errHostBackedOff) {
		t.Errorf("second request err = %v, want errHostBackedOff", err)
	}
	if got := atomic.LoadInt64(&hits); got != 1 {
		t.Errorf("server saw %d requests after asking for an hour's pause, want 1", got)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("took %v; it should give up at once rather than wait", elapsed)
	}
}

func TestGetWithRetryAssumesDefaultWaitWithoutRetryAfter(t *testing.T) {
	var hits int64
	srv := tooManyThenOK("", &hits)
	defer srv.Close()

	c := newTestCrawler("test-agent")
	c.config.MaxBackoff = time.Second // below the default wait, so the host is skipped

	if _, err := c.getWithRetry(srv.URL+"/a", nil); !errors.Is(err, errHostBackedOff) {
		t.Errorf("err = %v, want errHostBackedOff (a bare 429 implies %v)", err, defaultRetryAfter)
	}
	if got := atomic.LoadInt64(&hits); got != 1 {
		t.Errorf("server saw %d requests, want 1", got)
	}
}

func TestStopInterruptsBackoff(t *testing.T) {
	var hits int64
	srv := tooManyThenOK("60", &hits)
	defer srv.Close()

	c := newTestCrawler("test-agent")
	c.config.MaxBackoff = 2 * time.Minute

	go func() {
		time.Sleep(200 * time.Millisecond)
		c.Stop()
	}()
	start := time.Now()
	if _, err := c.getWithRetry(srv.URL+"/a", nil); err == nil {
		t.Error("expected an error when stopped during the backoff")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("Stop took %v to interrupt a 60s backoff", elapsed)
	}
}

func TestMissingRobotsTxtIsFetchedOncePerHost(t *testing.T) {
	var robotsHits int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			atomic.AddInt64(&robotsHits, 1)
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := newTestCrawler("test-agent")
	for _, p := range []string{"/a", "/b", "/c"} {
		if !c.canCrawl(srv.URL + p) {
			t.Errorf("%s should be crawlable when robots.txt is missing", p)
		}
	}
	if got := atomic.LoadInt64(&robotsHits); got != 1 {
		t.Errorf("robots.txt requested %d times for one host, want 1", got)
	}
}

func TestRobotsTxtFetchRespectsHostBackoff(t *testing.T) {
	var hits int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&hits, 1)
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := newTestCrawler("test-agent")
	c.config.MaxBackoff = time.Second
	c.backOffHost(requestHost(srv.URL), time.Hour)

	c.canCrawl(srv.URL + "/page")
	if got := atomic.LoadInt64(&hits); got != 0 {
		t.Errorf("a backed-off host received %d requests, want 0", got)
	}
}

// A site can address us by product token in robots.txt; the full User-Agent
// (with version and contact URL) must still match that group.
func TestRobotsGroupMatchesSignedUserAgent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			w.Write([]byte("User-agent: giggles-ai-crawler\nDisallow: /\n\nUser-agent: *\nAllow: /\n"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := newTestCrawler("giggles-ai-crawler/1.0 (+https://giggles.ai)")
	if c.canCrawl(srv.URL + "/memes") {
		t.Error("robots.txt disallows giggles-ai-crawler, but the signed User-Agent was allowed")
	}
}
