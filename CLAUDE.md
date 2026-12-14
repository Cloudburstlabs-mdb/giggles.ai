# CLAUDE.md

giggles.ai collects and browses AI memes. Three independent pieces:

- `crawler/`: a Go crawler that finds, downloads, dedupes and indexes meme images
- `gui/`: a static vanilla-JS search UI that reads a JSON manifest
- `worker/`: a redirect-only Cloudflare Worker for staging

The root `index.html` + `style.css` is a separate landing page. Staging is served by a different repo (the cloudburstlabs portal); see [Staging](#staging).

## Commands

```bash
# Crawler (run from crawler/)
go build -o crawler .
./crawler -start-urls "a.com,b.com" -local-dir found-images -max-pages 100   # local only
./crawler -start-urls "a.com" -s3-bucket NAME -workers 5 -delay 2s           # with S3 upload
./crawler -dedupe -dedupe-dir found-images                                   # dedupe, then exit

# Crawl + regenerate the GUI manifest in one step (run from repo root, forwards crawler flags)
scripts/crawl.sh -start-urls "https://example.com" -max-pages 50

# Regenerate the manifest only (run from crawler/)
go run . -gen-manifest -manifest-dir found-images \
  -manifest-out ../gui/memes.local.json -manifest-base-url /crawler/found-images

# GUI: no build step. Serve from the repo root, then open http://localhost:8000/gui/
python3 -m http.server 8000
```

Crawler flags worth knowing:

- TLS verification is on by default. Use `-insecure` only in tests.
- `-start-urls` replaces the deprecated `-start-url`.
- By default the crawler follows links to **any** domain. Constrain it with `-same-domain` or `-allowed-domains "a.com,b.com"`.
- `-same-path` also keeps it at or below each start URL's path, e.g. an AI tag page plus its pagination. Combine it with `-same-domain` for precise crawls.

## Testing

```bash
cd crawler && go test -race ./...                         # Go; always use -race (concurrent worker pool)
cd crawler && go test -run TestCanCrawl ./internal/crawler/   # one test
cd gui && npm test                                        # JS, Node's built-in runner, no deps
```

Where tests live:

- `crawler/internal/crawler/crawler_test.go`: unit tests for the pure helpers
- `crawler/internal/crawler/integration_test.go`: `httptest`-based crawls and the robots.txt tests
- `crawler/dedupe_test.go` and `crawler/manifest_test.go`
- `gui/memeLogic.test.js`

Keep GUI logic DOM-free in `memeLogic.js` so it stays testable.

## Architecture

### Crawler (`crawler/`)

- `main.go` handles CLI flags and runs one of three modes: crawl, `-dedupe` or `-gen-manifest`.
- `internal/crawler/crawler.go` holds a worker pool: a `coordinator()` goroutine feeds a channel queue that N `worker()` goroutines consume.
  - Visited pages and seen images are each a set whose check-and-mark is atomic.
  - robots.txt is cached per domain (`canCrawl` / `fetchRobotsTxt`).
  - `getWithRetry` retries a network error or 5xx once. A 429, or a 503 with `Retry-After`, pauses the whole host for the time the server asks (`backoff.go`). If that is longer than `-max-backoff`, the host is skipped for the rest of the crawl without sending more requests.
  - Response bodies are capped with `io.LimitReader`.
- `isMemeImage(url, alt)` decides what gets downloaded, so it is the main precision knob. The `isNonContentAsset` check runs first and rejects site chrome (`/assets/`, sprites, placeholders). After that, an image needs an AI keyword or phrase (`aiKeywords` / `aiPhrases`) in its URL path (never the host) or its alt text. Being on a meme site doesn't qualify an image. Any `adultTerms` token (porn, nude, nsfw, bikini…) rejects it even when it is about AI, because the collection is meant to be public. Add regression cases to `TestIsMemeImage` when tuning it.
- `meta.go`: every image saved locally is appended to `<local-dir>/.memes-meta.jsonl` with its alt text, page URL and image URL.
- `dedupe.go` deletes duplicates by SHA256, tracked in `.hashdb.json`.
- `manifest.go` writes the GUI manifest from a directory of images. Titles come from the alt text (`titleFromAlt` strips imgflip's tag and "made w/" boilerplate), and sources from the page URL. Files without a metadata record fall back to the filename and `"crawler"`.
- `internal/s3/` uploads through the AWS SDK's default credential chain: env vars `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_REGION` and optionally `AWS_SESSION_TOKEN`, or `~/.aws/credentials`. The template is `credentials.example`.

### GUI (`gui/`)

- `app.js` defines the `MemeSearchApp` ES module, which wires the DOM and fetches the manifest.
- `memeLogic.js` holds the pure filter/sort/paginate/escape helpers.
- Cards are built with `createElement` and `.textContent`/`.src`, never `innerHTML`. Keep it that way, because manifest fields are crawled, untrusted data.
- The manifest is loaded in this order:
  1. `window.GIGGLES_MANIFEST_URL`, an explicit override with no fallback
  2. `<meta name="giggles-manifest">`, set on staging, with no fallback
  3. `memes.local.json`, generated and gitignored, with URLs tied to the serving layout
  4. `memes.json`, committed sample data with `placehold.co` images, so a fresh checkout renders

### Staging

Staging lives in the cloudburstlabs portal at `https://web.cloudburstlabs.workers.dev/giggles/`, behind Google sign-in and an allowlist. Design notes are in `docs/WORKER-HOSTING.md` §7.

- `scripts/publish-staging.sh` uploads to the `giggles-staging` R2 bucket: images first, then a manifest built for `/giggles/img`, then the GUI. Use `--local` to seed `wrangler dev` instead.
  - Only images the portal will serve are indexed: a safe filename plus jpg/png/gif/webp.
  - The script runs wrangler from the cloudburstlabs checkout. That defaults to `../cloudburstlabs`; override it with `PORTAL_DIR`.
  - Publishing never needs a portal deploy.
- **The GUI uses the portal's sign-in; it has no auth of its own.** The portal's CSP forbids inline script, so `publish-staging.sh` replaces the `<!-- giggles:hosting-meta -->` marker in `gui/index.html` with `<meta>` tags: `giggles-manifest` (one fetch, no local probe), `giggles-auth-base` (`/auth`) and `giggles-home` (`/portal`). With those present, `app.js` shows Portal / Sign out links, treats a 401/403 manifest as "session ended" / "not allowed" with a sign-in or sign-out link, and on an image failure sends one `HEAD` for the manifest to tell a lapsed session from a missing image. Locally there are no tags and none of this appears. Keep the marker: the script refuses to publish without it.
- `worker/` exists only to send a 302 from `giggles.cloudburstlabs.workers.dev` to the portal route. **Never serve content from it**, because anything it served would sit outside the sign-in wall. Deploy: `cd worker && ../../cloudburstlabs/node_modules/.bin/wrangler deploy`.

## Gotchas

- **Never send to `c.queue` directly.** Use `enqueue()`. It shares `queueMu` with `closeQueue()`, because sending on a closed channel panics even inside a `select` that has a `default`.
- Shutdown works through `Stop()`, which closes `done`. Workers, the coordinator and the retry backoff all select on `done`. `main.go` wires `Stop()` to `SIGINT`/`SIGTERM`. New blocking code must also select on `done`.
- Don't put generic words ("meme", "deep", "machine") back into `aiKeywords`, and don't re-add a "known meme domain" accept rule. A sample review found only about 1 in 6 images from those rules was about AI.
- Every request must go through `getWithRetry` so host backoff applies. Don't call `c.client` directly for page or image fetches.
- Crawling and indexing are separate steps. Running only the crawler leaves the GUI stale, so prefer `scripts/crawl.sh`.
- `-manifest-base-url` must match where the images are served:
  - `/crawler/found-images` when serving the repo root locally
  - `/giggles/img` on staging
- **Never commit `gui/memes.local.json`.**
- Any logo for the site must include the mascot cat in `brand/mascot-cat.jpg`; see `brand/README.md`.
- `crawler/.gitignore` must ignore `/crawler`, anchored. An unanchored `crawler` pattern silently drops `internal/crawler/` from git. That happened once.
- Rerunning `-dedupe` must stay idempotent. A DB record with the same filename is a no-op; see `TestProcessFilesIsIdempotent`.

## References

- `TODO.md`: the work tracker. Check its **Open** section before starting, and record new tasks there, not in this file.
- `docs/`: setup, architecture, crawler, GUI, development, contributing, roadmap, changelog and `WORKER-HOSTING.md`.
