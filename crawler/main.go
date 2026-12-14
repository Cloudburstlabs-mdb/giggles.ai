package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/giggles-ai/crawler/internal/crawler"
	"github.com/giggles-ai/crawler/internal/s3"
)

func main() {
	// Command line flags
	var (
		workers         = flag.Int("workers", 5, "Number of concurrent workers")
		delay           = flag.Duration("delay", 2*time.Second, "Delay between requests")
		maxPages        = flag.Int("max-pages", 100, "Maximum number of pages to crawl")
		s3Bucket        = flag.String("s3-bucket", "", "S3 bucket name for storing images")
		s3Region        = flag.String("s3-region", "us-east-1", "AWS region for S3 bucket")
		startURLs       = flag.String("start-urls", "", "Comma-separated list of starting URLs to crawl from")
		startURL        = flag.String("start-url", "", "Starting URL to crawl from (deprecated, use -start-urls)")
		userAgent       = flag.String("user-agent", "giggles-ai-crawler/1.0 (+https://giggles.ai)", "User-Agent sent with every request; identifies the crawler to site owners")
		localDir        = flag.String("local-dir", "found-images", "Local directory to save images")
		insecure        = flag.Bool("insecure", false, "Skip TLS certificate verification (use only for testing)")
		sameDomain      = flag.Bool("same-domain", false, "Only crawl links on the same domain(s) as the start URLs")
		maxBackoff      = flag.Duration("max-backoff", 2*time.Minute, "Longest Retry-After wait to honor on a 429; a host asking for longer is skipped for the rest of the crawl")
		samePath        = flag.Bool("same-path", false, "Only follow links at or below a start URL's path, e.g. a tag page's pagination")
		allowedDomains  = flag.String("allowed-domains", "", "Comma-separated allow-list of domains to crawl (empty = any domain)")
		dedupe          = flag.Bool("dedupe", false, "Run deduplication on found-images directory (exits after deduplication)")
		dedupeDir       = flag.String("dedupe-dir", "found-images", "Directory to deduplicate (used with -dedupe)")
		genManifest     = flag.Bool("gen-manifest", false, "Generate a GUI manifest (memes.json) from a directory of images and exit")
		manifestDir     = flag.String("manifest-dir", "found-images", "Directory of images to index (used with -gen-manifest)")
		manifestOut     = flag.String("manifest-out", "memes.json", "Output path for the generated manifest (used with -gen-manifest)")
		manifestBaseURL = flag.String("manifest-base-url", "", "Base URL prepended to each image filename in the manifest (e.g. an S3/CDN prefix)")
	)
	flag.Parse()

	// If dedupe flag is set, run deduplication and exit
	if *dedupe {
		log.Printf("Running deduplication on directory: %s", *dedupeDir)
		if err := RunDeduplication(*dedupeDir); err != nil {
			log.Fatalf("Deduplication failed: %v", err)
		}
		log.Println("Deduplication completed successfully")
		return
	}

	// If gen-manifest flag is set, build the GUI manifest and exit.
	if *genManifest {
		n, err := GenerateManifest(*manifestDir, *manifestOut, *manifestBaseURL, time.Now())
		if err != nil {
			log.Fatalf("Manifest generation failed: %v", err)
		}
		log.Printf("Wrote manifest with %d memes to %s", n, *manifestOut)
		return
	}

	// Parse start URLs
	var startURLsList []string
	if *startURLs != "" {
		// Parse comma-separated URLs
		urls := strings.Split(*startURLs, ",")
		for _, u := range urls {
			u = strings.TrimSpace(u)
			if u != "" {
				startURLsList = append(startURLsList, u)
			}
		}
	} else if *startURL != "" {
		// Support deprecated -start-url flag for backward compatibility
		startURLsList = []string{*startURL}
	}

	// Validate required flags (only if not running deduplication)
	if len(startURLsList) == 0 {
		log.Fatal("Error: -start-urls is required (comma-separated list of URLs), or use -dedupe to run deduplication")
	}

	if *s3Bucket == "" {
		log.Printf("Info: -s3-bucket not specified, images will be saved locally to: %s", *localDir)
	}

	// Initialize S3 client if bucket is provided
	var s3Client *s3.Client
	if *s3Bucket != "" {
		var err error
		s3Client, err = s3.NewClient(*s3Bucket, *s3Region)
		if err != nil {
			log.Fatalf("Error initializing S3 client: %v", err)
		}
		log.Printf("S3 client initialized for bucket: %s (region: %s)", *s3Bucket, *s3Region)
	}

	// Parse the optional domain allow-list.
	var allowedDomainsList []string
	if *allowedDomains != "" {
		for _, d := range strings.Split(*allowedDomains, ",") {
			if d = strings.TrimSpace(d); d != "" {
				allowedDomainsList = append(allowedDomainsList, d)
			}
		}
	}

	// Create crawler configuration
	config := crawler.Config{
		Workers:            *workers,
		Delay:              *delay,
		MaxPages:           *maxPages,
		StartURLs:          startURLsList,
		UserAgent:          *userAgent,
		S3Client:           s3Client,
		LocalDir:           *localDir,
		InsecureSkipVerify: *insecure,
		AllowedDomains:     allowedDomainsList,
		SameDomain:         *sameDomain,
		SamePath:           *samePath,
		MaxBackoff:         *maxBackoff,
	}

	// Create and run crawler
	c, err := crawler.New(config)
	if err != nil {
		log.Fatalf("Error creating crawler: %v", err)
	}

	log.Printf("Starting crawler with %d workers, %v delay, max %d pages",
		*workers, *delay, *maxPages)
	log.Printf("Starting URLs (%d):", len(startURLsList))
	for i, url := range startURLsList {
		log.Printf("  %d. %s", i+1, url)
	}

	// Handle Ctrl-C / SIGTERM for graceful shutdown: workers finish their
	// current page, the queue drains, and stats are still printed below.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		log.Println("Received interrupt signal, shutting down gracefully...")
		c.Stop()
	}()

	// Run the crawler
	stats, err := c.Run()
	if err != nil {
		log.Fatalf("Error running crawler: %v", err)
	}

	// Print statistics
	fmt.Println("\n=== Crawler Statistics ===")
	fmt.Printf("Pages crawled: %d\n", stats.PagesCrawled)
	fmt.Printf("Images found: %d\n", stats.ImagesFound)
	fmt.Printf("Images downloaded: %d\n", stats.ImagesDownloaded)
	fmt.Printf("Images uploaded to S3: %d\n", stats.ImagesUploaded)
	fmt.Printf("Errors: %d\n", stats.Errors)
	fmt.Printf("Duration: %v\n", stats.Duration)
}
