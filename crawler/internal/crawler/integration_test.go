package crawler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/temoto/robotstxt"
)

// newTestCrawler builds a Crawler suitable for unit tests that need an HTTP
// client and robots cache without going through New() (which requires start
// URLs and creates directories).
func newTestCrawler(userAgent string) *Crawler {
	return &Crawler{
		config:      Config{UserAgent: userAgent},
		client:      &http.Client{Timeout: 5 * time.Second},
		robotsCache: make(map[string]*robotstxt.RobotsData),
		done:        make(chan struct{}),
		queue:       make(chan string),
	}
}

func TestCanCrawl(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("User-agent: *\nDisallow: /private\n"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := newTestCrawler("test-agent")

	if !c.canCrawl(srv.URL + "/public/page.html") {
		t.Error("expected /public to be crawlable")
	}
	if c.canCrawl(srv.URL + "/private/secret.html") {
		t.Error("expected /private to be blocked by robots.txt")
	}
}

func TestCanCrawlAllowsWhenRobotsMissing(t *testing.T) {
	// Server returns 404 for everything, including /robots.txt -> fail open.
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()

	c := newTestCrawler("test-agent")
	if !c.canCrawl(srv.URL + "/anything.html") {
		t.Error("expected crawling to be allowed when robots.txt returns 404")
	}
}

func TestCrawlerIntegration(t *testing.T) {
	const imageBody = "\xff\xd8\xff\xe0fake-jpeg-bytes"

	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r) // no robots restrictions
	})
	mux.HandleFunc("/ai-meme.jpg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write([]byte(imageBody))
	})
	mux.HandleFunc("/page2.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><body>second page</body></html>`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		// Includes both an image and an <a> link so the enqueue path is exercised.
		w.Write([]byte(`<html><body><img src="/ai-meme.jpg"><a href="/page2.html">next</a></body></html>`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	dir := t.TempDir()
	c, err := New(Config{
		Workers:   1,
		Delay:     0,
		MaxPages:  5,
		StartURLs: []string{srv.URL + "/"},
		UserAgent: "test-agent",
		LocalDir:  dir,
		// InsecureSkipVerify intentionally left false; httptest.NewServer is plain HTTP.
	})
	if err != nil {
		t.Fatal(err)
	}

	stats, err := c.Run()
	if err != nil {
		t.Fatal(err)
	}

	// The start page plus the linked page should both be crawled.
	if stats.PagesCrawled < 2 {
		t.Errorf("expected at least 2 pages crawled, got %d", stats.PagesCrawled)
	}
	if stats.ImagesFound < 1 {
		t.Errorf("expected at least 1 image found, got %d", stats.ImagesFound)
	}
	if stats.ImagesDownloaded < 1 {
		t.Errorf("expected at least 1 image downloaded, got %d", stats.ImagesDownloaded)
	}

	// The downloaded image should be written to the local directory.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Error("expected at least one file written to the local directory")
	}
}

func TestCrawlerDownloadsEachImageOnce(t *testing.T) {
	const imageBody = "\xff\xd8\xff\xe0fake-jpeg-bytes"

	var fetches int64
	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", http.NotFound)
	mux.HandleFunc("/ai-meme.jpg", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&fetches, 1)
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write([]byte(imageBody))
	})
	// Two distinct pages that both reference the same image URL.
	mux.HandleFunc("/page2.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><body><img src="/ai-meme.jpg"></body></html>`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><body><img src="/ai-meme.jpg"><a href="/page2.html">next</a></body></html>`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	dir := t.TempDir()
	c, err := New(Config{
		Workers:   1,
		Delay:     0,
		MaxPages:  5,
		StartURLs: []string{srv.URL + "/"},
		UserAgent: "test-agent",
		LocalDir:  dir,
	})
	if err != nil {
		t.Fatal(err)
	}

	stats, err := c.Run()
	if err != nil {
		t.Fatal(err)
	}

	// The image is linked from two pages but its bytes must be fetched and
	// saved only once -- re-downloading the same URL wastes bandwidth and
	// litters the output with _1, _2, ... copies of identical content.
	if got := atomic.LoadInt64(&fetches); got != 1 {
		t.Errorf("expected image URL to be fetched once, was fetched %d times", got)
	}
	if stats.ImagesDownloaded != 1 {
		t.Errorf("expected ImagesDownloaded == 1, got %d", stats.ImagesDownloaded)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var images []string
	for _, e := range entries {
		if e.Name() != MetaFile {
			images = append(images, e.Name())
		}
	}
	if len(images) != 1 {
		t.Errorf("expected exactly 1 image written, got %d: %v", len(images), images)
	}
}

func TestCrawlerRetriesTransientErrors(t *testing.T) {
	var hits int64
	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", http.NotFound)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Fail the first request with a transient 503, then succeed.
		if atomic.AddInt64(&hits, 1) == 1 {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><body>ok</body></html>`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c, err := New(Config{
		Workers:   1,
		Delay:     0,
		MaxPages:  5,
		StartURLs: []string{srv.URL + "/"},
		UserAgent: "test-agent",
		LocalDir:  t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}

	stats, err := c.Run()
	if err != nil {
		t.Fatal(err)
	}

	// A single retry should recover the 503 and the page should be crawled.
	if stats.PagesCrawled != 1 {
		t.Errorf("expected 1 page crawled after retrying a transient 503, got %d", stats.PagesCrawled)
	}
	if got := atomic.LoadInt64(&hits); got != 2 {
		t.Errorf("expected the page to be fetched twice (fail then retry), got %d", got)
	}
}

func TestStopIsGraceful(t *testing.T) {
	// Each page links to a fresh deeper path, so the queue keeps growing and the
	// crawler would run indefinitely without intervention.
	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", http.NotFound)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<html><body><a href="%sx.html">next</a></body></html>`, r.URL.Path)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c, err := New(Config{
		Workers:   2,
		Delay:     5 * time.Millisecond,
		MaxPages:  1_000_000,
		StartURLs: []string{srv.URL + "/"},
		UserAgent: "test-agent",
		LocalDir:  t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}

	finished := make(chan struct{})
	go func() {
		c.Run()
		close(finished)
	}()

	// Let it crawl briefly, then request a graceful stop.
	time.Sleep(150 * time.Millisecond)
	c.Stop()

	select {
	case <-finished:
		// Run returned -> graceful stop worked without panicking.
	case <-time.After(5 * time.Second):
		t.Fatal("crawler did not stop within 5s of Stop()")
	}
}

func TestCrawlerRecordsImageMetadata(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", http.NotFound)
	mux.HandleFunc("/i/b69yvx.jpg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write([]byte("\xff\xd8\xff\xe0fake-jpeg-bytes"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><body><img src="/i/b69yvx.jpg" alt="Greedy chatgpt data centres | image tagged in ai"></body></html>`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	dir := t.TempDir()
	c, err := New(Config{
		Workers:   1,
		MaxPages:  1,
		StartURLs: []string{srv.URL + "/"},
		UserAgent: "test-agent",
		LocalDir:  dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Run(); err != nil {
		t.Fatal(err)
	}

	meta, err := LoadImageMeta(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := ImageMeta{
		File:  "b69yvx.jpg",
		Alt:   "Greedy chatgpt data centres | image tagged in ai",
		Page:  srv.URL + "/",
		Image: srv.URL + "/i/b69yvx.jpg",
	}
	if got := meta["b69yvx.jpg"]; got != want {
		t.Errorf("metadata = %+v, want %+v", got, want)
	}
}

func TestLoadImageMetaMissingFileIsEmpty(t *testing.T) {
	meta, err := LoadImageMeta(t.TempDir())
	if err != nil {
		t.Fatalf("a directory with no metadata yet should not be an error: %v", err)
	}
	if len(meta) != 0 {
		t.Errorf("expected no metadata, got %v", meta)
	}
}
