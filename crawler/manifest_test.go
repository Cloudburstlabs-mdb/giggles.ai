package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/giggles-ai/crawler/internal/crawler"
)

func TestGenerateManifest(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"ai-fails-1.jpg", "robot.png", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	out := filepath.Join(t.TempDir(), "memes.json")
	now := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

	n, err := GenerateManifest(dir, out, "https://cdn.example.com/memes/", now)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("expected 2 image entries (txt excluded), got %d", n)
	}

	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("manifest is not valid JSON: %v", err)
	}
	if len(m.Memes) != 2 {
		t.Fatalf("expected 2 memes in manifest, got %d", len(m.Memes))
	}
	if !m.GeneratedAt.Equal(now) {
		t.Errorf("generatedAt = %v, want %v", m.GeneratedAt, now)
	}

	byID := map[string]ManifestEntry{}
	for _, e := range m.Memes {
		byID[e.ID] = e
	}

	jpg, ok := byID["ai-fails-1.jpg"]
	if !ok {
		t.Fatal("expected ai-fails-1.jpg in manifest")
	}
	if jpg.URL != "https://cdn.example.com/memes/ai-fails-1.jpg" {
		t.Errorf("url = %q, want base URL joined to filename", jpg.URL)
	}
	if jpg.Title != "Ai Fails 1" {
		t.Errorf("title = %q, want %q", jpg.Title, "Ai Fails 1")
	}
	if _, ok := byID["notes.txt"]; ok {
		t.Error("non-image notes.txt should not be in the manifest")
	}
}

func TestGenerateManifestEmptyBaseURL(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.gif"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "memes.json")

	if _, err := GenerateManifest(dir, out, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(out)
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Memes) != 1 || m.Memes[0].URL != "a.gif" {
		t.Errorf("with empty base URL the bare filename should be used, got %+v", m.Memes)
	}
}

func TestGenerateManifestUsesImageMeta(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"b69yvx.jpg", "robot.png"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	meta := `{"file":"b69yvx.jpg","alt":"Fuck Sam altman | Ram; Greedy computer users; The poor chatgpt data centres | image tagged in fat guy drinking water,ram,chatgpt,ai | made w/ Imgflip meme maker","page":"https://imgflip.com/tag/ai","image":"https://i.imgflip.com/b69yvx.jpg"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, crawler.MetaFile), []byte(meta), 0644); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(t.TempDir(), "memes.json")
	if _, err := GenerateManifest(dir, out, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	byID := readManifest(t, out)

	got := byID["b69yvx.jpg"]
	if want := "Fuck Sam altman | Ram; Greedy computer users; The poor chatgpt data centres"; got.Title != want {
		t.Errorf("title = %q, want the alt text without imgflip's tag and maker boilerplate %q", got.Title, want)
	}
	if got.Source != "https://imgflip.com/tag/ai" {
		t.Errorf("source = %q, want the page the image was found on", got.Source)
	}

	// No metadata: fall back to the filename title and the generic source.
	plain := byID["robot.png"]
	if plain.Title != "Robot" || plain.Source != "crawler" {
		t.Errorf("without metadata got title %q source %q, want %q %q", plain.Title, plain.Source, "Robot", "crawler")
	}
}

func TestTitleFromAlt(t *testing.T) {
	long := strings.Repeat("word ", 50)
	tests := []struct {
		name, alt, want string
	}{
		{"plain alt kept", "ChatGPT writes my essay", "ChatGPT writes my essay"},
		{"only boilerplate", "image tagged in ai | made w/ Imgflip meme maker", ""},
		{"whitespace collapsed", "  AI   art \n is hard ", "AI art is hard"},
		{"long alt truncated", long, strings.TrimSpace(long)[:maxTitleLen-1] + "…"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := titleFromAlt(tt.alt); got != tt.want {
				t.Errorf("titleFromAlt(%q) = %q, want %q", tt.alt, got, tt.want)
			}
		})
	}
}

func readManifest(t *testing.T, path string) map[string]ManifestEntry {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	byID := map[string]ManifestEntry{}
	for _, e := range m.Memes {
		byID[e.ID] = e
	}
	return byID
}
