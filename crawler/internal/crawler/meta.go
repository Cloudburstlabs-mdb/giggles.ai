package crawler

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// MetaFile is the JSON Lines file, kept in the local image directory, that
// records where each downloaded image came from. The manifest generator reads
// it to give memes a real title (the image's alt text) and source (the page
// it was found on); filenames alone are often opaque IDs like b69yvx.jpg.
const MetaFile = ".memes-meta.jsonl"

// ImageMeta describes one saved image.
type ImageMeta struct {
	File  string `json:"file"`  // filename in the image directory
	Alt   string `json:"alt"`   // alt text of the <img>, may be empty
	Page  string `json:"page"`  // page the image was found on
	Image string `json:"image"` // original image URL
}

// appendImageMeta adds one record to dir's metadata file. Callers serialize
// writes with Crawler.metaMu.
func appendImageMeta(dir string, m ImageMeta) error {
	line, err := json.Marshal(m)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, MetaFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// LoadImageMeta reads dir's metadata file, keyed by filename. A missing file
// yields an empty map. A later record for the same file wins, and lines that
// fail to parse (such as one cut short by an interrupted crawl) are skipped.
func LoadImageMeta(dir string) (map[string]ImageMeta, error) {
	meta := map[string]ImageMeta{}
	f, err := os.Open(filepath.Join(dir, MetaFile))
	if errors.Is(err, fs.ErrNotExist) {
		return meta, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 1<<20)
	for scanner.Scan() {
		var m ImageMeta
		if json.Unmarshal(scanner.Bytes(), &m) == nil && m.File != "" {
			meta[m.File] = m
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading %s: %w", MetaFile, err)
	}
	return meta, nil
}
