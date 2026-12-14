package crawler

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// defaultRetryAfter is assumed when a 429 comes without a usable
	// Retry-After header.
	defaultRetryAfter = 30 * time.Second
	// defaultMaxBackoff caps how long the crawler waits on a rate-limited host
	// when Config.MaxBackoff is unset.
	defaultMaxBackoff = 2 * time.Minute
)

// errHostBackedOff means a host asked the crawler to wait longer than
// MaxBackoff, so it is left alone for the rest of that wait.
var errHostBackedOff = errors.New("host asked us to back off")

// parseRetryAfter reads a Retry-After header, which is either a number of
// seconds or an HTTP date. A date in the past means "now" (0). ok is false
// when the header is missing or unusable.
func parseRetryAfter(header string, now time.Time) (time.Duration, bool) {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(header); err == nil {
		if secs < 0 {
			return 0, false
		}
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(header); err == nil {
		if d := t.Sub(now); d > 0 {
			return d, true
		}
		return 0, true
	}
	return 0, false
}

func (c *Crawler) maxBackoff() time.Duration {
	if c.config.MaxBackoff > 0 {
		return c.config.MaxBackoff
	}
	return defaultMaxBackoff
}

// backOffHost records that host asked for no requests for d. Every worker
// checks this before contacting the host, so one 429 pauses the whole crawl's
// traffic to it, not just the request that received it.
func (c *Crawler) backOffHost(host string, d time.Duration) {
	until := time.Now().Add(d)
	c.backoffMu.Lock()
	defer c.backoffMu.Unlock()
	if c.backoffUntil == nil {
		c.backoffUntil = make(map[string]time.Time)
	}
	if until.After(c.backoffUntil[host]) {
		c.backoffUntil[host] = until
		if d > c.maxBackoff() {
			log.Printf("%s asked us to wait %v (more than -max-backoff %v); skipping it for the rest of the crawl", host, d.Round(time.Second), c.maxBackoff())
		} else {
			log.Printf("%s asked us to wait %v; pausing requests to it", host, d.Round(time.Second))
		}
	}
}

// waitForHost blocks until host may be contacted again. If the remaining wait
// is longer than MaxBackoff it returns errHostBackedOff at once instead of
// sending anything; it also returns early if the crawler is stopped.
func (c *Crawler) waitForHost(host string) error {
	c.backoffMu.Lock()
	until := c.backoffUntil[host]
	c.backoffMu.Unlock()

	wait := time.Until(until)
	if wait <= 0 {
		return nil
	}
	if wait > c.maxBackoff() {
		return fmt.Errorf("%w: %s for another %v", errHostBackedOff, host, wait.Round(time.Second))
	}
	select {
	case <-time.After(wait):
		return nil
	case <-c.done:
		return fmt.Errorf("stopped while waiting on %s", host)
	}
}

// requestHost returns the host part of urlStr, or "" if it can't be parsed.
func requestHost(urlStr string) string {
	u, err := url.Parse(urlStr)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}
