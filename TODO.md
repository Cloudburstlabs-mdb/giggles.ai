# TODO

Work tracker. Add new items under **Open**. Cite files, and lines when a fix is localized. When an item is finished, check it off and move it to **Done** with one line on what changed and which test covers it.

## Open

### Before a public launch (`docs/WORKER-HOSTING.md` §7.7)

- [ ] Write and publish a takedown process for scraped memes, and link to it from the GUI.
- [ ] Move the `giggles.ai` zone to Cloudflare and give the GUI its own public Worker. Staging stays behind the portal.

### Crawl quality

- [ ] Detect near-duplicates. Deduplication compares exact bytes, so the same picture at two sizes survives (for example `chatgpt.jpg` / `chatgpt_1.jpg`). Add a perceptual hash (dHash) beside the SHA256.
- [ ] Find working Know Your Meme start URLs. `/memes/subcultures/artificial-intelligence` returns 404. Its `/memes/subcultures/chatgpt` page works.
- [ ] Clean `crawler/found-images/`. It still holds the 156 images from before the alt-text filter (about 85% off-topic). The filtered crawl is in `found-images/v2/`.
- [ ] Optionally, have a vision model check images that have no alt text. Only worth it if alt-less sources are added, because the imgflip and Know Your Meme samples all had alt text.

- [ ] Publish a crawler info page at the URL in the User-Agent (`giggles-ai-crawler/1.0 (+https://giggles.ai)`). It should say what the crawler collects, how to block it (`User-agent: giggles-ai-crawler` in robots.txt), and how to request removal. giggles.ai doesn't resolve yet, so for now site owners who follow the link find nothing.
- [ ] Catch adult images that have innocent alt text. The blocklist only reads alt text and URLs, so AI art showing nude-looking figures under alt like "surreal and distorted human figures" still gets in (at least one remains in `found-images/v5`: "AI-generated art with surreal and distorted human figures"). A vision-model check would catch these.
- [ ] Recall gap: pages that are entirely AI memes but whose alt text doesn't say so (programmerhumor.io/ai-memes/: 3 of 27 pass). Consider trusting content images on an explicitly AI-themed start page, or checking with a vision model.

### Staging

- [x] Stop the GUI from probing `memes.local.json` on staging. `scripts/publish-staging.sh` sets `<meta name="giggles-manifest">` (inline script is blocked by the portal's CSP), so the page makes one manifest fetch (§7.4).
- [x] Work with the portal's sign-in: Portal / Sign out links, "session ended → sign in again" on a 401, "not allowed" on a 403, and a lapsed-session check when an image fails. Covered by the `manifestCandidates`, `portalConfig` and `authFailure` tests.
- [ ] Verify that after Google sign-in the browser returns to `/giggles/`. This is portal code in cloudburstlabs `auth.tsx`; it needs a manual sign-in.
- [ ] Verify that the portal's conditional `onlyIf` / 304 handling works against real R2, not only local R2.

### Docs

- [ ] Bring `README.md` up to date:
  - The roadmap lists "Image deduplication" as in progress, but it is done (`-dedupe`).
  - The project tree omits `worker/`, `scripts/`, `manifest_test.go` and `memes.local.json`.
  - The clone URL is a `your-username` placeholder.

### Testing

- [ ] Add DOM-level tests for `gui/app.js`: manifest fallback order, loading and error states, card construction. Only `memeLogic.js` is tested today.
- [ ] `crawler/internal/s3` has no tests.

## Done

### Crawl quality

- [x] Block adult content (`adultTerms` in `crawler/internal/crawler/crawler.go`). Know Your Meme's Midjourney page brought in AI-porn and "nudes" images, and imgflip tags some memes `nsfw`. An adult term in the alt text or path now rejects the image, using whole-token matching so "Sussex" and "analysis" pass. The 4 matching images already on disk were deleted. Covered by the `adult:` / `not adult:` cases in `TestIsMemeImage`.

- [x] Back off on HTTP 429 (`crawler/internal/crawler/backoff.go`). imgflip rate-limited 10 of 42 page fetches, then blocked the crawler for 27 minutes (`Retry-After: 1619`) while it kept requesting pages. Now a 429, or a 503 with `Retry-After`, pauses every request to that host for the time asked (30s if no header). A pause longer than `-max-backoff` (default 2m) skips the host for the rest of the crawl without contacting it again. Covered by `TestParseRetryAfter`, `TestGetWithRetryWaitsForRetryAfter`, `TestGetWithRetrySkipsHostWhenWaitExceedsMaxBackoff`, `TestGetWithRetryAssumesDefaultWaitWithoutRetryAfter` and `TestStopInterruptsBackoff`.
- [x] Stop re-requesting a missing robots.txt before every page (`fetchRobotsTxt`). A 4xx was never cached, so a host without robots.txt got an extra request per page. It is now cached as allow-all. The fetch also goes through `getWithRetry`, so it honors host backoff. Covered by `TestMissingRobotsTxtIsFetchedOncePerHost` and `TestRobotsTxtFetchRespectsHostBackoff`.

- [x] Filter by AI signal in the alt text, not by meme domain (`crawler/internal/crawler/crawler.go`, `isMemeImage`). A hand review of 156 crawled images found about 16% were about AI: the domain rule accepted blank imgflip templates and memes on other topics, and "meme"/"deep" matched everything. Now an image needs an AI keyword or phrase in its URL path or alt text. The same crawl gave 102 of 102 on-topic. Covered by `TestIsMemeImage` and `TestExtractImagesKeepsAltText`.
- [x] Add `-same-path` to keep the crawl on the start pages and their pagination (`isInScope`). Covered by `TestSamePathScopesLinksToStartPaths`.
- [x] Record per-meme source attribution. The crawler writes `.memes-meta.jsonl` (alt text, page, image URL). The manifest uses the alt text as the title and the page as the source, and the GUI shows the source as a link (`sourceLink` in `memeLogic.js`). `publish-staging.sh` carries the metadata into the staging manifest. Covered by `TestCrawlerRecordsImageMetadata`, `TestGenerateManifestUsesImageMeta`, `TestTitleFromAlt` and the `sourceLink` tests.

### Security

- [x] Enable TLS verification by default in crawler HTTP client (`crawler/internal/crawler/crawler.go:91-92`). Add an opt-in `--insecure` CLI flag for testing instead of hardcoding `InsecureSkipVerify: true`.
- [x] Cap response body reads with `io.LimitReader` to prevent memory exhaustion from oversized responses (`crawler/internal/crawler/crawler.go`). Caps added: 50MB images (`downloadImage`), 10MB HTML (`processPage`), 1MB `fetchRobotsTxt`.
- [x] Escape `meme.url` in `createMemeCard` (`gui/app.js`). Card is now built imperatively via `document.createElement` with `.src`/`.textContent`, so no field can break out of the attribute context.
- [x] Remove `LoadCredentialsFromFile` (`crawler/internal/s3/client.go`). It was dead code (never called) that called `os.Setenv` for arbitrary keys; the SDK default credential chain already reads `~/.aws/credentials`.

### Bugs / Correctness

- [x] Fix TOCTOU race condition on visited-URL check (`crawler/internal/crawler/crawler.go`). Check and set now happen in a single `Lock` critical section.
- [x] Fix misleading S3 credential chain (`crawler/internal/s3/client.go`). Now uses `session.NewSessionWithOptions` with `SharedConfigEnable` and the SDK default credential chain.
- [x] Fix `isMemeImage` over-broad matching (`crawler/internal/crawler/crawler.go`). Keyword matching is now token-based against the URL path (not raw substrings), so `ai` no longer matches `contains.jpg`; duplicate `deep`/`learning` keywords removed; host excluded so the `.ai` TLD doesn't match every image.
- [x] Fix sort dropping the active search filter (`gui/app.js`). The search term is now stored in `this.searchTerm`; changing the sort order re-applies it instead of resetting to all memes.
- [x] Fix robots.txt rules being silently ignored (`crawler/internal/crawler/crawler.go`). `canCrawl` passed the full URL to `group.Test()`, which expects a request path, so `Disallow:` prefixes never matched. Now passes `parsedURL.Path` (+ query). Caught by `TestCanCrawl`.
- [x] Fix `.gitignore` excluding source (`crawler/.gitignore`). The unanchored `crawler` pattern matched the `internal/crawler/` directory, so `crawler.go` had never been committed. Anchored to `/crawler` (binary only).
- [x] Retry transient HTTP failures (`crawler/internal/crawler/crawler.go`). Page and image fetches gave up on the first network error or 5xx, so sporadic 502/503/522 (seen from memegenerator.net) dropped otherwise-valid pages. Added `getWithRetry` (initial try + one 500ms-backed-off retry, retrying on network errors and 5xx), used by both `processPage` and `downloadImage`; the backoff selects on `done` so graceful stop still preempts it. Covered by `TestCrawlerRetriesTransientErrors`.
- [x] Stop `isMemeImage` from accepting site chrome (`crawler/internal/crawler/crawler.go`). Placeholder/menu/sprite art passed either because it sat on a known meme domain (`knowyourmeme.com/assets/thumbnail_missing.png`) or tripped the `meme` keyword (`a.kym-cdn.com/assets/mega-menu-meme-store.png`). Added an early `isNonContentAsset` reject (`/assets/` paths + `mega-menu`/`thumbnail_missing`/`sprite`/`favicon`/`placeholder` markers), kept deliberately narrow so real meme entries under `/entries/icons/` still pass. Covered by new cases in `TestIsMemeImage`.
- [x] Fix the crawler refetching the same image URL on every page (`crawler/internal/crawler/crawler.go`). The visited set tracked pages, not images, so an image linked from N pages (logos, mega-menu art, "thumbnail missing" placeholders) was downloaded N times and written as `_1`, `_2`, … copies. Added a `seenImages` set with an atomic check-and-mark (`markImageSeen`) gating `downloadImage`. Covered by `TestCrawlerDownloadsEachImageOnce` under `-race`.
- [x] Fix dedupe self-destruct on re-run (`crawler/dedupe.go`). When `.hashdb.json` already recorded a file, a second `-dedupe` pass compared the file's current modtime against its own stored modtime; equal modtimes made `FileModTime.Before()` false and the file was removed as a "duplicate" of itself, so re-running dedupe deleted everything previously recorded (real data loss). Now a DB record matching the same filename is treated as a no-op. Covered by `TestProcessFilesIsIdempotent`.
- [x] Fix send-on-closed-channel panic (`crawler/internal/crawler/crawler.go`). The coordinator could `close(c.queue)` while a worker was executing `select { case c.queue <- link: default: }` in `processPage` — a closed channel panics instead of taking the `default`. Sends now go through `enqueue`, which shares `queueMu` with `closeQueue` so a close can never race an in-flight send. Covered by `TestStopIsGraceful` under `-race`.

### Feature Gaps

- [x] Add domain scoping to the crawler. Added `-same-domain` (restrict to the start URLs' domains) and `-allowed-domains` (explicit comma-separated allow-list); discovered links are filtered via `isAllowedDomain` before enqueue. Empty list preserves the old "follow anywhere" behavior. Covered by `TestIsAllowedDomain` / `TestNewSameDomainBuildsAllowList`.
- [x] Handle OS signals (`SIGINT`/`SIGTERM`) for graceful shutdown so workers can drain and stats are printed on interrupt. `main.go` installs a handler that calls `Crawler.Stop()`, which closes a `done` channel; workers and the coordinator select on it and exit cleanly, then `Run` returns and stats print as normal.
- [x] Connect the GUI to real data. The GUI now fetches a `memes.json` manifest (default `./memes.json`, override via `window.GIGGLES_MANIFEST_URL`) instead of hardcoded mock data, with loading/error states. The crawler generates the manifest via `-gen-manifest` (`crawler/manifest.go`), optionally with an S3/CDN base URL. Pure data logic extracted to `gui/memeLogic.js`.

### Testing

#### Crawler unit tests (`crawler/internal/crawler/`)

- [x] `isMemeImage`: returns true for keyword matches (`https://example.com/ai-meme.jpg`), meme domain matches (`https://imgur.com/photo.png`), and false for non-image extensions (`logo.svg`), URLs with no keywords (`https://example.com/photo.jpg`)
- [x] `isMemeImage` (regression test for the tightened matching): `https://example.com/contains.jpg` returns **false** (no bare-substring `ai` match), `https://example.com/ai-meme.jpg` returns true (token match), and an image on a `.ai` host with no keyword in the path returns false
- [x] `resolveURL`: resolves relative paths against a base URL, returns empty string for non-HTTP schemes (`mailto:`, `javascript:`), handles empty input
- [x] `generateFilename`: extracts filename from URL path, generates a timestamped fallback when URL has no filename, maps content-type to correct extension (png, gif, webp), sanitizes spaces and `%20`
- [x] `getUniqueFilePath`: returns original path when file doesn't exist, appends `_1`, `_2` etc. when file already exists
- [x] `extractDomain`: strips port numbers, returns empty string for unparseable URLs
- [x] `canCrawl`: respects a robots.txt that disallows the path, allows crawling when robots.txt returns 404, allows crawling when robots.txt has no matching rules (`integration_test.go`)

#### Deduplication unit tests (`crawler/`)

- [x] `CalculateHash`: two identical files produce the same SHA256 hash, two different files produce different hashes
- [x] `ProcessFiles`: removes the newer duplicate when two files have the same content, keeps all files when no duplicates exist, writes a valid `.hashdb.json` after processing
- [x] `LoadDatabase` / `SaveDatabase`: round-trips records through JSON correctly, `LoadDatabase` returns no error when the file doesn't exist yet

#### Crawler integration test

- [x] Stand up an `httptest.Server` serving a small HTML page with `<img>` and `<a>` tags, run the crawler against it with `InsecureSkipVerify: false`, and verify `Stats` fields (pages crawled, images found/downloaded) are correct (`integration_test.go`)

#### GUI tests (`gui/`)

- [x] `escapeHtml`: escapes `<`, `>`, `&`, `"`, and `'` characters (`gui/memeLogic.test.js`)
- [x] `filterMemes` / `sortMemes`: newest/oldest ordering, search filters by title and source, empty search returns all memes, sort doesn't mutate input (`gui/memeLogic.test.js`)
- [x] `getPaginationInfo` / `paginate`: prev disabled on page 1, next disabled on last page, correct "Page X of Y" text, correct page slices (`gui/memeLogic.test.js`)
- Note: tests run via Node's built-in runner (`cd gui && npm test`); logic was extracted from `app.js` into `gui/memeLogic.js` to be DOM-free and testable.
