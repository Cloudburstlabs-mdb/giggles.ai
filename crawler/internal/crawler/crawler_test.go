package crawler

import (
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestIsMemeImage(t *testing.T) {
	c := &Crawler{}

	// Real alt text from imgflip's /tag/ai page: the caption, then the tags,
	// then site boilerplate that contains "meme" on every image.
	const imgflipAIAlt = "Fuck Sam altman | Ram; Greedy computer users; The poor chatgpt data centres | image tagged in fat guy drinking water,ram,chatgpt,computer,ai,water | made w/ Imgflip meme maker"

	tests := []struct {
		name string
		url  string
		alt  string
		want bool
	}{
		{"keyword in filename", "https://example.com/ai-meme.jpg", "", true},
		{"chatgpt keyword", "https://example.com/chatgpt-fail.png", "", true},
		{"non-image extension", "https://example.com/logo.svg", "", false},
		{"image but no keyword", "https://example.com/photo.jpg", "", false},
		// Regression: the old substring match treated "ai" inside "contains" as
		// a hit. Token matching must not.
		{"substring false positive", "https://example.com/contains.jpg", "", false},
		// Regression: ".ai" TLD must not match every image on the host.
		{"ai tld in host only", "https://giggles.ai/photo.jpg", "", false},
		{"ai tld but keyword in path", "https://giggles.ai/robot-meme.jpg", "", true},
		// Site chrome must be rejected even though it sits on a meme domain or
		// trips the "meme" keyword. These are the placeholders/menu art that
		// flooded the output in a real crawl.
		{"thumbnail placeholder on meme domain", "https://knowyourmeme.com/assets/thumbnail_missing.png", "", false},
		{"mega-menu art with meme keyword", "https://a.kym-cdn.com/assets/mega-menu-meme-store.png", "", false},
		{"sprite asset", "https://imgur.com/assets/sprite.png", "AI sprite", false},
		// Regression: real meme entries live under /entries/icons/ on the CDN and
		// must still pass via the keyword path -- do not over-exclude on "icon".
		{"real meme entry under entries/icons", "https://i.kym-cdn.com/entries/icons/newsfeed/000/049/912/ai_overview.jpg", "", true},

		// Alt text carries the signal when the filename is an opaque ID.
		{"opaque filename, ai tags in alt", "https://i.imgflip.com/b69yvx.jpg", imgflipAIAlt, true},
		{"opaque filename, off-topic alt", "https://i.imgflip.com/b7z8i0.jpg", "TOM BRADY DRESSED LIKE HE | image tagged in nfl,football | made w/ Imgflip meme maker", false},
		{"blank template alt", "https://i.imgflip.com/30b1gx.jpg", "Drake Hotline Bling Meme Template", false},
		// Being on a known meme site no longer qualifies an image by itself: the
		// collection is AI memes, not memes in general.
		{"known meme site, no AI signal", "https://imgur.com/photo.png", "", false},
		{"kym entry, not about AI", "https://i.kym-cdn.com/photos/images/newsfeed/002/900/111/dubai-chocolate-bar-meme.jpg", "Dubai chocolate", false},
		// "meme" alone is not an AI signal.
		{"meme keyword alone", "https://example.com/67-meme-header.jpg", "", false},
		// Ambiguous words count only inside an AI phrase.
		{"deep without learning", "https://i.imgflip.com/b7zw88.jpg", "Asians full-on deep frying animals", false},
		{"deep learning phrase", "https://example.com/x.jpg", "when deep learning finally converges", true},
		{"machine alone", "https://example.com/washing-machine.jpg", "", false},
		{"alt match is case-insensitive", "https://example.com/x.jpg", "POV: ChatGPT wrote your essay", true},

		// Adult content is rejected even when it is about AI. These alts come
		// from a real crawl of knowyourmeme.com/memes/subcultures/midjourney.
		{"adult: porn", "https://i.kym-cdn.com/photos/images/x/002/1.jpg", "AI Porn generation example and tweet.", false},
		{"adult: nudes", "https://i.kym-cdn.com/photos/images/x/002/2.jpg", "Reverse AI Art Filter Nudes on TikTok.", false},
		{"adult: bikini", "https://www.boredpanda.com/x.jpg", "Fashion model in a red bikini on grass, showcasing AI art fail", false},
		{"adult: nsfw in path", "https://example.com/nsfw/ai-meme.jpg", "", false},
		{"adult: undress app", "https://example.com/x.jpg", "AI undress apps are everywhere", false},
		// Whole-token matching: place names and words that merely contain a
		// blocked term are not adult content.
		{"not adult: Sussex", "https://example.com/x.jpg", "AI forecasts the weather in Sussex", true},
		{"not adult: analysis", "https://example.com/x.jpg", "ChatGPT analysis of my essay", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := c.isMemeImage(tt.url, tt.alt); got != tt.want {
				t.Errorf("isMemeImage(%q, %q) = %v, want %v", tt.url, tt.alt, got, tt.want)
			}
		})
	}
}

func TestResolveURL(t *testing.T) {
	c := &Crawler{}
	base, _ := url.Parse("https://example.com/dir/page.html")

	tests := []struct {
		name string
		in   string
		want string
	}{
		{"relative path", "../img.jpg", "https://example.com/img.jpg"},
		{"absolute path", "/a/b.png", "https://example.com/a/b.png"},
		{"non-http scheme", "mailto:x@y.com", ""},
		{"javascript scheme", "javascript:alert(1)", ""},
		{"empty input", "", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := c.resolveURL(tt.in, base); got != tt.want {
				t.Errorf("resolveURL(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestGenerateFilename(t *testing.T) {
	c := &Crawler{}

	t.Run("extracts filename from path", func(t *testing.T) {
		got := c.generateFilename("https://example.com/path/funny.jpg", "image/jpeg")
		if got != "funny.jpg" {
			t.Errorf("got %q, want funny.jpg", got)
		}
	})

	t.Run("sanitizes encoded spaces", func(t *testing.T) {
		got := c.generateFilename("https://example.com/my%20meme.jpg", "image/jpeg")
		if got != "my_meme.jpg" {
			t.Errorf("got %q, want my_meme.jpg", got)
		}
	})

	t.Run("timestamped fallback maps content type to extension", func(t *testing.T) {
		cases := map[string]string{
			"image/png":  ".png",
			"image/gif":  ".gif",
			"image/webp": ".webp",
			"image/jpeg": ".jpg",
		}
		for ct, ext := range cases {
			got := c.generateFilename("https://example.com/", ct)
			if !strings.HasPrefix(got, "meme_") || !strings.HasSuffix(got, ext) {
				t.Errorf("contentType %q: got %q, want meme_*%s", ct, got, ext)
			}
		}
	})
}

func TestGetUniqueFilePath(t *testing.T) {
	dir := t.TempDir()
	c := &Crawler{config: Config{LocalDir: dir}}

	// File doesn't exist yet -> original path.
	want := filepath.Join(dir, "a.jpg")
	if got := c.getUniqueFilePath("a.jpg"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	// Create it, then expect _1, then _2.
	if err := os.WriteFile(want, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	want1 := filepath.Join(dir, "a_1.jpg")
	if got := c.getUniqueFilePath("a.jpg"); got != want1 {
		t.Fatalf("got %q, want %q", got, want1)
	}

	if err := os.WriteFile(want1, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	want2 := filepath.Join(dir, "a_2.jpg")
	if got := c.getUniqueFilePath("a.jpg"); got != want2 {
		t.Fatalf("got %q, want %q", got, want2)
	}
}

func TestIsAllowedDomain(t *testing.T) {
	// No allow-list -> everything is in scope.
	open := &Crawler{allowedDomains: map[string]bool{}}
	if !open.isAllowedDomain("https://anything.com/x.jpg") {
		t.Error("expected all domains allowed when allow-list is empty")
	}

	// With an allow-list, only listed hosts are in scope (port is ignored).
	scoped := &Crawler{allowedDomains: map[string]bool{"example.com": true}}
	if !scoped.isAllowedDomain("https://example.com/x.jpg") {
		t.Error("expected example.com to be allowed")
	}
	if !scoped.isAllowedDomain("https://example.com:8080/x.jpg") {
		t.Error("expected example.com with port to be allowed")
	}
	if scoped.isAllowedDomain("https://other.com/x.jpg") {
		t.Error("expected other.com to be rejected")
	}
}

func TestNewSameDomainBuildsAllowList(t *testing.T) {
	c, err := New(Config{
		StartURLs:  []string{"https://example.com/start"},
		SameDomain: true,
		MaxPages:   1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !c.isAllowedDomain("https://example.com/a.jpg") {
		t.Error("expected start-URL domain to be allowed under -same-domain")
	}
	if c.isAllowedDomain("https://evil.com/a.jpg") {
		t.Error("expected a different domain to be rejected under -same-domain")
	}
}

func TestExtractDomain(t *testing.T) {
	c := &Crawler{}

	tests := []struct {
		in   string
		want string
	}{
		{"https://example.com/path", "example.com"},
		{"https://example.com:8080/path", "example.com"},
		{"http://sub.example.com", "sub.example.com"},
		{"://not a url", ""},
	}

	for _, tt := range tests {
		if got := c.extractDomain(tt.in); got != tt.want {
			t.Errorf("extractDomain(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestExtractImagesKeepsAltText(t *testing.T) {
	c := &Crawler{}
	base, _ := url.Parse("https://example.com/tag/ai")
	doc, err := html.Parse(strings.NewReader(
		`<img src="/a.jpg" alt="ChatGPT fail | image tagged in ai"><img data-src="/b.png">`))
	if err != nil {
		t.Fatal(err)
	}

	got := c.extractImages(doc, base)
	want := []imageRef{
		{URL: "https://example.com/a.jpg", Alt: "ChatGPT fail | image tagged in ai"},
		{URL: "https://example.com/b.png", Alt: ""},
	}
	if !slices.Equal(got, want) {
		t.Errorf("extractImages = %+v, want %+v", got, want)
	}
}

// Lazy-loading WordPress pages put a placeholder in src and the real image in
// a <noscript> fallback. The page parser must expose that fallback as elements.
func TestParsePageExposesNoscriptImages(t *testing.T) {
	c := &Crawler{}
	base, _ := url.Parse("https://example.com/blog/ai-memes")
	doc, err := parsePage(strings.NewReader(
		`<img src="data:image/svg+xml,x" alt="ChatGPT memes">` +
			`<noscript><img src="/up/ChatGPT-1.png" alt="ChatGPT memes"></noscript>`))
	if err != nil {
		t.Fatal(err)
	}

	got := c.extractImages(doc, base)
	want := imageRef{URL: "https://example.com/up/ChatGPT-1.png", Alt: "ChatGPT memes"}
	if !slices.Contains(got, want) {
		t.Errorf("extractImages = %+v, want it to contain %+v", got, want)
	}
}

func TestSamePathScopesLinksToStartPaths(t *testing.T) {
	c, err := New(Config{
		StartURLs: []string{"https://imgflip.com/tag/ai", "https://example.com/"},
		SamePath:  true,
	})
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		link string
		want bool
	}{
		{"https://imgflip.com/tag/ai", true},
		{"https://imgflip.com/tag/ai?page=2", true},  // pagination
		{"https://imgflip.com/tag/ai/top", true},     // below the start path
		{"https://imgflip.com/tag/aiart", false},     // shares a prefix, different path
		{"https://imgflip.com/memetemplates", false}, // where the blank templates came from
		{"https://imgflip.com/", false},
		{"https://other.com/tag/ai", false},    // same path, different host
		{"https://example.com/anything", true}, // a root start path allows the whole host
	}
	for _, tt := range tests {
		if got := c.isInScope(tt.link); got != tt.want {
			t.Errorf("isInScope(%q) = %v, want %v", tt.link, got, tt.want)
		}
	}
}

func TestScopeWithoutSamePathIsUnrestricted(t *testing.T) {
	c, err := New(Config{StartURLs: []string{"https://imgflip.com/tag/ai"}})
	if err != nil {
		t.Fatal(err)
	}
	if !c.isInScope("https://other.com/anything") {
		t.Error("with no scoping flags, every link should be in scope")
	}
}
