package crawler

import (
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/giggles-ai/crawler/internal/s3"
	"github.com/temoto/robotstxt"
	"golang.org/x/net/html"
)

// Response size caps to guard against memory exhaustion from oversized or
// malicious responses.
const (
	maxHTMLSize   = 10 << 20 // 10 MB per HTML page
	maxImageSize  = 50 << 20 // 50 MB per image
	maxRobotsSize = 1 << 20  // 1 MB per robots.txt

	httpAttempts = 2                      // initial try + one retry on transient failure
	retryBackoff = 500 * time.Millisecond // pause before a retry
)

// Config holds crawler configuration
type Config struct {
	Workers            int
	Delay              time.Duration
	MaxPages           int
	StartURLs          []string // Multiple starting URLs
	UserAgent          string
	S3Client           *s3.Client
	LocalDir           string        // Local directory to save images
	InsecureSkipVerify bool          // Skip TLS certificate verification (use only for testing)
	AllowedDomains     []string      // If non-empty, only crawl links whose host is in this list
	SameDomain         bool          // If true, restrict crawling to the domains of the start URLs
	SamePath           bool          // If true, only follow links at or below a start URL's host and path
	MaxBackoff         time.Duration // Longest wait honored for a host's Retry-After; longer waits skip the host (0 = default)
}

// Stats holds crawler statistics
type Stats struct {
	PagesCrawled     int
	ImagesFound      int
	ImagesDownloaded int
	ImagesUploaded   int
	Errors           int
	Duration         time.Duration
}

// Crawler represents a web crawler
type Crawler struct {
	config            Config
	client            *http.Client
	visited           map[string]bool
	visitedMu         sync.RWMutex
	seenImages        map[string]bool // Image URLs already downloaded, to avoid refetching
	seenImagesMu      sync.Mutex
	robotsCache       map[string]*robotstxt.RobotsData
	robotsMu          sync.RWMutex
	queue             chan string
	stats             Stats
	statsMu           sync.RWMutex
	wg                sync.WaitGroup
	startTime         time.Time
	queueClosed       bool
	queueMu           sync.Mutex
	discoveredDomains map[string]bool // Track discovered domains
	domainsMu         sync.RWMutex
	done              chan struct{} // Closed to signal a graceful stop
	doneOnce          sync.Once
	allowedDomains    map[string]bool      // If non-empty, crawling is restricted to these hosts
	pathScopes        []*url.URL           // With SamePath, the start URLs links must sit under
	metaMu            sync.Mutex           // Serializes appends to the image metadata file
	backoffUntil      map[string]time.Time // Per host: no requests before this time (429 / Retry-After)
	backoffMu         sync.Mutex
}

// New creates a new crawler instance
func New(config Config) (*Crawler, error) {
	// Validate start URLs
	if len(config.StartURLs) == 0 {
		return nil, fmt.Errorf("at least one start URL is required")
	}
	for _, startURL := range config.StartURLs {
		_, err := url.Parse(startURL)
		if err != nil {
			return nil, fmt.Errorf("invalid start URL %s: %w", startURL, err)
		}
	}

	// Create local directory if specified
	if config.LocalDir != "" {
		err := os.MkdirAll(config.LocalDir, 0755)
		if err != nil {
			return nil, fmt.Errorf("failed to create local directory %s: %w", config.LocalDir, err)
		}
		log.Printf("Local image directory created: %s", config.LocalDir)
	}

	transport := &http.Transport{
		MaxIdleConns:       100,
		IdleConnTimeout:    90 * time.Second,
		DisableCompression: false,
	}
	if config.InsecureSkipVerify {
		log.Println("WARNING: TLS certificate verification is disabled")
		transport.TLSClientConfig = &tls.Config{
			InsecureSkipVerify: true,
		}
	}

	c := &Crawler{
		config: config,
		client: &http.Client{
			Timeout:   30 * time.Second,
			Transport: transport,
		},
		visited:           make(map[string]bool),
		seenImages:        make(map[string]bool),
		robotsCache:       make(map[string]*robotstxt.RobotsData),
		queue:             make(chan string, config.MaxPages*2),
		startTime:         time.Now(),
		discoveredDomains: make(map[string]bool),
		done:              make(chan struct{}),
		allowedDomains:    make(map[string]bool),
	}

	// Initialize discovered domains with start URLs
	for _, startURL := range config.StartURLs {
		if domain := c.extractDomain(startURL); domain != "" {
			c.domainsMu.Lock()
			c.discoveredDomains[domain] = true
			c.domainsMu.Unlock()
		}
	}

	// Build the allow-list for domain scoping. An empty list means "no
	// restriction" (the historical behavior of following links anywhere).
	for _, d := range config.AllowedDomains {
		if d = strings.TrimSpace(d); d != "" {
			c.allowedDomains[d] = true
		}
	}
	if config.SamePath {
		for _, startURL := range config.StartURLs {
			if u, err := url.Parse(startURL); err == nil && u.Host != "" {
				c.pathScopes = append(c.pathScopes, u)
			}
		}
	}
	if config.SameDomain {
		for _, startURL := range config.StartURLs {
			if domain := c.extractDomain(startURL); domain != "" {
				c.allowedDomains[domain] = true
			}
		}
	}

	return c, nil
}

// isAllowedDomain reports whether urlStr is in scope for crawling. With no
// configured allow-list, every domain is permitted.
func (c *Crawler) isAllowedDomain(urlStr string) bool {
	if len(c.allowedDomains) == 0 {
		return true
	}
	return c.allowedDomains[c.extractDomain(urlStr)]
}

// isInScope reports whether a discovered link may be enqueued: its domain must
// be allowed and, with SamePath, it must sit at or below a start URL's path.
// Pagination such as /tag/ai?page=2 stays in scope; /tag/aiart does not.
func (c *Crawler) isInScope(urlStr string) bool {
	if !c.isAllowedDomain(urlStr) {
		return false
	}
	if len(c.pathScopes) == 0 {
		return true
	}
	u, err := url.Parse(urlStr)
	if err != nil {
		return false
	}
	for _, scope := range c.pathScopes {
		if !strings.EqualFold(u.Host, scope.Host) {
			continue
		}
		prefix := strings.TrimRight(scope.Path, "/")
		if prefix == "" || u.Path == prefix || strings.HasPrefix(u.Path, prefix+"/") {
			return true
		}
	}
	return false
}

// Run starts the crawler
func (c *Crawler) Run() (*Stats, error) {
	// Add all start URLs to queue
	for _, startURL := range c.config.StartURLs {
		if c.enqueue(startURL) {
			log.Printf("Added start URL to queue: %s", startURL)
		} else {
			log.Printf("Queue full, skipping URL: %s", startURL)
		}
	}

	// Start worker goroutines
	for i := 0; i < c.config.Workers; i++ {
		c.wg.Add(1)
		go c.worker(i)
	}

	// Start coordinator to close queue when done
	go c.coordinator()

	// Wait for all workers to finish
	c.wg.Wait()
	c.closeQueue()

	// Calculate duration
	c.statsMu.Lock()
	c.stats.Duration = time.Since(c.startTime)
	c.statsMu.Unlock()

	return &c.stats, nil
}

// coordinator monitors the crawler and closes the queue when appropriate
func (c *Crawler) coordinator() {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-c.done:
			return
		case <-ticker.C:
		}

		c.statsMu.RLock()
		pagesCrawled := c.stats.PagesCrawled
		c.statsMu.RUnlock()

		// Close queue if we've reached max pages
		if pagesCrawled >= c.config.MaxPages {
			c.closeQueue()
			return
		}

		// Check if queue is empty and we've processed at least one page
		// This handles the case where the first page fails
		if len(c.queue) == 0 && pagesCrawled > 0 {
			// Wait a bit more to see if any new URLs are added
			time.Sleep(2 * time.Second)
			if len(c.queue) == 0 {
				c.closeQueue()
				return
			}
		}
	}
}

// closeQueue safely closes the queue. It shares queueMu with enqueue so a
// close can never race with an in-flight send (which would panic).
func (c *Crawler) closeQueue() {
	c.queueMu.Lock()
	defer c.queueMu.Unlock()
	if !c.queueClosed {
		close(c.queue)
		c.queueClosed = true
	}
}

// enqueue adds a URL to the queue without blocking. Holding queueMu while
// sending guarantees we never send on a queue that closeQueue has closed.
// Returns false if the queue is closed or full.
func (c *Crawler) enqueue(urlStr string) bool {
	c.queueMu.Lock()
	defer c.queueMu.Unlock()
	if c.queueClosed {
		return false
	}
	select {
	case c.queue <- urlStr:
		return true
	default:
		return false
	}
}

// Stop signals the crawler to stop gracefully: workers finish their current
// page, the queue is closed, and Run returns with the stats collected so far.
// Safe to call multiple times and from any goroutine.
func (c *Crawler) Stop() {
	c.doneOnce.Do(func() {
		close(c.done)
		c.closeQueue()
	})
}

// worker processes URLs from the queue
func (c *Crawler) worker(id int) {
	defer c.wg.Done()

	for {
		var urlStr string
		select {
		case <-c.done:
			return
		case u, ok := <-c.queue:
			if !ok {
				return
			}
			urlStr = u
		}

		// Check if we've reached max pages
		c.statsMu.RLock()
		if c.stats.PagesCrawled >= c.config.MaxPages {
			c.statsMu.RUnlock()
			return
		}
		c.statsMu.RUnlock()

		// Atomically check-and-mark visited in a single critical section so two
		// workers can't both pass the check and process the same URL.
		c.visitedMu.Lock()
		if c.visited[urlStr] {
			c.visitedMu.Unlock()
			continue
		}
		c.visited[urlStr] = true
		c.visitedMu.Unlock()

		// Check robots.txt
		if !c.canCrawl(urlStr) {
			log.Printf("[Worker %d] Blocked by robots.txt, skipping: %s", id, urlStr)
			// Mark as visited so we don't try again, but don't count as crawled
			// Continue to next URL in queue
			continue
		}

		// Respect delay
		time.Sleep(c.config.Delay)

		// Fetch and process page
		err := c.processPage(urlStr, id)
		if err != nil {
			log.Printf("[Worker %d] Error processing %s: %v", id, urlStr, err)
			c.statsMu.Lock()
			c.stats.Errors++
			c.statsMu.Unlock()
		}

		// Update pages crawled
		c.statsMu.Lock()
		c.stats.PagesCrawled++
		c.statsMu.Unlock()

		// Check if we should stop
		c.statsMu.RLock()
		if c.stats.PagesCrawled >= c.config.MaxPages {
			c.statsMu.RUnlock()
			return
		}
		c.statsMu.RUnlock()
	}
}

// canCrawl checks if a URL can be crawled according to robots.txt
func (c *Crawler) canCrawl(urlStr string) bool {
	parsedURL, err := url.Parse(urlStr)
	if err != nil {
		return false
	}

	robotsURL := fmt.Sprintf("%s://%s/robots.txt", parsedURL.Scheme, parsedURL.Host)

	// Check cache first
	c.robotsMu.RLock()
	robotsData, exists := c.robotsCache[robotsURL]
	c.robotsMu.RUnlock()

	if !exists {
		// Fetch robots.txt
		robotsData = c.fetchRobotsTxt(robotsURL)
		if robotsData != nil {
			c.robotsMu.Lock()
			c.robotsCache[robotsURL] = robotsData
			c.robotsMu.Unlock()
		}
	}

	if robotsData == nil {
		// If we can't fetch robots.txt, allow crawling (fail open)
		return true
	}

	// Check if our user agent can access this path
	group := robotsData.FindGroup(c.config.UserAgent)
	if group == nil {
		// No specific rules for our user agent, check default
		group = robotsData.FindGroup("*")
	}

	if group != nil {
		// Test expects the request path (optionally with query), not the full
		// URL — passing the full URL means rules like "Disallow: /private"
		// never match and robots.txt is silently ignored.
		path := parsedURL.Path
		if path == "" {
			path = "/"
		}
		if parsedURL.RawQuery != "" {
			path += "?" + parsedURL.RawQuery
		}
		return group.Test(path)
	}

	// Default to allowing if no rules found
	return true
}

// fetchRobotsTxt fetches and parses robots.txt. It goes through getWithRetry,
// so a host that asked us to back off isn't contacted. A 4xx (no robots.txt)
// yields allow-all rules, which canCrawl caches so the host isn't asked again
// for every page. nil means the fetch failed; canCrawl fails open and retries
// on a later page.
func (c *Crawler) fetchRobotsTxt(robotsURL string) *robotstxt.RobotsData {
	resp, err := c.getWithRetry(robotsURL, map[string]string{"User-Agent": c.config.UserAgent})
	if err != nil {
		return nil
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 && resp.StatusCode <= 499 {
		robotsData, _ := robotstxt.FromStatusAndBytes(resp.StatusCode, nil)
		return robotsData
	}
	if resp.StatusCode != http.StatusOK {
		return nil
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRobotsSize))
	if err != nil {
		return nil
	}

	robotsData, err := robotstxt.FromBytes(body)
	if err != nil {
		return nil
	}

	return robotsData
}

// processPage fetches a page and extracts images and links
// getWithRetry issues a GET for urlStr, retrying once on a network error or a
// 5xx response. Sites under load return sporadic 502/503/522 (seen in the wild
// from memegenerator.net); a single backed-off retry recovers most of them
// without hammering the origin. The caller owns closing the response body.
func (c *Crawler) getWithRetry(urlStr string, headers map[string]string) (*http.Response, error) {
	host := requestHost(urlStr)
	var lastErr error
	transient := false
	for attempt := 0; attempt < httpAttempts; attempt++ {
		if transient {
			select {
			case <-time.After(retryBackoff):
			case <-c.done:
				return nil, fmt.Errorf("stopped before retry")
			}
		}
		// Honor any pause the host asked for, ours or another worker's.
		if err := c.waitForHost(host); err != nil {
			return nil, err
		}

		req, err := http.NewRequest("GET", urlStr, nil)
		if err != nil {
			return nil, err
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}

		resp, err := c.client.Do(req)
		if err != nil {
			lastErr, transient = err, true
			continue
		}
		// 429 (and 503 that says when to come back) is the server asking us to
		// slow down: pause the whole host for as long as it asks.
		retryAfter, hasRetryAfter := parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		if resp.StatusCode == http.StatusTooManyRequests ||
			(resp.StatusCode == http.StatusServiceUnavailable && hasRetryAfter) {
			resp.Body.Close()
			if !hasRetryAfter {
				retryAfter = defaultRetryAfter
			}
			c.backOffHost(host, retryAfter)
			lastErr, transient = fmt.Errorf("rate limited: status %d", resp.StatusCode), false
			continue
		}
		if resp.StatusCode >= 500 && resp.StatusCode <= 599 {
			resp.Body.Close()
			lastErr, transient = fmt.Errorf("transient status: %d", resp.StatusCode), true
			continue
		}
		return resp, nil
	}
	return nil, lastErr
}

func (c *Crawler) processPage(urlStr string, workerID int) error {
	log.Printf("[Worker %d] Processing: %s", workerID, urlStr)

	resp, err := c.getWithRetry(urlStr, map[string]string{
		"User-Agent":      c.config.UserAgent,
		"Accept":          "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
		"Accept-Language": "en-US,en;q=0.5",
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("non-200 status: %d", resp.StatusCode)
	}

	// Check content type
	contentType := resp.Header.Get("Content-Type")
	if !strings.Contains(contentType, "text/html") {
		return fmt.Errorf("not HTML content: %s", contentType)
	}

	// Parse HTML (capped to guard against oversized responses)
	doc, err := parsePage(io.LimitReader(resp.Body, maxHTMLSize))
	if err != nil {
		return err
	}

	// Extract images and links
	baseURL, _ := url.Parse(urlStr)
	images := c.extractImages(doc, baseURL)
	links := c.extractLinks(doc, baseURL)

	// Process images
	for _, img := range images {
		c.statsMu.Lock()
		c.stats.ImagesFound++
		c.statsMu.Unlock()

		if c.isMemeImage(img.URL, img.Alt) && c.markImageSeen(img.URL) {
			c.downloadImage(img, urlStr, workerID)
		}
	}

	// Process links and discover new domains
	c.statsMu.RLock()
	if c.stats.PagesCrawled < c.config.MaxPages {
		for _, link := range links {
			// Check if this is a new domain
			domain := c.extractDomain(link)
			if domain != "" {
				c.domainsMu.RLock()
				isNewDomain := !c.discoveredDomains[domain]
				c.domainsMu.RUnlock()

				if isNewDomain {
					// New domain discovered!
					c.domainsMu.Lock()
					c.discoveredDomains[domain] = true
					c.domainsMu.Unlock()

					log.Printf("[Worker %d] Discovered new domain: %s (from: %s)", workerID, domain, link)

					// Add the root URL of the new domain to the queue (only if it
					// is in scope; with domain scoping on, off-scope domains are
					// skipped entirely).
					parsedLink, err := url.Parse(link)
					if err == nil {
						rootURL := fmt.Sprintf("%s://%s/", parsedLink.Scheme, parsedLink.Host)
						if c.isInScope(rootURL) && c.enqueue(rootURL) {
							log.Printf("[Worker %d] Added root URL of new domain to queue: %s", workerID, rootURL)
						}
					}
				}
			}

			// Add the link itself to the queue if it is in scope.
			if c.isInScope(link) {
				c.enqueue(link)
			}
		}
	}
	c.statsMu.RUnlock()

	return nil
}

// imageRef is an image found on a page, with the alt text that describes it.
type imageRef struct {
	URL string
	Alt string
}

// extractImages extracts image URLs, with their alt text, from HTML
func (c *Crawler) extractImages(doc *html.Node, baseURL *url.URL) []imageRef {
	var images []imageRef
	var f func(*html.Node)

	f = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "img" {
			alt := ""
			for _, attr := range n.Attr {
				if attr.Key == "alt" {
					alt = strings.TrimSpace(attr.Val)
				}
			}
			for _, attr := range n.Attr {
				if attr.Key == "src" || attr.Key == "data-src" {
					imgURL := c.resolveURL(attr.Val, baseURL)
					if imgURL != "" {
						images = append(images, imageRef{URL: imgURL, Alt: alt})
					}
				}
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			f(child)
		}
	}

	f(doc)
	return images
}

// extractLinks extracts link URLs from HTML
func (c *Crawler) extractLinks(doc *html.Node, baseURL *url.URL) []string {
	var links []string
	visited := make(map[string]bool)
	var f func(*html.Node)

	f = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" {
			for _, attr := range n.Attr {
				if attr.Key == "href" {
					linkURL := c.resolveURL(attr.Val, baseURL)
					if linkURL != "" && !visited[linkURL] {
						// Only add HTTP/HTTPS links
						if strings.HasPrefix(linkURL, "http://") || strings.HasPrefix(linkURL, "https://") {
							links = append(links, linkURL)
							visited[linkURL] = true
						}
					}
				}
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			f(child)
		}
	}

	f(doc)
	return links
}

// resolveURL resolves a relative URL against a base URL
func (c *Crawler) resolveURL(urlStr string, baseURL *url.URL) string {
	if urlStr == "" {
		return ""
	}

	parsed, err := url.Parse(urlStr)
	if err != nil {
		return ""
	}

	// Resolve relative URLs
	resolved := baseURL.ResolveReference(parsed)

	// Only return HTTP/HTTPS URLs
	if resolved.Scheme != "http" && resolved.Scheme != "https" {
		return ""
	}

	return resolved.String()
}

// isNonContentAsset reports whether a lowercased image URL is site furniture
// (placeholders, menu/sprite art, favicons) rather than actual content. The
// markers are intentionally unambiguous so real memes are never excluded.
func isNonContentAsset(lower string) bool {
	// Anything served from an /assets/ path is framework chrome, not content.
	if strings.Contains(lower, "/assets/") {
		return true
	}
	markers := []string{
		"mega-menu", "thumbnail_missing", "sprite", "favicon", "placeholder",
	}
	for _, m := range markers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

// isMemeImage checks if an image URL looks like it might be a meme
// This is a simple heuristic - can be improved with ML or better filtering
func (c *Crawler) isMemeImage(imgURL, alt string) bool {
	lower := strings.ToLower(imgURL)

	// Check file extension
	extensions := []string{".jpg", ".jpeg", ".png", ".gif", ".webp"}
	hasImageExt := false
	for _, ext := range extensions {
		if strings.HasSuffix(lower, ext) {
			hasImageExt = true
			break
		}
	}

	if !hasImageExt {
		return false
	}

	// Reject obvious site chrome before any accept rule. Placeholder art, menu
	// graphics and sprites otherwise sail through on a meme domain or because
	// they happen to contain the "meme" token (e.g. mega-menu-meme-store.png).
	// Kept deliberately narrow so it can't swallow real meme entries, which on
	// the KnowYourMeme CDN live under /entries/icons/ -- note "icon" is NOT a
	// marker here for that reason.
	if isNonContentAsset(lower) {
		return false
	}

	// The collection is AI memes, so an image needs an AI signal in its URL
	// path or its alt text. Being on a meme site is not enough: a sample of a
	// real crawl found ~85% of such images were blank templates or memes about
	// other topics. The host is excluded so the ".ai" TLD can't match.
	text := strings.ToLower(alt)
	if parsed, err := url.Parse(lower); err == nil {
		text += " " + parsed.Path + " " + parsed.RawQuery
	} else {
		text += " " + lower
	}
	tokens := tokenize(text)
	if hasAdultTerm(tokens) {
		return false
	}
	return hasAISignal(tokens)
}

// tokenize splits lowercased text into letter/digit runs.
func tokenize(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// adultTerms reject an image even when it is about AI: the collection is
// meant to be public. Whole-token matching keeps "Sussex" and "analysis" safe.
var adultTerms = map[string]bool{
	"porn": true, "porno": true, "pornography": true, "pornographic": true,
	"nsfw": true, "xxx": true, "hentai": true, "onlyfans": true,
	"nude": true, "nudes": true, "nudity": true, "naked": true, "topless": true,
	"sex": true, "sexy": true, "sexual": true, "erotic": true, "fetish": true,
	"lingerie": true, "bikini": true, "nipple": true, "nipples": true, "boobs": true,
	"undress": true, "undressing": true, "deepnude": true,
}

// hasAdultTerm reports whether any token is an adult-content term.
func hasAdultTerm(tokens []string) bool {
	for _, t := range tokens {
		if adultTerms[t] {
			return true
		}
	}
	return false
}

// aiKeywords match as whole tokens, so "ai" matches "ai-meme.jpg" but not
// "contains.jpg". They are specific to AI on their own; generic words such as
// "meme", "deep" or "machine" are not ("deep frying", "washing machine").
var aiKeywords = map[string]bool{
	"ai": true, "agi": true, "llm": true, "llms": true,
	"chatgpt": true, "gpt": true, "openai": true, "chatbot": true, "chatbots": true,
	"dalle": true, "midjourney": true, "generative": true,
	"robot": true, "robots": true,
}

// aiPhrases match as consecutive tokens; their words are ambiguous alone.
var aiPhrases = [][]string{
	{"artificial", "intelligence"},
	{"machine", "learning"},
	{"deep", "learning"},
	{"neural", "network"},
	{"neural", "networks"},
	{"stable", "diffusion"},
}

// hasAISignal reports whether the tokens contain an AI keyword or phrase.
func hasAISignal(tokens []string) bool {
	for i, token := range tokens {
		if aiKeywords[token] {
			return true
		}
		for _, phrase := range aiPhrases {
			if i+len(phrase) <= len(tokens) && slices.Equal(tokens[i:i+len(phrase)], phrase) {
				return true
			}
		}
	}
	return false
}

// markImageSeen records imgURL as handled and reports whether this is the
// first time it has been seen. The same image URL is commonly referenced from
// many pages (site logos, mega-menu art, "thumbnail missing" placeholders);
// without this gate the crawler refetches identical bytes and writes them as
// _1, _2, ... copies.
func (c *Crawler) markImageSeen(imgURL string) bool {
	c.seenImagesMu.Lock()
	defer c.seenImagesMu.Unlock()
	if c.seenImages[imgURL] {
		return false
	}
	c.seenImages[imgURL] = true
	return true
}

// downloadImage downloads an image and optionally uploads to S3. A locally
// saved image is recorded in the metadata file with its alt text and the page
// it was found on.
func (c *Crawler) downloadImage(img imageRef, pageURL string, workerID int) {
	imgURL := img.URL
	log.Printf("[Worker %d] Downloading image: %s", workerID, imgURL)

	resp, err := c.getWithRetry(imgURL, map[string]string{
		"User-Agent": c.config.UserAgent,
	})
	if err != nil {
		log.Printf("[Worker %d] Error downloading image: %v", workerID, err)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		log.Printf("[Worker %d] Non-200 status for image: %d", workerID, resp.StatusCode)
		return
	}

	// Read image data (capped to guard against oversized responses)
	imgData, err := io.ReadAll(io.LimitReader(resp.Body, maxImageSize))
	if err != nil {
		log.Printf("[Worker %d] Error reading image data: %v", workerID, err)
		return
	}

	// Check if it's actually an image
	contentType := resp.Header.Get("Content-Type")
	if !strings.HasPrefix(contentType, "image/") {
		log.Printf("[Worker %d] Not an image: %s", workerID, contentType)
		return
	}

	c.statsMu.Lock()
	c.stats.ImagesDownloaded++
	c.statsMu.Unlock()

	// Generate a unique filename
	filename := c.generateFilename(imgURL, contentType)

	// Save to local directory if configured
	if c.config.LocalDir != "" {
		filePath := c.getUniqueFilePath(filename)
		err = os.WriteFile(filePath, imgData, 0644)
		if err != nil {
			log.Printf("[Worker %d] Error saving image locally: %v", workerID, err)
		} else {
			log.Printf("[Worker %d] Successfully saved image locally: %s", workerID, filePath)
			c.metaMu.Lock()
			err = appendImageMeta(c.config.LocalDir, ImageMeta{
				File:  filepath.Base(filePath),
				Alt:   img.Alt,
				Page:  pageURL,
				Image: imgURL,
			})
			c.metaMu.Unlock()
			if err != nil {
				log.Printf("[Worker %d] Error recording image metadata: %v", workerID, err)
			}
		}
	}

	// Upload to S3 if configured
	if c.config.S3Client != nil {
		err = c.config.S3Client.UploadImage(filename, imgData, contentType)
		if err != nil {
			log.Printf("[Worker %d] Error uploading to S3: %v", workerID, err)
		} else {
			log.Printf("[Worker %d] Successfully uploaded to S3: %s", workerID, filename)
			c.statsMu.Lock()
			c.stats.ImagesUploaded++
			c.statsMu.Unlock()
		}
	}
}

// generateFilename generates a unique filename for an image
func (c *Crawler) generateFilename(imgURL, contentType string) string {
	parsedURL, err := url.Parse(imgURL)
	if err != nil {
		return fmt.Sprintf("meme_%d", time.Now().UnixNano())
	}

	// Extract filename from URL path
	path := parsedURL.Path
	parts := strings.Split(path, "/")
	filename := parts[len(parts)-1]

	// If no filename in URL, generate one
	if filename == "" || !strings.Contains(filename, ".") {
		ext := ".jpg"
		if strings.Contains(contentType, "png") {
			ext = ".png"
		} else if strings.Contains(contentType, "gif") {
			ext = ".gif"
		} else if strings.Contains(contentType, "webp") {
			ext = ".webp"
		}
		filename = fmt.Sprintf("meme_%d%s", time.Now().UnixNano(), ext)
	}

	// Sanitize filename
	filename = strings.ReplaceAll(filename, " ", "_")
	filename = strings.ReplaceAll(filename, "%20", "_")

	return filename
}

// getUniqueFilePath returns a unique file path, appending a number if the file already exists
func (c *Crawler) getUniqueFilePath(filename string) string {
	basePath := filepath.Join(c.config.LocalDir, filename)

	// If file doesn't exist, return the original path
	if _, err := os.Stat(basePath); os.IsNotExist(err) {
		return basePath
	}

	// File exists, try appending numbers
	ext := filepath.Ext(filename)
	name := strings.TrimSuffix(filename, ext)

	for i := 1; i < 10000; i++ {
		newFilename := fmt.Sprintf("%s_%d%s", name, i, ext)
		newPath := filepath.Join(c.config.LocalDir, newFilename)
		if _, err := os.Stat(newPath); os.IsNotExist(err) {
			return newPath
		}
	}

	// Fallback: use timestamp
	return filepath.Join(c.config.LocalDir, fmt.Sprintf("%s_%d%s", name, time.Now().UnixNano(), ext))
}

// extractDomain extracts the domain from a URL
func (c *Crawler) extractDomain(urlStr string) string {
	parsed, err := url.Parse(urlStr)
	if err != nil {
		return ""
	}

	// Return the host (domain) part
	host := parsed.Host

	// Remove port if present
	if idx := strings.Index(host, ":"); idx != -1 {
		host = host[:idx]
	}

	return host
}

// parsePage parses an HTML page with scripting disabled, so <noscript>
// contents become elements. Lazy-loading pages often keep the only real
// <img src> there, behind a data: placeholder.
func parsePage(r io.Reader) (*html.Node, error) {
	return html.ParseWithOptions(r, html.ParseOptionEnableScripting(false))
}
