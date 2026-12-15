package downgrade

import (
	"bufio"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/haritos90/gta-sa-multiplatform-downgrader/internal/jojodiff"
	"github.com/haritos90/gta-sa-multiplatform-downgrader/internal/patches"
)

const copyBufferSize = 256 * 1024

// Options configures a parallel, non-destructive downgrade operation.
type Options struct {
	SourceDir string
	OutputDir string
	For3DS    bool
	Jobs      int
	Edition   Edition
	Provider  patches.Provider
	Log       io.Writer
	Manifest  *Manifest
}

// Result summarizes counts and timing from a completed downgrade run.
type Result struct {
	Edition      Edition
	PatchedFiles int
	CopiedFiles  int
	SkippedFiles int
	ExeReplaced  bool
	BytesWritten int64
	Duration     time.Duration
}

// FileCheckStatus reports the verification outcome of one manifest file.
type FileCheckStatus int

const (
	StatusOK FileCheckStatus = iota
	StatusMismatch
	StatusMissing
	StatusError
)

// String returns a compact uppercase label for FileCheckStatus.
func (s FileCheckStatus) String() string {
	switch s {
	case StatusOK:
		return "OK"
	case StatusMismatch:
		return "MISMATCH"
	case StatusMissing:
		return "MISSING"
	default:
		return "ERROR"
	}
}

// FileCheck holds per-file verification digests and status.
type FileCheck struct {
	Path       string
	Status     FileCheckStatus
	GotMD5     string
	WantMD5    string
	GotSHA256  string
	WantSHA256 string
	Err        error
}

// VerifyResult aggregates verification checks across a game directory.
type VerifyResult struct {
	Dir      string
	For3DS   bool
	Checks   []FileCheck
	Passed   int
	Failed   int
	Missing  int
	Duration time.Duration
}

// OK reports whether every checked file existed and matched expected digests.
func (r *VerifyResult) OK() bool {
	return r != nil && r.Failed == 0 && r.Missing == 0
}

// ValidateDirs ensures sourceDir exists and outputDir is distinct and outside sourceDir.
func ValidateDirs(sourceDir, outputDir string) error {
	if strings.TrimSpace(sourceDir) == "" {
		return errors.New("source directory must not be empty")
	}
	if strings.TrimSpace(outputDir) == "" {
		return errors.New("output directory must not be empty")
	}

	absSrc, err := filepath.Abs(sourceDir)
	if err != nil {
		return fmt.Errorf("resolve source directory: %w", err)
	}
	srcInfo, err := os.Stat(absSrc)
	if err != nil {
		return fmt.Errorf("stat source directory %q: %w", sourceDir, err)
	}
	if !srcInfo.IsDir() {
		return fmt.Errorf("source path %q is not a directory", sourceDir)
	}

	absOut, err := filepath.Abs(outputDir)
	if err != nil {
		return fmt.Errorf("resolve output directory: %w", err)
	}
	if outInfo, err := os.Stat(absOut); err == nil {
		if !outInfo.IsDir() {
			return fmt.Errorf("output path %q already exists and is not a directory", outputDir)
		}
		if os.SameFile(srcInfo, outInfo) {
			return fmt.Errorf("output directory %q must not be the same as source directory %q", outputDir, sourceDir)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat output directory %q: %w", outputDir, err)
	}

	realSrc, err := filepath.EvalSymlinks(absSrc)
	if err != nil {
		return fmt.Errorf("resolve symlinks for source directory %q: %w", sourceDir, err)
	}
	realOut, err := resolveExistingPrefix(absOut)
	if err != nil {
		return fmt.Errorf("resolve symlinks for output directory %q: %w", outputDir, err)
	}

	if rel, err := filepath.Rel(realSrc, realOut); err == nil {
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
			return fmt.Errorf("output directory %q must not be the same as or inside source directory %q", outputDir, sourceDir)
		}
	}

	// Walk existing ancestors to catch case-insensitive filesystem aliases such as /tmp/Game vs /tmp/game/out.
	for cur := absOut; ; {
		if info, err := os.Stat(cur); err == nil && os.SameFile(srcInfo, info) {
			return fmt.Errorf("output directory %q must not be the same as or inside source directory %q", outputDir, sourceDir)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}

	return nil
}

func resolveExistingPrefix(absPath string) (string, error) {
	cur := filepath.Clean(absPath)
	var tail []string
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return absPath, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// DetectEdition inspects dir and identifies the installed GTA: San Andreas edition.
func DetectEdition(ctx context.Context, dir string) (Edition, error) {
	ed, _, err := detectEdition(ctx, dir, DefaultManifest(), runtime.NumCPU())
	return ed, err
}

// DetectEditionWithJobs identifies the installed edition using jobs workers and returns diagnostic details.
func DetectEditionWithJobs(ctx context.Context, dir string, jobs int) (Edition, string, error) {
	return detectEdition(ctx, dir, DefaultManifest(), jobs)
}

func detectEdition(ctx context.Context, dir string, m *Manifest, jobs int) (Edition, string, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return EditionUnknown, "", fmt.Errorf("stat game directory %q: %w", dir, err)
	}
	if !info.IsDir() {
		return EditionUnknown, "", fmt.Errorf("game path %q is not a directory", dir)
	}

	exeCandidates := []string{"gta-sa.exe", "gta_sa.exe"}
	var unknownExeDetail string
	for _, exeName := range exeCandidates {
		if err := ctx.Err(); err != nil {
			return EditionUnknown, "", err
		}
		exePath, found, err := resolveCaseInsensitive(dir, exeName)
		if err != nil {
			return EditionUnknown, "", err
		}
		if !found {
			continue
		}
		md5Hex, _, err := hashFile(ctx, exePath, false)
		if err != nil {
			return EditionUnknown, "", fmt.Errorf("hash %s: %w", exeName, err)
		}
		if ed, ok := m.ExeEditions[md5Hex]; ok && ed != EditionUnknown {
			return ed, fmt.Sprintf("%s MD5 %s", filepath.Base(exePath), md5Hex), nil
		}
		if unknownExeDetail == "" {
			unknownExeDetail = fmt.Sprintf("unrecognized %s MD5 %s", filepath.Base(exePath), md5Hex)
		}
	}

	if unknownExeDetail != "" {
		return EditionUnknown, unknownExeDetail, nil
	}

	// Fall back to data-only detection when no game executable is present.
	mainSCM, ok := m.MainSCM()
	if !ok {
		return EditionUnknown, "no executable found and manifest has no main.scm entry", nil
	}
	mainPath, found, err := resolveCaseInsensitive(dir, mainSCM.Path)
	if err != nil {
		return EditionUnknown, "", err
	}
	if !found {
		return EditionUnknown, fmt.Sprintf("no executable found and missing %s", mainSCM.Path), nil
	}

	mainMD5, _, err := hashFile(ctx, mainPath, false)
	if err != nil {
		return EditionUnknown, "", fmt.Errorf("hash %s: %w", mainSCM.Path, err)
	}
	if mainSCM.MatchesAnyMD5(mainMD5) {
		return Edition10, fmt.Sprintf("%s matches PC 1.0", mainSCM.Path), nil
	}

	type resolvedPatch struct {
		pf   PatchFile
		path string
		size int64
	}
	var toCheck []resolvedPatch
	for _, pf := range m.PatchFiles {
		if err := ctx.Err(); err != nil {
			return EditionUnknown, "", err
		}
		p, ok, err := resolveCaseInsensitive(dir, pf.Path)
		if err != nil {
			return EditionUnknown, "", err
		}
		if !ok {
			return EditionUnknown, fmt.Sprintf("no executable found and missing %s", pf.Path), nil
		}
		if strings.EqualFold(pf.Path, mainSCM.Path) {
			continue
		}
		fi, err := os.Stat(p)
		if err != nil {
			return EditionUnknown, "", fmt.Errorf("stat %s: %w", pf.Path, err)
		}
		toCheck = append(toCheck, resolvedPatch{pf: pf, path: p, size: fi.Size()})
	}

	// Hash smallest files first so already-1.0 files stop data-only detection quickly.
	sort.Slice(toCheck, func(i, j int) bool {
		return toCheck[i].size < toCheck[j].size
	})

	workers := clampJobs(jobs, len(toCheck))
	checkCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		nextIdx     atomic.Int64
		mu          sync.Mutex
		matchedPath string
		firstErr    error
		wg          sync.WaitGroup
	)

	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if checkCtx.Err() != nil {
					return
				}
				idx := int(nextIdx.Add(1) - 1)
				if idx >= len(toCheck) {
					return
				}
				item := toCheck[idx]
				gotMD5, _, err := hashFile(checkCtx, item.path, false)
				if err != nil {
					if !errors.Is(err, context.Canceled) {
						mu.Lock()
						if firstErr == nil {
							firstErr = fmt.Errorf("hash %s: %w", item.pf.Path, err)
							cancel()
						}
						mu.Unlock()
					}
					return
				}
				if item.pf.MatchesAnyMD5(gotMD5) {
					mu.Lock()
					if matchedPath == "" {
						matchedPath = item.pf.Path
						cancel()
					}
					mu.Unlock()
					return
				}
			}
		}()
	}
	wg.Wait()

	if firstErr != nil {
		return EditionUnknown, "", firstErr
	}
	if err := ctx.Err(); err != nil {
		return EditionUnknown, "", err
	}
	if matchedPath != "" {
		return EditionUnknown, fmt.Sprintf("no executable found and %s already matches PC 1.0", matchedPath), nil
	}

	return EditionDataOnly, fmt.Sprintf("all %d patchable data files present and unpatched", len(m.PatchFiles)), nil
}

// Run performs a parallel, non-destructive downgrade from SourceDir into OutputDir.
func Run(ctx context.Context, opts Options) (*Result, error) {
	start := time.Now()
	if err := ValidateDirs(opts.SourceDir, opts.OutputDir); err != nil {
		return nil, err
	}

	manifest := opts.Manifest
	if manifest == nil {
		manifest = DefaultManifest()
	}
	jobs := opts.Jobs
	if jobs <= 0 {
		jobs = runtime.NumCPU()
	}
	if jobs < 1 {
		jobs = 1
	}

	edition := opts.Edition
	var detail string
	if edition == EditionUnknown {
		var err error
		edition, detail, err = detectEdition(ctx, opts.SourceDir, manifest, jobs)
		if err != nil {
			return nil, err
		}
	}
	if edition == EditionUnknown {
		return nil, fmt.Errorf("unsupported or unrecognized GTA: San Andreas installation in %q (%s)", opts.SourceDir, detail)
	}
	if edition.NeedsProvider(opts.For3DS) && opts.Provider == nil {
		return nil, fmt.Errorf("patch provider is required to downgrade %s", edition)
	}

	type walkedFile struct {
		srcPath string
		rel     string
		size    int64
		mode    os.FileMode
	}

	var (
		walked         []walkedFile
		lowerToIndex   = make(map[string]int)
		skippedFiles   int
		replaceExe     = edition.NeedsExecutable(opts.For3DS)
		canonicalLower = make(map[string]string, len(manifest.PatchFiles))
	)
	for _, pf := range manifest.PatchFiles {
		canonicalLower[strings.ToLower(pf.Path)] = pf.Path
	}

	err := filepath.WalkDir(opts.SourceDir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if p == opts.SourceDir {
			return nil
		}

		relOS, err := filepath.Rel(opts.SourceDir, p)
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(relOS)

		if d.IsDir() {
			if !ShouldDescendDir(rel, opts.For3DS) {
				return filepath.SkipDir
			}
			return nil
		}

		info, err := os.Stat(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				skippedFiles++
				return nil
			}
			return err
		}
		if !info.Mode().IsRegular() {
			skippedFiles++
			return nil
		}

		if !ShouldInclude(rel, opts.For3DS) {
			skippedFiles++
			return nil
		}
		if replaceExe && IsGameExecutable(rel) {
			return nil
		}

		perm := info.Mode().Perm() | 0o200
		if perm == 0o200 {
			perm = 0o644
		}
		entry := walkedFile{
			srcPath: p,
			rel:     rel,
			size:    info.Size(),
			mode:    perm,
		}
		lower := strings.ToLower(rel)
		if existingIdx, exists := lowerToIndex[lower]; exists {
			if want, ok := canonicalLower[lower]; ok && rel == want {
				walked[existingIdx] = entry
			}
			return nil
		}
		lowerToIndex[lower] = len(walked)
		walked = append(walked, entry)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan source directory: %w", err)
	}

	manifestByLower := make(map[string]PatchFile, len(manifest.PatchFiles))
	activePatches := make(map[string]PatchFile, len(manifest.PatchFiles))
	var missingRequired []string

	for _, pf := range manifest.PatchFiles {
		lower := strings.ToLower(pf.Path)
		manifestByLower[lower] = pf
		if edition.NeedsPatchFile(pf) {
			activePatches[lower] = pf
			if _, ok := lowerToIndex[lower]; !ok {
				missingRequired = append(missingRequired, pf.Path)
			}
		} else if edition == Edition10 {
			if _, ok := lowerToIndex[lower]; !ok {
				missingRequired = append(missingRequired, pf.Path)
			}
		}
	}
	if len(missingRequired) > 0 {
		return nil, fmt.Errorf("missing required source files: %s", strings.Join(missingRequired, ", "))
	}

	type workKind uint8
	const (
		workCopy workKind = iota
		workPatch
		workExe
	)
	type workItem struct {
		kind     workKind
		srcPath  string
		dstPath  string
		rel      string
		mode     os.FileMode
		size     int64
		pf       PatchFile
		verify10 bool
	}

	items := make([]workItem, 0, len(walked)+1)
	for _, wf := range walked {
		dstPath := filepath.Join(opts.OutputDir, filepath.FromSlash(wf.rel))
		lower := strings.ToLower(wf.rel)
		if pf, ok := activePatches[lower]; ok {
			items = append(items, workItem{
				kind:    workPatch,
				srcPath: wf.srcPath,
				dstPath: dstPath,
				rel:     wf.rel,
				size:    wf.size,
				pf:      pf,
			})
			continue
		}
		item := workItem{
			kind:    workCopy,
			srcPath: wf.srcPath,
			dstPath: dstPath,
			rel:     wf.rel,
			mode:    wf.mode,
			size:    wf.size,
		}
		if edition == Edition10 {
			if pf, ok := manifestByLower[lower]; ok {
				item.pf = pf
				item.verify10 = true
			}
		}
		items = append(items, item)
	}

	if replaceExe {
		items = append(items, workItem{
			kind:    workExe,
			dstPath: filepath.Join(opts.OutputDir, "gta_sa.exe"),
			rel:     "gta_sa.exe",
			size:    15 * 1024 * 1024,
		})
	}

	if err := os.MkdirAll(opts.OutputDir, 0o755); err != nil {
		return nil, fmt.Errorf("create output directory %q: %w", opts.OutputDir, err)
	}
	createdDirs := map[string]struct{}{filepath.Clean(opts.OutputDir): {}}
	for _, item := range items {
		dir := filepath.Clean(filepath.Dir(item.dstPath))
		if _, ok := createdDirs[dir]; ok {
			continue
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create output subdirectory %q: %w", dir, err)
		}
		createdDirs[dir] = struct{}{}
	}

	// Schedule largest files first so long patches start immediately and minimize tail latency.
	sort.Slice(items, func(i, j int) bool {
		if items[i].size != items[j].size {
			return items[i].size > items[j].size
		}
		return items[i].rel < items[j].rel
	})

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		nextIdx      atomic.Int64
		patchedCount atomic.Int64
		copiedCount  atomic.Int64
		bytesWritten atomic.Int64
		exeReplaced  atomic.Bool

		openMu   sync.Mutex
		logMu    sync.Mutex
		errMu    sync.Mutex
		firstErr error
		wg       sync.WaitGroup
	)

	logf := func(format string, args ...any) {
		if opts.Log == nil {
			return
		}
		logMu.Lock()
		_, _ = fmt.Fprintf(opts.Log, format, args...)
		logMu.Unlock()
	}

	setErr := func(err error) {
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
			cancel()
		}
		errMu.Unlock()
	}

	workers := clampJobs(jobs, len(items))
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, copyBufferSize)
			for {
				if runCtx.Err() != nil {
					return
				}
				idx := int(nextIdx.Add(1) - 1)
				if idx >= len(items) {
					return
				}
				item := items[idx]

				switch item.kind {
				case workPatch:
					n, err := applyPatchFile(runCtx, item.srcPath, item.dstPath, item.pf, opts.Provider, &openMu)
					if err != nil {
						setErr(err)
						return
					}
					bytesWritten.Add(n)
					patchedCount.Add(1)
					if item.pf.SHA256 != "" {
						logf("  [PATCHED]  %s (MD5 + SHA-256 verified)\n", item.pf.Path)
					} else {
						logf("  [PATCHED]  %s (MD5 verified)\n", item.pf.Path)
					}

				case workExe:
					n, names, err := extractExecutable(runCtx, opts.OutputDir, edition, manifest.TargetExeMD5, opts.Provider, &openMu, buf)
					if err != nil {
						setErr(err)
						return
					}
					bytesWritten.Add(n)
					exeReplaced.Store(true)
					logf("  [EXE]      %s (MD5 verified)\n", strings.Join(names, ", "))

				case workCopy:
					var verifyPF *PatchFile
					if item.verify10 {
						pfCopy := item.pf
						verifyPF = &pfCopy
					}
					n, err := copyFile(runCtx, item.srcPath, item.dstPath, item.mode, verifyPF, buf)
					if err != nil {
						setErr(err)
						return
					}
					bytesWritten.Add(n)
					copiedCount.Add(1)
				}
			}
		}()
	}
	wg.Wait()

	if firstErr != nil {
		return nil, firstErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return &Result{
		Edition:      edition,
		PatchedFiles: int(patchedCount.Load()),
		CopiedFiles:  int(copiedCount.Load()),
		SkippedFiles: skippedFiles,
		ExeReplaced:  exeReplaced.Load(),
		BytesWritten: bytesWritten.Load(),
		Duration:     time.Since(start),
	}, nil
}

func applyPatchFile(
	ctx context.Context,
	srcPath, dstPath string,
	pf PatchFile,
	provider patches.Provider,
	openMu *sync.Mutex,
) (int64, error) {
	srcFile, err := os.Open(srcPath)
	if err != nil {
		return 0, fmt.Errorf("open source %s: %w", pf.Path, err)
	}
	defer srcFile.Close()

	openMu.Lock()
	patchRC, err := provider.OpenPatch(pf.Path)
	openMu.Unlock()
	if err != nil {
		return 0, fmt.Errorf("open patch for %s: %w", pf.Path, err)
	}
	defer patchRC.Close()

	dstFile, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, fmt.Errorf("create output %s: %w", pf.Path, err)
	}

	md5Hash := md5.New()
	var shaHash hash.Hash
	ctxDst := &ctxCountingWriter{ctx: ctx, w: dstFile}

	var target io.Writer
	if pf.SHA256 != "" {
		shaHash = sha256.New()
		target = io.MultiWriter(ctxDst, md5Hash, shaHash)
	} else {
		target = io.MultiWriter(ctxDst, md5Hash)
	}

	applyErr := jojodiff.Apply(srcFile, patchRC, target)
	closeErr := dstFile.Close()
	if applyErr != nil {
		_ = os.Remove(dstPath)
		return 0, fmt.Errorf("apply patch to %s: %w", pf.Path, applyErr)
	}
	if closeErr != nil {
		_ = os.Remove(dstPath)
		return 0, fmt.Errorf("close patched %s: %w", pf.Path, closeErr)
	}

	gotMD5 := hex.EncodeToString(md5Hash.Sum(nil))
	var gotSHA string
	if shaHash != nil {
		gotSHA = hex.EncodeToString(shaHash.Sum(nil))
	}
	if !pf.MatchesPatched(gotMD5, gotSHA) {
		_ = os.Remove(dstPath)
		if !strings.EqualFold(gotMD5, pf.MD5) {
			return 0, fmt.Errorf("patch verification failed for %s: MD5 mismatch (got %s, want %s)", pf.Path, gotMD5, pf.MD5)
		}
		return 0, fmt.Errorf("patch verification failed for %s: SHA-256 mismatch (got %s, want %s)", pf.Path, gotSHA, pf.SHA256)
	}

	return ctxDst.n, nil
}

func extractExecutable(
	ctx context.Context,
	outputDir string,
	edition Edition,
	wantMD5 string,
	provider patches.Provider,
	openMu *sync.Mutex,
	buf []byte,
) (int64, []string, error) {
	openMu.Lock()
	exeRC, err := provider.OpenExecutable()
	openMu.Unlock()
	if err != nil {
		return 0, nil, fmt.Errorf("open PC 1.0 executable from patches: %w", err)
	}
	defer exeRC.Close()

	names := []string{"gta_sa.exe"}
	if edition == EditionSteam {
		names = append(names, "gta-sa.exe")
	}

	files := make([]*os.File, 0, len(names))
	paths := make([]string, 0, len(names))
	writers := make([]io.Writer, 0, len(names)+1)
	bufWriters := make([]*bufio.Writer, 0, len(names))

	cleanup := func() {
		for _, f := range files {
			_ = f.Close()
		}
		for _, p := range paths {
			_ = os.Remove(p)
		}
	}

	for _, name := range names {
		p := filepath.Join(outputDir, name)
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			cleanup()
			return 0, nil, fmt.Errorf("create %s: %w", name, err)
		}
		bw := bufio.NewWriterSize(f, copyBufferSize)
		files = append(files, f)
		paths = append(paths, p)
		bufWriters = append(bufWriters, bw)
		writers = append(writers, &ctxCountingWriter{ctx: ctx, w: bw})
	}

	md5Hash := md5.New()
	writers = append(writers, md5Hash)

	n, copyErr := io.CopyBuffer(io.MultiWriter(writers...), exeRC, buf)
	var flushErr error
	for _, bw := range bufWriters {
		if err := bw.Flush(); err != nil && flushErr == nil {
			flushErr = err
		}
	}
	var closeErr error
	for _, f := range files {
		if err := f.Close(); err != nil && closeErr == nil {
			closeErr = err
		}
	}

	if copyErr != nil {
		cleanup()
		return 0, nil, fmt.Errorf("extract PC 1.0 executable: %w", copyErr)
	}
	if flushErr != nil {
		cleanup()
		return 0, nil, fmt.Errorf("flush PC 1.0 executable: %w", flushErr)
	}
	if closeErr != nil {
		cleanup()
		return 0, nil, fmt.Errorf("close PC 1.0 executable: %w", closeErr)
	}

	gotMD5 := hex.EncodeToString(md5Hash.Sum(nil))
	if !strings.EqualFold(gotMD5, wantMD5) {
		cleanup()
		return 0, nil, fmt.Errorf("PC 1.0 executable verification failed: MD5 mismatch (got %s, want %s)", gotMD5, wantMD5)
	}

	return n * int64(len(names)), names, nil
}

func copyFile(
	ctx context.Context,
	srcPath, dstPath string,
	mode os.FileMode,
	verifyPF *PatchFile,
	buf []byte,
) (int64, error) {
	srcFile, err := os.Open(srcPath)
	if err != nil {
		return 0, fmt.Errorf("open %q: %w", srcPath, err)
	}
	defer srcFile.Close()

	dstFile, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return 0, fmt.Errorf("create %q: %w", dstPath, err)
	}

	ctxDst := &ctxCountingWriter{ctx: ctx, w: dstFile}
	var (
		md5Hash hash.Hash
		shaHash hash.Hash
		dstW    io.Writer = ctxDst
	)
	if verifyPF != nil {
		md5Hash = md5.New()
		if verifyPF.SHA256 != "" {
			shaHash = sha256.New()
			dstW = io.MultiWriter(ctxDst, md5Hash, shaHash)
		} else {
			dstW = io.MultiWriter(ctxDst, md5Hash)
		}
	}

	_, copyErr := io.CopyBuffer(dstW, srcFile, buf)
	closeErr := dstFile.Close()
	if copyErr != nil {
		_ = os.Remove(dstPath)
		return 0, fmt.Errorf("copy %q: %w", srcPath, copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(dstPath)
		return 0, fmt.Errorf("close %q: %w", dstPath, closeErr)
	}

	if verifyPF != nil {
		gotMD5 := hex.EncodeToString(md5Hash.Sum(nil))
		var gotSHA string
		if shaHash != nil {
			gotSHA = hex.EncodeToString(shaHash.Sum(nil))
		}
		if !verifyPF.MatchesVerify(gotMD5, gotSHA) {
			_ = os.Remove(dstPath)
			if !verifyPF.MatchesAnyMD5(gotMD5) {
				return 0, fmt.Errorf("PC 1.0 verification failed for %s: MD5 mismatch (got %s, want %s)", verifyPF.Path, gotMD5, verifyPF.MD5)
			}
			return 0, fmt.Errorf("PC 1.0 verification failed for %s: SHA-256 mismatch (got %s, want %s)", verifyPF.Path, gotSHA, verifyPF.SHA256)
		}
	}

	return ctxDst.n, nil
}

// Verify concurrently checks all PC 1.0 manifest files in dir without modifying any files.
func Verify(ctx context.Context, dir string, for3DS bool) (*VerifyResult, error) {
	return verifyWithManifest(ctx, dir, for3DS, DefaultManifest(), runtime.NumCPU())
}

// VerifyWithJobs concurrently verifies dir using the specified worker count.
func VerifyWithJobs(ctx context.Context, dir string, for3DS bool, jobs int) (*VerifyResult, error) {
	return verifyWithManifest(ctx, dir, for3DS, DefaultManifest(), jobs)
}

func verifyWithManifest(ctx context.Context, dir string, for3DS bool, m *Manifest, jobs int) (*VerifyResult, error) {
	start := time.Now()
	info, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("stat verify directory %q: %w", dir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("verify path %q is not a directory", dir)
	}

	type checkSpec struct {
		path       string
		wantMD5    string
		wantSHA256 string
		isExe      bool
		pf         PatchFile
	}

	specs := make([]checkSpec, 0, len(m.PatchFiles)+1)
	if !for3DS {
		specs = append(specs, checkSpec{
			path:    "gta_sa.exe",
			wantMD5: m.TargetExeMD5,
			isExe:   true,
		})
	}
	for _, pf := range m.PatchFiles {
		specs = append(specs, checkSpec{
			path:       pf.Path,
			wantMD5:    pf.MD5,
			wantSHA256: pf.SHA256,
			pf:         pf,
		})
	}

	checks := make([]FileCheck, len(specs))
	workers := clampJobs(jobs, len(specs))

	var (
		nextIdx atomic.Int64
		wg      sync.WaitGroup
	)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if ctx.Err() != nil {
					return
				}
				idx := int(nextIdx.Add(1) - 1)
				if idx >= len(specs) {
					return
				}
				spec := specs[idx]
				fc := FileCheck{
					Path:       spec.path,
					WantMD5:    spec.wantMD5,
					WantSHA256: spec.wantSHA256,
				}
				p, found, err := resolveCaseInsensitive(dir, spec.path)
				if err != nil {
					fc.Status = StatusError
					fc.Err = err
					checks[idx] = fc
					continue
				}
				if !found {
					fc.Status = StatusMissing
					checks[idx] = fc
					continue
				}

				gotMD5, gotSHA, err := hashFile(ctx, p, spec.wantSHA256 != "")
				if err != nil {
					fc.Status = StatusError
					fc.Err = err
					checks[idx] = fc
					continue
				}
				fc.GotMD5 = gotMD5
				fc.GotSHA256 = gotSHA

				var ok bool
				if spec.isExe {
					ok = m.IsValid10ExeMD5(gotMD5)
				} else {
					ok = spec.pf.MatchesVerify(gotMD5, gotSHA)
				}
				if ok {
					fc.Status = StatusOK
				} else {
					fc.Status = StatusMismatch
				}
				checks[idx] = fc
			}
		}()
	}
	wg.Wait()

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	res := &VerifyResult{
		Dir:      dir,
		For3DS:   for3DS,
		Checks:   checks,
		Duration: time.Since(start),
	}
	for _, c := range checks {
		switch c.Status {
		case StatusOK:
			res.Passed++
		case StatusMissing:
			res.Missing++
		default:
			res.Failed++
		}
	}
	return res, nil
}

func resolveCaseInsensitive(root, relPath string) (string, bool, error) {
	clean := normalizeRelPath(relPath)
	if clean == "" || clean == "." {
		return "", false, nil
	}

	direct := filepath.Join(root, filepath.FromSlash(clean))
	if info, err := os.Stat(direct); err == nil {
		if !info.IsDir() {
			return direct, true, nil
		}
		return "", false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", false, err
	}

	parts := strings.Split(clean, "/")
	cur := root
	for _, part := range parts {
		entries, err := os.ReadDir(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return "", false, nil
			}
			return "", false, err
		}
		matched := ""
		for _, entry := range entries {
			if entry.Name() == part {
				matched = entry.Name()
				break
			}
			if matched == "" && strings.EqualFold(entry.Name(), part) {
				matched = entry.Name()
			}
		}
		if matched == "" {
			return "", false, nil
		}
		cur = filepath.Join(cur, matched)
	}

	info, err := os.Stat(cur)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	if info.IsDir() {
		return "", false, nil
	}
	return cur, true, nil
}

func hashFile(ctx context.Context, path string, wantSHA256 bool) (string, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()

	md5Hash := md5.New()
	var (
		shaHash hash.Hash
		w       io.Writer = md5Hash
	)
	if wantSHA256 {
		shaHash = sha256.New()
		w = io.MultiWriter(md5Hash, shaHash)
	}

	buf := make([]byte, copyBufferSize)
	if _, err := io.CopyBuffer(&ctxCountingWriter{ctx: ctx, w: w}, f, buf); err != nil {
		return "", "", err
	}

	gotMD5 := hex.EncodeToString(md5Hash.Sum(nil))
	if shaHash == nil {
		return gotMD5, "", nil
	}
	return gotMD5, hex.EncodeToString(shaHash.Sum(nil)), nil
}

type ctxCountingWriter struct {
	ctx context.Context
	w   io.Writer
	n   int64
}

func (cw *ctxCountingWriter) Write(p []byte) (int, error) {
	if err := cw.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := cw.w.Write(p)
	cw.n += int64(n)
	return n, err
}

func clampJobs(jobs, itemCount int) int {
	if itemCount <= 0 {
		return 0
	}
	if jobs <= 0 {
		jobs = runtime.NumCPU()
	}
	if jobs < 1 {
		jobs = 1
	}
	if jobs > itemCount {
		jobs = itemCount
	}
	return jobs
}
