package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/haritos90/gta-sa-multiplatform-downgrader/internal/downgrade"
	"github.com/haritos90/gta-sa-multiplatform-downgrader/internal/patches"
)

var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		var exitErr exitCodeError
		if errors.As(err, &exitErr) {
			if exitErr.msg != "" {
				fmt.Fprintf(os.Stderr, "error: %s\n", exitErr.msg)
			}
			os.Exit(exitErr.code)
		}
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

type exitCodeError struct {
	code int
	msg  string
}

func (e exitCodeError) Error() string {
	return e.msg
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("gta-sa-downgrader", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		for3DS      bool
		patchesPath string
		patchURL    string
		patchSHA256 string
		noDownload  bool
		jobs        int
		verifyMode  bool
		showVersion bool
	)

	fs.BoolVar(&for3DS, "3ds", false, "write only New 3DS SD-card game data (anim/, audio/, data/, models/, text/, stream.ini, gta3.ini)")
	fs.StringVar(&patchesPath, "patches", "", "local JPD_WithPatches.zip or extracted patches directory")
	fs.StringVar(&patchURL, "patch-url", "", "custom patch archive download URL")
	fs.StringVar(&patchSHA256, "patch-sha256", "", "expected SHA-256 hex digest for patch archive")
	fs.BoolVar(&noDownload, "no-download", false, "fail instead of downloading patches when not cached")
	fs.IntVar(&jobs, "jobs", runtime.NumCPU(), "concurrent worker count")
	fs.BoolVar(&verifyMode, "verify", false, "verify an existing PC 1.0 (or --3ds) directory without modifying files")
	fs.BoolVar(&showVersion, "version", false, "print version and exit")

	fs.Usage = func() {
		fmt.Fprintf(stderr, "Usage:\n")
		fmt.Fprintf(stderr, "  gta-sa-downgrader [flags] <game-dir> <output-dir>\n")
		fmt.Fprintf(stderr, "  gta-sa-downgrader --verify [--3ds] <dir>\n\n")
		fmt.Fprintf(stderr, "Flags:\n")
		fs.PrintDefaults()
	}

	reordered := reorderFlags(args, map[string]bool{
		"patches":      true,
		"patch-url":    true,
		"patch-sha256": true,
		"jobs":         true,
	})
	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return exitCodeError{code: 2}
	}

	if showVersion {
		fmt.Fprintf(stdout, "gta-sa-downgrader %s\n", version)
		return nil
	}

	if jobs < 1 {
		return errors.New("--jobs must be at least 1")
	}

	pos := fs.Args()
	if verifyMode {
		if len(pos) != 1 {
			fs.Usage()
			return exitCodeError{code: 2, msg: "--verify requires exactly one <dir> argument"}
		}
		return runVerify(ctx, pos[0], for3DS, jobs, stdout)
	}

	if len(pos) != 2 {
		fs.Usage()
		return exitCodeError{code: 2, msg: "expected <game-dir> <output-dir> arguments"}
	}

	srcDir, outDir := pos[0], pos[1]
	if err := downgrade.ValidateDirs(srcDir, outDir); err != nil {
		return err
	}

	edition, detail, err := downgrade.DetectEditionWithJobs(ctx, srcDir, jobs)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Detected edition: %s\n", edition)
	if edition == downgrade.EditionUnknown {
		return fmt.Errorf("could not detect a supported GTA: San Andreas edition in %q (%s)", srcDir, detail)
	}

	var provider patches.Provider
	if edition.NeedsProvider(for3DS) {
		progress := newDownloadProgress(stderr)
		p, err := patches.Open(ctx, patches.ResolveOptions{
			Path:       patchesPath,
			URL:        patchURL,
			SHA256:     patchSHA256,
			NoDownload: noDownload,
			OnProgress: progress.Update,
		})
		progress.Finish()
		if err != nil {
			return err
		}
		defer p.Close()
		provider = p
		fmt.Fprintf(stdout, "Patch source: %s\n", provider.Source())
	} else {
		fmt.Fprintf(stdout, "Patches not required; copying verified files directly.\n")
	}

	modeLabel := "PC 1.0"
	if for3DS {
		modeLabel = "New 3DS data"
	}
	fmt.Fprintf(stdout, "Writing %s output to %s (%d workers)...\n", modeLabel, outDir, jobs)

	res, err := downgrade.Run(ctx, downgrade.Options{
		SourceDir: srcDir,
		OutputDir: outDir,
		For3DS:    for3DS,
		Jobs:      jobs,
		Edition:   edition,
		Provider:  provider,
		Log:       stdout,
	})
	if err != nil {
		return err
	}

	fmt.Fprintf(stdout, "Done in %s: %d patched, %d copied, %d skipped (%s written)\n",
		formatDuration(res.Duration),
		res.PatchedFiles,
		res.CopiedFiles,
		res.SkippedFiles,
		formatBytes(res.BytesWritten),
	)
	return nil
}

func runVerify(ctx context.Context, dir string, for3DS bool, jobs int, stdout io.Writer) error {
	modeLabel := "PC 1.0"
	if for3DS {
		modeLabel = "New 3DS data"
	}
	fmt.Fprintf(stdout, "Verifying %s (%s)...\n", dir, modeLabel)

	res, err := downgrade.VerifyWithJobs(ctx, dir, for3DS, jobs)
	if err != nil {
		return err
	}

	for _, c := range res.Checks {
		switch c.Status {
		case downgrade.StatusOK:
			fmt.Fprintf(stdout, "  [OK]       %s\n", c.Path)
		case downgrade.StatusMissing:
			fmt.Fprintf(stdout, "  [MISSING]  %s\n", c.Path)
		case downgrade.StatusMismatch:
			if c.WantSHA256 != "" && !strings.EqualFold(c.GotSHA256, c.WantSHA256) && strings.EqualFold(c.GotMD5, c.WantMD5) {
				fmt.Fprintf(stdout, "  [MISMATCH] %s (SHA-256 got %s, want %s)\n", c.Path, c.GotSHA256, c.WantSHA256)
			} else {
				fmt.Fprintf(stdout, "  [MISMATCH] %s (MD5 got %s, want %s)\n", c.Path, c.GotMD5, c.WantMD5)
			}
		default:
			fmt.Fprintf(stdout, "  [ERROR]    %s (%v)\n", c.Path, c.Err)
		}
	}

	if res.OK() {
		fmt.Fprintf(stdout, "Verified %d files in %s: OK\n", res.Passed, formatDuration(res.Duration))
		return nil
	}

	fmt.Fprintf(stdout, "Verified %d files in %s: %d passed, %d failed, %d missing\n",
		len(res.Checks),
		formatDuration(res.Duration),
		res.Passed,
		res.Failed,
		res.Missing,
	)
	return exitCodeError{code: 1}
}

// reorderFlags moves flag arguments ahead of positional arguments while respecting --.
func reorderFlags(args []string, valueFlags map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			pos = append(pos, args[i:]...)
			break
		}
		if len(arg) < 2 || arg[0] != '-' {
			pos = append(pos, arg)
			continue
		}
		flags = append(flags, arg)
		name := strings.TrimLeft(arg, "-")
		if strings.Contains(name, "=") {
			continue
		}
		if valueFlags[name] && i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	return append(flags, pos...)
}

type downloadProgress struct {
	w         io.Writer
	isTTY     bool
	lastPrint time.Time
	printed   bool
}

func newDownloadProgress(w io.Writer) *downloadProgress {
	isTTY := false
	if f, ok := w.(*os.File); ok {
		if info, err := f.Stat(); err == nil && (info.Mode()&os.ModeCharDevice) != 0 {
			isTTY = true
		}
	}
	return &downloadProgress{w: w, isTTY: isTTY}
}

func (p *downloadProgress) Update(downloaded, total int64) {
	now := time.Now()
	done := total > 0 && downloaded >= total
	if p.printed && !done && now.Sub(p.lastPrint) < 250*time.Millisecond {
		return
	}
	p.lastPrint = now
	p.printed = true

	var line string
	if total > 0 {
		pct := float64(downloaded) * 100 / float64(total)
		line = fmt.Sprintf("Downloading patches: %5.1f%% (%s / %s)", pct, formatBytes(downloaded), formatBytes(total))
	} else {
		line = fmt.Sprintf("Downloading patches: %s", formatBytes(downloaded))
	}
	if p.isTTY {
		fmt.Fprintf(p.w, "\r%-60s", line)
	} else {
		fmt.Fprintf(p.w, "%s\n", line)
	}
}

func (p *downloadProgress) Finish() {
	if p.printed && p.isTTY {
		fmt.Fprintln(p.w)
	}
}

func formatBytes(n int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case n >= gb:
		return fmt.Sprintf("%.2f GB", float64(n)/float64(gb))
	case n >= mb:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(mb))
	case n >= kb:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(kb))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func formatDuration(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return fmt.Sprintf("%.2fs", d.Seconds())
}
