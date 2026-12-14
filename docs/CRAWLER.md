# Giggles.ai Web Crawler

A polite web crawler written in Go that searches the internet for funny AI memes, downloads images, and stores them in an S3 bucket.

## Features

- ✅ **Polite Crawling**: Respects robots.txt rules
- ✅ **Rate Limiting**: Configurable delays between requests
- ✅ **Concurrent Processing**: Multiple worker goroutines for efficient crawling
- ✅ **Image Detection**: Identifies meme images (PNG, JPG, GIF, WebP)
- ✅ **S3 Integration**: Uploads images to AWS S3
- ✅ **Secure Credentials**: Uses environment variables or AWS credentials file

## Prerequisites

- Go 1.21 or later
- AWS account with S3 bucket (optional, but recommended)
- AWS credentials configured

## Installation

```bash
cd crawler
go mod download
go build -o crawler .
```

## Configuration

### AWS Credentials

The crawler uses AWS SDK's default credential chain, which checks in this order:

1. **Environment Variables** (recommended for local development):
   ```bash
   export AWS_ACCESS_KEY_ID=your_access_key
   export AWS_SECRET_ACCESS_KEY=your_secret_key
   export AWS_REGION=us-east-1
   ```

2. **AWS Credentials File** (`~/.aws/credentials`):
   ```ini
   [default]
   aws_access_key_id = your_access_key
   aws_secret_access_key = your_secret_key
   ```

3. **IAM Role** (if running on EC2)

### Security Best Practices

⚠️ **Never commit credentials to Git!**

- Use environment variables for local development
- Use IAM roles for EC2/ECS deployments
- Use AWS Secrets Manager or Parameter Store for production
- Add `.env` and credential files to `.gitignore` (already done)

## Usage

### Basic Usage

```bash
./crawler \
  -start-urls "https://www.reddit.com/r/artificial,https://www.reddit.com/r/aifails,https://www.boredpanda.com/ai-fails/,https://www.cameo.com/chuffsters,https://www.unspeakable.com/,https://www.facebook.com/AliAreacts,https://cheezburger.com/38652165/28-hilarious-ai-fails-that-prove-were-safe-from-robot-overlords-for-now,https://www.quora.com/What-are-some-of-the-funniest-Artifical-Intelligence-AI-failures,https://www.facebook.com/groups/cursedaiwtf/posts/1716491672292642/" \
  -s3-bucket "my-memes-bucket" \
  -s3-region "us-east-1" \
  -workers 5 \
  -delay 2s \
  -max-pages 100
```

### Command Line Options

- `-start-urls`: Comma-separated list of starting URLs to crawl from (required)
- `-start-url`: Single starting URL (deprecated, use -start-urls instead)
- `-s3-bucket`: S3 bucket name for storing images (optional)
- `-s3-region`: AWS region for S3 bucket (default: us-east-1)
- `-workers`: Number of concurrent workers (default: 5)
- `-delay`: Delay between requests (default: 2s)
- `-max-pages`: Maximum number of pages to crawl (default: 100)
- `-user-agent`: User agent string (default: `giggles-ai-crawler/1.0 (+https://giggles.ai)`)
- `-same-domain`: Only follow links on the same domain(s) as the start URLs (default: off — follows links anywhere)
- `-same-path`: Only follow links at or below a start URL's path, e.g. a tag page's pagination (`/tag/ai?page=2`) but not `/tag/aiart` or the rest of the site (default: off)
- `-max-backoff`: Longest wait to honor when a site answers HTTP 429 with `Retry-After` (default: 2m). The crawler pauses every request to that host for the time asked. A host that asks for longer is skipped for the rest of the crawl and isn't contacted again (default: 2m)
- `-allowed-domains`: Comma-separated allow-list of domains to crawl, e.g. `reddit.com,imgur.com` (empty = any domain)
- `-insecure`: Skip TLS certificate verification — testing only (default: off)
- `-dedupe`: Deduplicate a directory of images and exit (see `-dedupe-dir`)
- `-gen-manifest`: Generate a GUI `memes.json` manifest from a directory and exit. Use with `-manifest-dir` (source images), `-manifest-out` (output path), and `-manifest-base-url` (URL prefix for each image, e.g. an S3/CDN base)

### Examples

**Crawl multiple sources for AI memes:**
```bash
./crawler -start-urls "https://www.reddit.com/r/artificial,https://www.reddit.com/r/aifails,https://www.boredpanda.com/ai-fails/,https://www.cameo.com/chuffsters,https://www.unspeakable.com/,https://www.facebook.com/AliAreacts,https://cheezburger.com/38652165/28-hilarious-ai-fails-that-prove-were-safe-from-robot-overlords-for-now,https://www.quora.com/What-are-some-of-the-funniest-Artifical-Intelligence-AI-failures,https://www.facebook.com/groups/cursedaiwtf/posts/1716491672292642/" \
  -s3-bucket "giggles-memes" \
  -workers 3 \
  -delay 3s \
  -max-pages 50
```

**Crawl without S3 (just download locally):**
```bash
./crawler -start-urls "https://www.boredpanda.com/ai-fails/,https://www.reddit.com/r/aifails" \
  -workers 5 \
  -max-pages 20
```

**Stay on the starting domains (don't wander the whole web):**
```bash
./crawler -start-urls "https://www.boredpanda.com/ai-fails/" \
  -same-domain \
  -max-pages 50
```

**Crawl only AI tag pages and their pagination (most precise):**
```bash
./crawler -start-urls "https://imgflip.com/tag/ai,https://imgflip.com/tag/chatgpt" \
  -same-domain -same-path \
  -workers 2 -delay 2s \
  -max-pages 40
```
imgflip answers HTTP 429 when crawled too fast or too often (three crawls in an hour earned a 27-minute `Retry-After`). The crawler honors it; keep crawls slow and spaced out.

## How It Works

1. **Robots.txt Check**: Before crawling any URL, the crawler fetches and parses robots.txt to ensure it's allowed
2. **HTML Parsing**: Extracts image URLs and links from HTML pages
3. **Image Filtering**: Keeps an image only if it has an image file extension (.jpg, .jpeg, .png, .gif, .webp), isn't site chrome (`/assets/`, sprites, placeholders), and has an AI keyword or phrase in its URL path **or its alt text** (`ai`, `chatgpt`, `llm`, "machine learning", ...). Ambiguous words ("deep", "machine", "meme") don't count alone, and being on a known meme site no longer qualifies an image by itself. Images whose alt text or path contains an adult-content term (porn, nude, nsfw, bikini, …) are rejected even when they are about AI.
4. **Download**: Downloads images and validates they're actually images. Each image saved locally is recorded in `.memes-meta.jsonl` in the image directory, with its alt text, the page it was found on and its original URL. `-gen-manifest` uses that record for each meme's title and source.
5. **S3 Upload**: Uploads images to S3 bucket under `memes/` prefix

## Output

The crawler prints statistics at the end:

```
=== Crawler Statistics ===
Pages crawled: 100
Images found: 342
Images downloaded: 89
Images uploaded to S3: 89
Errors: 3
Duration: 2m15s
```

## Development

### Project Structure

```
crawler/
├── main.go                 # Entry point
├── go.mod                  # Go module definition
├── internal/
│   ├── crawler/
│   │   └── crawler.go      # Main crawler logic
│   └── s3/
│       └── client.go       # S3 client wrapper
└── README.md              # This file
```

### Adding Features

- **Better Meme Detection**: Improve `isMemeImage()` function with ML or better heuristics
- **Database Storage**: Store metadata about crawled images
- **Deduplication**: Check if images already exist before downloading
- **Image Processing**: Resize, optimize, or add watermarks

## Troubleshooting

### S3 Upload Errors

- Verify AWS credentials are set correctly
- Check S3 bucket permissions (needs `s3:PutObject` permission)
- Ensure bucket exists in the specified region

### Rate Limiting

If you're getting blocked:
- Increase `-delay` value
- Reduce `-workers` count
- Check robots.txt for crawl-delay directives

### Memory Issues

For large crawls:
- Reduce `-max-pages`
- Process images in smaller batches
- Consider streaming large images instead of loading into memory

## License

See main project LICENSE file.


