package patches

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	DefaultURL    = "https://github.com/Zalexanninev15/Jetpack-Downgrader/releases/download/2.3.0.1/JPD_WithPatches.zip"
	DefaultSHA256 = "f5203358d1905ae0598da664addc1b75f98cefee61ea5da39599a78f7f7825a6"
	DefaultFile   = "JPD_WithPatches.zip"

	cacheAppDirName   = "gta-sa-multiplatform-downgrader"
	downloadUserAgent = "gta-sa-multiplatform-downgrader"
	downloadChunkSize = 64 * 1024
)

var (
	layoutPrefixes = []string{
		"jpd/files/patches/",
		"files/patches/",
		"patches/",
		"",
	}

	httpClient = &http.Client{}
)

// ProgressFunc receives downloaded and total byte counts during archive transfer.
type ProgressFunc func(downloaded, total int64)

// ResolveOptions configures patch archive discovery, verification, caching, and download behavior.
type ResolveOptions struct {
	Path       string       // Optional local path to JPD_WithPatches.zip or extracted patches directory
	URL        string       // Optional override URL (defaults to DefaultURL)
	SHA256     string       // Optional expected SHA-256 (defaults to DefaultSHA256 when URL == DefaultURL; empty skips check for custom URL)
	CacheDir   string       // Optional cache dir (defaults to os.UserCacheDir()/gta-sa-multiplatform-downgrader)
	NoDownload bool         // Fail instead of downloading when not locally available
	OnProgress ProgressFunc // Optional download progress callback
}

// Provider supplies JojoDiff patch streams and the base game executable.
type Provider interface {
	Source() string
	OpenPatch(relPath string) (io.ReadCloser, error)
	OpenExecutable() (io.ReadCloser, error)
	Close() error
}

// DefaultCachePath returns the cached archive path inside cacheDir or user cache.
func DefaultCachePath(cacheDir string) (string, error) {
	if trimmed := strings.TrimSpace(cacheDir); trimmed != "" {
		return filepath.Join(trimmed, DefaultFile), nil
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("patches: resolve user cache directory: %w", err)
	}
	return filepath.Join(base, cacheAppDirName, DefaultFile), nil
}

// Open resolves a local or cached patch archive, downloading it when permitted.
func Open(ctx context.Context, opts ResolveOptions) (Provider, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	if localPath := strings.TrimSpace(opts.Path); localPath != "" {
		return openLocalPath(localPath, opts.SHA256)
	}

	url := strings.TrimSpace(opts.URL)
	expectedSHA := strings.ToLower(strings.TrimSpace(opts.SHA256))
	if url == "" {
		url = DefaultURL
	}
	if expectedSHA == "" && url == DefaultURL {
		expectedSHA = DefaultSHA256
	}

	cachePath, err := DefaultCachePath(opts.CacheDir)
	if err != nil {
		return nil, err
	}

	if info, statErr := os.Stat(cachePath); statErr == nil {
		if info.IsDir() {
			return nil, fmt.Errorf("patches: cache path %q is a directory, expected archive file", cachePath)
		}
		if expectedSHA != "" {
			if err := verifyFileSHA256(cachePath, expectedSHA); err == nil {
				return openZipProvider(cachePath)
			} else if opts.NoDownload {
				return nil, fmt.Errorf("patches: cached archive %q failed integrity check (%w); replace it or pass --patches", cachePath, err)
			}
			if err := os.Remove(cachePath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("patches: remove corrupted cached archive %q: %w", cachePath, err)
			}
		} else {
			if p, err := openZipProvider(cachePath); err == nil {
				return p, nil
			} else if opts.NoDownload {
				return nil, fmt.Errorf("patches: open cached archive %q: %w", cachePath, err)
			}
			if err := os.Remove(cachePath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("patches: remove unreadable cached archive %q: %w", cachePath, err)
			}
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, fmt.Errorf("patches: stat cached archive %q: %w", cachePath, statErr)
	}

	if opts.NoDownload {
		return nil, fmt.Errorf("patches: %s not found at %q and downloading is disabled; place %s there or pass --patches <path>", DefaultFile, cachePath, DefaultFile)
	}

	if err := downloadArchive(ctx, url, cachePath, expectedSHA, opts.OnProgress); err != nil {
		return nil, err
	}
	return openZipProvider(cachePath)
}

func openLocalPath(localPath, expectedSHA string) (Provider, error) {
	info, err := os.Stat(localPath)
	if err != nil {
		return nil, fmt.Errorf("patches: stat %q: %w", localPath, err)
	}
	if info.IsDir() {
		return openDirProvider(localPath)
	}
	if sha := strings.ToLower(strings.TrimSpace(expectedSHA)); sha != "" {
		if err := verifyFileSHA256(localPath, sha); err != nil {
			return nil, err
		}
	}
	return openZipProvider(localPath)
}

func verifyFileSHA256(filePath, expectedHex string) error {
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("patches: open %q for SHA-256 verification: %w", filePath, err)
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("patches: hash %q: %w", filePath, err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != expectedHex {
		return fmt.Errorf("patches: SHA-256 mismatch for %q: got %s, want %s", filePath, got, expectedHex)
	}
	return nil
}

func downloadArchive(ctx context.Context, url, dstPath, expectedSHA string, onProgress ProgressFunc) error {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return fmt.Errorf("patches: create cache directory: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("patches: build download request: %w", err)
	}
	req.Header.Set("User-Agent", downloadUserAgent)

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("patches: download %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("patches: download %s: unexpected HTTP status %s", url, resp.Status)
	}

	partPath := dstPath + ".part"
	partFile, err := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("patches: create partial download file %q: %w", partPath, err)
	}

	committed := false
	defer func() {
		if !committed {
			_ = partFile.Close()
			_ = os.Remove(partPath)
		}
	}()

	hasher := sha256.New()
	buf := make([]byte, downloadChunkSize)
	var downloaded int64
	total := resp.ContentLength

	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if _, err := partFile.Write(chunk); err != nil {
				return fmt.Errorf("patches: write partial download file: %w", err)
			}
			_, _ = hasher.Write(chunk)
			downloaded += int64(n)
			if onProgress != nil {
				onProgress(downloaded, total)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return fmt.Errorf("patches: read download stream: %w", readErr)
		}
	}

	if err := partFile.Close(); err != nil {
		return fmt.Errorf("patches: close partial download file: %w", err)
	}

	if expectedSHA != "" {
		got := hex.EncodeToString(hasher.Sum(nil))
		if got != expectedSHA {
			return fmt.Errorf("patches: downloaded archive SHA-256 mismatch: got %s, want %s", got, expectedSHA)
		}
	}

	if err := renameReplace(partPath, dstPath); err != nil {
		return fmt.Errorf("patches: finalize cached archive %q: %w", dstPath, err)
	}
	committed = true
	return nil
}

func renameReplace(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	} else {
		// Windows rejects os.Rename when dst already exists, so remove and retry.
		if rmErr := os.Remove(dst); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return err
		}
		return os.Rename(src, dst)
	}
}

type zipProvider struct {
	path  string
	zr    *zip.ReadCloser
	index map[string]*zip.File
}

func openZipProvider(zipPath string) (*zipProvider, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, fmt.Errorf("patches: open zip archive %q: %w", zipPath, err)
	}

	index := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || strings.HasSuffix(f.Name, "/") || strings.HasSuffix(f.Name, "\\") {
			continue
		}
		if key := normalizeEntryName(f.Name); key != "" {
			index[key] = f
		}
	}

	return &zipProvider{
		path:  zipPath,
		zr:    zr,
		index: index,
	}, nil
}

func (p *zipProvider) Source() string {
	return p.path
}

func (p *zipProvider) findEntry(suffix string) (*zip.File, bool) {
	for _, prefix := range layoutPrefixes {
		if f, ok := p.index[prefix+suffix]; ok {
			return f, true
		}
	}
	return nil, false
}

func (p *zipProvider) OpenPatch(relPath string) (io.ReadCloser, error) {
	norm, err := normalizeRelPath(relPath)
	if err != nil {
		return nil, err
	}
	f, ok := p.findEntry(norm + ".jpp")
	if !ok {
		return nil, fmt.Errorf("patches: patch %q not found in %q: %w", relPath, p.path, os.ErrNotExist)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("patches: open patch %q in %q: %w", relPath, p.path, err)
	}
	return rc, nil
}

func (p *zipProvider) OpenExecutable() (io.ReadCloser, error) {
	f, ok := p.findEntry("game.jpp")
	if !ok {
		return nil, fmt.Errorf("patches: game.jpp not found in %q: %w", p.path, os.ErrNotExist)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("patches: open game.jpp in %q: %w", p.path, err)
	}
	return extractExecutable(rc, p.path)
}

func (p *zipProvider) Close() error {
	return p.zr.Close()
}

type dirProvider struct {
	root  string
	index map[string]string
}

func openDirProvider(baseDir string) (*dirProvider, error) {
	root := locatePatchesRoot(baseDir)
	index := make(map[string]string)

	err := filepath.WalkDir(root, func(fullPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, fullPath)
		if err != nil {
			return err
		}
		if key := normalizeEntryName(filepath.ToSlash(rel)); key != "" {
			index[key] = fullPath
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("patches: index directory %q: %w", root, err)
	}

	return &dirProvider{
		root:  root,
		index: index,
	}, nil
}

func locatePatchesRoot(baseDir string) string {
	cleanBase := filepath.Clean(baseDir)
	candidates := [][]string{
		{"JPD", "files", "patches"},
		{"files", "patches"},
		{"patches"},
	}
	for _, parts := range candidates {
		if resolved, ok := findSubdirCaseInsensitive(cleanBase, parts); ok {
			return resolved
		}
	}
	return cleanBase
}

func findSubdirCaseInsensitive(base string, parts []string) (string, bool) {
	cur := base
	for _, part := range parts {
		entries, err := os.ReadDir(cur)
		if err != nil {
			return "", false
		}
		matched := ""
		for _, entry := range entries {
			if !strings.EqualFold(entry.Name(), part) {
				continue
			}
			candidate := filepath.Join(cur, entry.Name())
			if entry.IsDir() {
				matched = candidate
				break
			}
			if info, statErr := os.Stat(candidate); statErr == nil && info.IsDir() {
				matched = candidate
				break
			}
		}
		if matched == "" {
			return "", false
		}
		cur = matched
	}
	return cur, true
}

func (p *dirProvider) Source() string {
	return p.root
}

func (p *dirProvider) OpenPatch(relPath string) (io.ReadCloser, error) {
	norm, err := normalizeRelPath(relPath)
	if err != nil {
		return nil, err
	}
	diskPath, ok := p.index[norm+".jpp"]
	if !ok {
		return nil, fmt.Errorf("patches: patch %q not found in %q: %w", relPath, p.root, os.ErrNotExist)
	}
	f, err := os.Open(diskPath)
	if err != nil {
		return nil, fmt.Errorf("patches: open patch %q: %w", diskPath, err)
	}
	return f, nil
}

func (p *dirProvider) OpenExecutable() (io.ReadCloser, error) {
	diskPath, ok := p.index["game.jpp"]
	if !ok {
		return nil, fmt.Errorf("patches: game.jpp not found in %q: %w", p.root, os.ErrNotExist)
	}
	f, err := os.Open(diskPath)
	if err != nil {
		return nil, fmt.Errorf("patches: open %q: %w", diskPath, err)
	}
	return extractExecutable(f, p.root)
}

func (p *dirProvider) Close() error {
	return nil
}

func extractExecutable(rc io.ReadCloser, sourceDesc string) (io.ReadCloser, error) {
	defer rc.Close()

	data, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("patches: read game.jpp from %q: %w", sourceDesc, err)
	}
	if len(data) >= 2 && data[0] == 'M' && data[1] == 'Z' {
		return io.NopCloser(bytes.NewReader(data)), nil
	}

	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("patches: open nested executable archive from %q: %w", sourceDesc, err)
	}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || strings.HasSuffix(f.Name, "/") || strings.HasSuffix(f.Name, "\\") {
			continue
		}
		inner, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("patches: open %q inside nested executable archive: %w", f.Name, err)
		}
		return inner, nil
	}
	return nil, fmt.Errorf("patches: nested executable archive in %q contains no files", sourceDesc)
}

func normalizeEntryName(name string) string {
	s := strings.ReplaceAll(name, "\\", "/")
	s = strings.TrimLeft(s, "/")
	cleaned := path.Clean(s)
	if cleaned == "." || cleaned == "" {
		return ""
	}
	return strings.ToLower(cleaned)
}

func normalizeRelPath(relPath string) (string, error) {
	s := strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/")
	s = strings.TrimLeft(s, "/")
	if s == "" {
		return "", errors.New("patches: empty patch path")
	}
	cleaned := path.Clean(s)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("patches: invalid patch path %q", relPath)
	}
	return strings.ToLower(cleaned), nil
}
