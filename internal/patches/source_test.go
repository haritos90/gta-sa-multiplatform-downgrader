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
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "127.0.0.1:80" }

type pipeListener struct {
	ch     chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{
		ch:     make(chan net.Conn),
		closed: make(chan struct{}),
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr {
	return pipeAddr{}
}

func (l *pipeListener) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	clientConn, serverConn := net.Pipe()
	select {
	case l.ch <- serverConn:
		return clientConn, nil
	case <-l.closed:
		_ = clientConn.Close()
		_ = serverConn.Close()
		return nil, net.ErrClosed
	case <-ctx.Done():
		_ = clientConn.Close()
		_ = serverConn.Close()
		return nil, ctx.Err()
	}
}

// newTestServer starts an in-memory httptest.Server without binding host TCP sockets.
func newTestServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	ln := newPipeListener()
	srv := &httptest.Server{
		Listener: ln,
		Config:   &http.Server{Handler: handler},
	}
	srv.Start()

	prevClient := httpClient
	transport := &http.Transport{DialContext: ln.DialContext}
	httpClient = &http.Client{Transport: transport}

	t.Cleanup(func() {
		transport.CloseIdleConnections()
		httpClient = prevClient
		srv.Close()
	})
	return srv
}

func buildZipBytes(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create zip entry %q: %v", name, err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatalf("write zip entry %q: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip writer: %v", err)
	}
	return buf.Bytes()
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func readAllAndClose(t *testing.T, rc io.ReadCloser) []byte {
	t.Helper()
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read stream: %v", err)
	}
	return data
}

func TestDefaultCachePath(t *testing.T) {
	customDir := filepath.Join(t.TempDir(), "custom")
	got, err := DefaultCachePath(customDir)
	if err != nil {
		t.Fatalf("DefaultCachePath(custom) failed: %v", err)
	}
	want := filepath.Join(customDir, DefaultFile)
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	gotDefault, err := DefaultCachePath("")
	if err != nil {
		t.Fatalf("DefaultCachePath(\"\") failed: %v", err)
	}
	wantSuffix := filepath.Join("gta-sa-multiplatform-downgrader", DefaultFile)
	if !strings.HasSuffix(gotDefault, wantSuffix) {
		t.Fatalf("default cache path %q does not end with %q", gotDefault, wantSuffix)
	}
}

func TestDownloadVerifyAndCacheReuse(t *testing.T) {
	exePayload := append([]byte("MZ"), bytes.Repeat([]byte("EXE"), 4096)...)
	nestedGameZip := buildZipBytes(t, map[string][]byte{
		"game.jpp": exePayload,
	})
	patchPayload := []byte("fake-jojodiff-patch-bytes")

	archiveBytes := buildZipBytes(t, map[string][]byte{
		"JPD/files/patches/audio/CONFIG/TrakLkup.dat.jpp": patchPayload,
		"JPD/files/patches/game.jpp":                      nestedGameZip,
	})
	archiveSHA := sha256Hex(archiveBytes)

	var hits atomic.Int32
	var seenUA atomic.Value
	srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		seenUA.Store(r.Header.Get("User-Agent"))
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(archiveBytes)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(archiveBytes)
	}))

	cacheDir := t.TempDir()
	var progressCalls int
	var lastDownloaded, lastTotal int64

	p, err := Open(context.Background(), ResolveOptions{
		URL:      srv.URL + "/JPD_WithPatches.zip",
		SHA256:   strings.ToUpper(archiveSHA),
		CacheDir: cacheDir,
		OnProgress: func(downloaded, total int64) {
			if downloaded < lastDownloaded {
				t.Errorf("progress went backwards: %d < %d", downloaded, lastDownloaded)
			}
			lastDownloaded = downloaded
			lastTotal = total
			progressCalls++
		},
	})
	if err != nil {
		t.Fatalf("Open (download) failed: %v", err)
	}
	defer p.Close()

	if hits.Load() != 1 {
		t.Fatalf("expected 1 HTTP request, got %d", hits.Load())
	}
	if ua, _ := seenUA.Load().(string); ua != "gta-sa-multiplatform-downgrader" {
		t.Fatalf("unexpected User-Agent: %q", ua)
	}
	if progressCalls == 0 || lastDownloaded != int64(len(archiveBytes)) || lastTotal != int64(len(archiveBytes)) {
		t.Fatalf("unexpected progress: calls=%d downloaded=%d total=%d want=%d", progressCalls, lastDownloaded, lastTotal, len(archiveBytes))
	}

	cachePath, _ := DefaultCachePath(cacheDir)
	if p.Source() != cachePath {
		t.Fatalf("Source() = %q, want %q", p.Source(), cachePath)
	}
	if _, err := os.Stat(cachePath + ".part"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected .part file to be removed, stat err=%v", err)
	}

	rc, err := p.OpenPatch("audio/config/traklkup.dat")
	if err != nil {
		t.Fatalf("OpenPatch failed: %v", err)
	}
	if got := readAllAndClose(t, rc); !bytes.Equal(got, patchPayload) {
		t.Fatalf("patch payload mismatch: got %q, want %q", got, patchPayload)
	}

	exeRC, err := p.OpenExecutable()
	if err != nil {
		t.Fatalf("OpenExecutable failed: %v", err)
	}
	if got := readAllAndClose(t, exeRC); !bytes.Equal(got, exePayload) {
		t.Fatalf("executable payload mismatch: got %d bytes, want %d bytes", len(got), len(exePayload))
	}

	// Second Open should reuse cached archive without another HTTP call.
	p2, err := Open(context.Background(), ResolveOptions{
		URL:      srv.URL + "/JPD_WithPatches.zip",
		SHA256:   archiveSHA,
		CacheDir: cacheDir,
	})
	if err != nil {
		t.Fatalf("Open (cached) failed: %v", err)
	}
	defer p2.Close()

	if hits.Load() != 1 {
		t.Fatalf("expected cache reuse with 1 total HTTP request, got %d", hits.Load())
	}
}

func TestDownloadSHA256MismatchRejected(t *testing.T) {
	archiveBytes := buildZipBytes(t, map[string][]byte{
		"JPD/files/patches/data/main.scm.jpp": []byte("patch"),
	})
	var hits atomic.Int32
	srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write(archiveBytes)
	}))

	cacheDir := t.TempDir()
	_, err := Open(context.Background(), ResolveOptions{
		URL:      srv.URL,
		SHA256:   strings.Repeat("0", 64),
		CacheDir: cacheDir,
	})
	if err == nil {
		t.Fatal("expected SHA-256 mismatch error")
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 HTTP request, got %d", hits.Load())
	}
	if !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("expected SHA-256 mismatch error message, got: %v", err)
	}

	cachePath, _ := DefaultCachePath(cacheDir)
	if _, statErr := os.Stat(cachePath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("mismatched archive should not exist at %q", cachePath)
	}
	if _, statErr := os.Stat(cachePath + ".part"); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("partial file should be removed after mismatch")
	}
}

func TestCorruptedCacheHandling(t *testing.T) {
	archiveBytes := buildZipBytes(t, map[string][]byte{
		"JPD/files/patches/data/main.scm.jpp": []byte("fresh-patch"),
	})
	archiveSHA := sha256Hex(archiveBytes)

	var hits atomic.Int32
	srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write(archiveBytes)
	}))

	cacheDir := t.TempDir()
	cachePath, err := DefaultCachePath(cacheDir)
	if err != nil {
		t.Fatalf("DefaultCachePath failed: %v", err)
	}
	if err := os.WriteFile(cachePath, []byte("corrupted-zip-data"), 0o644); err != nil {
		t.Fatalf("write corrupted cache: %v", err)
	}

	// NoDownload must fail without contacting the server.
	if _, err := Open(context.Background(), ResolveOptions{
		URL:        srv.URL,
		SHA256:     archiveSHA,
		CacheDir:   cacheDir,
		NoDownload: true,
	}); err == nil {
		t.Fatal("expected error for corrupted cache with NoDownload=true")
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 HTTP hits with NoDownload=true, got %d", hits.Load())
	}

	// With downloading enabled, corrupted cache is replaced cleanly.
	p, err := Open(context.Background(), ResolveOptions{
		URL:      srv.URL,
		SHA256:   archiveSHA,
		CacheDir: cacheDir,
	})
	if err != nil {
		t.Fatalf("Open (re-download) failed: %v", err)
	}
	defer p.Close()

	if hits.Load() != 1 {
		t.Fatalf("expected 1 HTTP hit after removing corrupted cache, got %d", hits.Load())
	}
	rc, err := p.OpenPatch("data/main.scm")
	if err != nil {
		t.Fatalf("OpenPatch failed: %v", err)
	}
	if got := string(readAllAndClose(t, rc)); got != "fresh-patch" {
		t.Fatalf("got %q, want %q", got, "fresh-patch")
	}
}

func TestNoDownloadWhenMissing(t *testing.T) {
	cacheDir := t.TempDir()
	_, err := Open(context.Background(), ResolveOptions{
		CacheDir:   cacheDir,
		NoDownload: true,
	})
	if err == nil {
		t.Fatal("expected error when archive missing and NoDownload=true")
	}
	msg := err.Error()
	if !strings.Contains(msg, DefaultFile) || !strings.Contains(msg, "--patches") {
		t.Fatalf("error message should explain %s location and --patches, got: %s", DefaultFile, msg)
	}
}

func TestDownloadHTTPStatusAndCustomURLSkipSHA(t *testing.T) {
	t.Run("HTTP_404", func(t *testing.T) {
		var hits atomic.Int32
		errSrv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			http.Error(w, "not found", http.StatusNotFound)
		}))

		_, err := Open(context.Background(), ResolveOptions{
			URL:      errSrv.URL,
			CacheDir: t.TempDir(),
		})
		if err == nil {
			t.Fatal("expected error for HTTP 404 response")
		}
		if hits.Load() != 1 {
			t.Fatalf("expected 1 HTTP request, got %d", hits.Load())
		}
		if !strings.Contains(err.Error(), "404") {
			t.Fatalf("expected 404 status in error, got: %v", err)
		}
	})

	t.Run("custom_URL_skips_SHA", func(t *testing.T) {
		archiveBytes := buildZipBytes(t, map[string][]byte{
			"patches/data/test.dat.jpp": []byte("ok"),
		})
		okSrv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(archiveBytes)
		}))

		p, err := Open(context.Background(), ResolveOptions{
			URL:      okSrv.URL,
			CacheDir: t.TempDir(),
		})
		if err != nil {
			t.Fatalf("Open with custom URL and empty SHA256 failed: %v", err)
		}
		defer p.Close()

		rc, err := p.OpenPatch("data/test.dat")
		if err != nil {
			t.Fatalf("OpenPatch failed: %v", err)
		}
		if got := string(readAllAndClose(t, rc)); got != "ok" {
			t.Fatalf("got %q, want %q", got, "ok")
		}
	})

	t.Run("canceled_context", func(t *testing.T) {
		srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		cacheDir := t.TempDir()
		_, err := Open(ctx, ResolveOptions{
			URL:      srv.URL,
			CacheDir: cacheDir,
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got: %v", err)
		}
		cachePath, _ := DefaultCachePath(cacheDir)
		if _, statErr := os.Stat(cachePath + ".part"); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected no .part file after cancellation")
		}
	})
}

func TestZipProviderAllLayoutsAndLocalSHA(t *testing.T) {
	layouts := []struct {
		name   string
		prefix string
	}{
		{name: "jpd_files_patches", prefix: "JPD/files/patches/"},
		{name: "files_patches", prefix: "files/patches/"},
		{name: "patches", prefix: "patches/"},
		{name: "root", prefix: ""},
		{name: "windows_backslashes", prefix: `JPD\files\patches\`},
	}

	rawPE := []byte("MZ\x90\x00RAW_PE_BINARY")
	nestedExe := buildZipBytes(t, map[string][]byte{
		"inner/":         {},
		"inner/game.jpp": []byte("MZ\x90\x00NESTED_PE_BINARY"),
	})

	for i, tc := range layouts {
		t.Run(tc.name, func(t *testing.T) {
			gameContent := nestedExe
			wantExe := []byte("MZ\x90\x00NESTED_PE_BINARY")
			if i == len(layouts)-1 {
				gameContent = rawPE
				wantExe = rawPE
			}

			patchEntry := tc.prefix + "audio/CONFIG/TrakLkup.dat.jpp"
			if strings.Contains(tc.prefix, `\`) {
				patchEntry = tc.prefix + `audio\CONFIG\TrakLkup.dat.jpp`
			}
			archiveBytes := buildZipBytes(t, map[string][]byte{
				patchEntry:             []byte("patch-data-" + tc.name),
				tc.prefix + "game.jpp": gameContent,
			})

			zipPath := filepath.Join(t.TempDir(), tc.name+".zip")
			if err := os.WriteFile(zipPath, archiveBytes, 0o644); err != nil {
				t.Fatalf("write zip: %v", err)
			}

			p, err := Open(context.Background(), ResolveOptions{
				Path:   zipPath,
				SHA256: sha256Hex(archiveBytes),
			})
			if err != nil {
				t.Fatalf("Open(%s) failed: %v", tc.name, err)
			}
			defer p.Close()

			rc, err := p.OpenPatch(`AUDIO\config\traklkup.dat`)
			if err != nil {
				t.Fatalf("OpenPatch failed: %v", err)
			}
			if got := string(readAllAndClose(t, rc)); got != "patch-data-"+tc.name {
				t.Fatalf("got %q, want %q", got, "patch-data-"+tc.name)
			}

			exeRC, err := p.OpenExecutable()
			if err != nil {
				t.Fatalf("OpenExecutable failed: %v", err)
			}
			if got := readAllAndClose(t, exeRC); !bytes.Equal(got, wantExe) {
				t.Fatalf("executable mismatch: got %q, want %q", got, wantExe)
			}

			if _, err := p.OpenPatch("does/not/exist.dat"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected os.ErrNotExist for missing patch, got %v", err)
			}
			if _, err := p.OpenPatch("../escape.dat"); err == nil {
				t.Fatal("expected error for path traversal")
			}

			// Local file with wrong SHA256 must fail.
			if _, err := Open(context.Background(), ResolveOptions{
				Path:   zipPath,
				SHA256: strings.Repeat("a", 64),
			}); err == nil {
				t.Fatal("expected SHA-256 mismatch for local archive")
			}
		})
	}
}

func TestDirectoryProviderLayoutsAndCaseInsensitiveLookup(t *testing.T) {
	nestedExe := buildZipBytes(t, map[string][]byte{
		"game.jpp": []byte("MZ_DIR_NESTED_EXE"),
	})
	rawPE := []byte("MZ_DIR_RAW_EXE")

	cases := []struct {
		name      string
		subDir    string
		gameBytes []byte
		wantExe   []byte
	}{
		{name: "jpd_files_patches", subDir: filepath.Join("JPD", "files", "patches"), gameBytes: nestedExe, wantExe: []byte("MZ_DIR_NESTED_EXE")},
		{name: "files_patches", subDir: filepath.Join("files", "patches"), gameBytes: rawPE, wantExe: rawPE},
		{name: "patches", subDir: "patches", gameBytes: nestedExe, wantExe: []byte("MZ_DIR_NESTED_EXE")},
		{name: "direct_root", subDir: "", gameBytes: rawPE, wantExe: rawPE},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			root := filepath.Join(base, tc.subDir)
			patchFile := filepath.Join(root, "audio", "CONFIG", "TrakLkup.dat.jpp")
			if err := os.MkdirAll(filepath.Dir(patchFile), 0o755); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			if err := os.WriteFile(patchFile, []byte("dir-patch-"+tc.name), 0o644); err != nil {
				t.Fatalf("write patch: %v", err)
			}
			if err := os.WriteFile(filepath.Join(root, "Game.JPP"), tc.gameBytes, 0o644); err != nil {
				t.Fatalf("write game.jpp: %v", err)
			}

			p, err := Open(context.Background(), ResolveOptions{Path: base})
			if err != nil {
				t.Fatalf("Open(dir %s) failed: %v", tc.name, err)
			}
			defer p.Close()

			for _, query := range []string{
				"audio/CONFIG/TrakLkup.dat",
				"audio/config/traklkup.dat",
				"AUDIO/CONFIG/TRAKLKUP.DAT",
				`audio\config\traklkup.dat`,
			} {
				rc, err := p.OpenPatch(query)
				if err != nil {
					t.Fatalf("OpenPatch(%q) failed: %v", query, err)
				}
				if got := string(readAllAndClose(t, rc)); got != "dir-patch-"+tc.name {
					t.Fatalf("OpenPatch(%q) = %q, want %q", query, got, "dir-patch-"+tc.name)
				}
			}

			exeRC, err := p.OpenExecutable()
			if err != nil {
				t.Fatalf("OpenExecutable failed: %v", err)
			}
			if got := readAllAndClose(t, exeRC); !bytes.Equal(got, tc.wantExe) {
				t.Fatalf("executable mismatch: got %q, want %q", got, tc.wantExe)
			}

			if _, err := p.OpenPatch("missing/file.dat"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected os.ErrNotExist, got %v", err)
			}
		})
	}
}

func TestConcurrentOpenPatchAndExecutable(t *testing.T) {
	exePayload := append([]byte("MZ"), bytes.Repeat([]byte("CONCURRENT"), 2048)...)
	nestedGame := buildZipBytes(t, map[string][]byte{"game.jpp": exePayload})

	entries := map[string][]byte{
		"JPD/files/patches/game.jpp": nestedGame,
	}
	const numFiles = 8
	for i := 0; i < numFiles; i++ {
		rel := fmt.Sprintf("data/file_%d.dat", i)
		entries["JPD/files/patches/"+rel+".jpp"] = bytes.Repeat([]byte{byte('A' + i)}, 4096)
	}

	zipPath := filepath.Join(t.TempDir(), "concurrent.zip")
	if err := os.WriteFile(zipPath, buildZipBytes(t, entries), 0o644); err != nil {
		t.Fatalf("write zip: %v", err)
	}

	p, err := Open(context.Background(), ResolveOptions{Path: zipPath})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer p.Close()

	var wg sync.WaitGroup
	errCh := make(chan error, 64)

	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for iter := 0; iter < 5; iter++ {
				idx := (id + iter) % numFiles
				rel := fmt.Sprintf("DATA/FILE_%d.DAT", idx)
				rc, err := p.OpenPatch(rel)
				if err != nil {
					errCh <- fmt.Errorf("goroutine %d OpenPatch(%s): %w", id, rel, err)
					return
				}
				got, readErr := io.ReadAll(rc)
				closeErr := rc.Close()
				if readErr != nil || closeErr != nil {
					errCh <- fmt.Errorf("goroutine %d read/close patch: %v / %v", id, readErr, closeErr)
					return
				}
				want := bytes.Repeat([]byte{byte('A' + idx)}, 4096)
				if !bytes.Equal(got, want) {
					errCh <- fmt.Errorf("goroutine %d patch %d content mismatch", id, idx)
					return
				}

				if iter%2 == 0 {
					exeRC, err := p.OpenExecutable()
					if err != nil {
						errCh <- fmt.Errorf("goroutine %d OpenExecutable: %w", id, err)
						return
					}
					gotExe, readErr := io.ReadAll(exeRC)
					closeErr := exeRC.Close()
					if readErr != nil || closeErr != nil {
						errCh <- fmt.Errorf("goroutine %d read/close exe: %v / %v", id, readErr, closeErr)
						return
					}
					if !bytes.Equal(gotExe, exePayload) {
						errCh <- fmt.Errorf("goroutine %d executable mismatch", id)
						return
					}
				}
			}
		}(g)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}
