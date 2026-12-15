package downgrade

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type mockProvider struct {
	source  string
	patches map[string][]byte
	exe     []byte
}

func (m *mockProvider) Source() string {
	if m.source != "" {
		return m.source
	}
	return "mock-patches"
}

func (m *mockProvider) OpenPatch(relPath string) (io.ReadCloser, error) {
	data, ok := m.patches[strings.ToLower(normalizeRelPath(relPath))]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (m *mockProvider) OpenExecutable() (io.ReadCloser, error) {
	if m.exe == nil {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(m.exe)), nil
}

func (m *mockProvider) Close() error {
	return nil
}

func md5Hex(data []byte) string {
	sum := md5.Sum(data)
	return hex.EncodeToString(sum[:])
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func writeTestFile(t *testing.T, root, rel string, content []byte) string {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", full, err)
	}
	if err := os.WriteFile(full, content, 0o644); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
	return full
}

func appendEscaped(dst, raw []byte) []byte {
	for _, b := range raw {
		dst = append(dst, b)
		if b == 0xA7 {
			dst = append(dst, 0xA7)
		}
	}
	return dst
}

// buildPatchEqlMod builds a JojoDiff patch with EQL, MOD, and INS sections.
func buildPatchEqlMod(eqlPrefix int, modBytes, insBytes []byte) []byte {
	var out []byte
	if eqlPrefix > 0 {
		out = append(out, 0xA7, 0xA3, byte(eqlPrefix-1))
	}
	if len(modBytes) > 0 {
		out = append(out, 0xA7, 0xA6)
		out = appendEscaped(out, modBytes)
	}
	if len(insBytes) > 0 {
		out = append(out, 0xA7, 0xA5)
		out = appendEscaped(out, insBytes)
	}
	return out
}

type syntheticFixture struct {
	manifest    *Manifest
	exe10US     []byte
	exe10EU     []byte
	exeSteam    []byte
	exeRGL      []byte
	exe20       []byte
	exe101      []byte
	srcData     map[string][]byte
	targetData  map[string][]byte
	altTrakLkup []byte
	provider    *mockProvider
}

func newSyntheticFixture() *syntheticFixture {
	exe10US := []byte("MZ-PC-1.0-US-EXECUTABLE-PAYLOAD")
	exe10EU := []byte("MZ-PC-1.0-EU-EXECUTABLE-PAYLOAD")
	exeSteam := []byte("MZ-STEAM-NEWSTEAM-R2-EXECUTABLE")
	exeRGL := []byte("MZ-ROCKSTAR-GAMES-LAUNCHER-EXE")
	exe20 := []byte("MZ-RETAIL-2.0-EXECUTABLE-PAYLOAD")
	exe101 := []byte("MZ-RETAIL-1.01-EXECUTABLE-PAYLOAD")

	// Source unpatched bytes and target PC 1.0 bytes for three representative files.
	trakSrc := []byte("TRAK-HEADER-RGL-V2-DATA")
	trakDst := []byte("TRAK-HEADER-100-PATCHED-OK")
	trakAlt := []byte("TRAK-HEADER-RETAIL-DISC-100")

	mainSrc := []byte("SCM-PREFIX-RGL-SCRIPT-BODY")
	mainDst := []byte("SCM-PREFIX-100-VERIFIED-BODY-EXT")

	gta3Src := []byte("IMG-PREFIX-VER2-ARCHIVE")
	gta3Dst := []byte("IMG-PREFIX-V100-ARCHIVE-TAIL")

	patches := map[string][]byte{
		"audio/config/traklkup.dat": buildPatchEqlMod(12, []byte("100-PATCHED"), []byte("-OK")),
		"data/script/main.scm":      buildPatchEqlMod(11, []byte("100-VERIFIED-BO"), []byte("DY-EXT")),
		"models/gta3.img":           buildPatchEqlMod(11, []byte("V100-ARCHIVE"), []byte("-TAIL")),
	}

	m := &Manifest{
		TargetExeMD5: md5Hex(exe10US),
		MainSCMPath:  "data/script/main.scm",
		ExeEditions: map[string]Edition{
			md5Hex(exe10US):  Edition10,
			md5Hex(exe10EU):  Edition10,
			md5Hex(exeSteam): EditionSteam,
			md5Hex(exeRGL):   EditionRGL,
			md5Hex(exe20):    Edition20,
			md5Hex(exe101):   Edition101,
		},
		PatchFiles: []PatchFile{
			{
				Path:    "audio/CONFIG/TrakLkup.dat",
				MD5:     md5Hex(trakDst),
				AltMD5s: []string{md5Hex(trakAlt)},
				V2Patch: false,
			},
			{
				Path:    "data/script/main.scm",
				MD5:     md5Hex(mainDst),
				SHA256:  sha256Hex(mainDst),
				V2Patch: true,
			},
			{
				Path:    "models/gta3.img",
				MD5:     md5Hex(gta3Dst),
				V2Patch: true,
			},
		},
	}

	return &syntheticFixture{
		manifest:    m,
		exe10US:     exe10US,
		exe10EU:     exe10EU,
		exeSteam:    exeSteam,
		exeRGL:      exeRGL,
		exe20:       exe20,
		exe101:      exe101,
		altTrakLkup: trakAlt,
		srcData: map[string][]byte{
			"audio/CONFIG/TrakLkup.dat": trakSrc,
			"data/script/main.scm":      mainSrc,
			"models/gta3.img":           gta3Src,
		},
		targetData: map[string][]byte{
			"audio/CONFIG/TrakLkup.dat": trakDst,
			"data/script/main.scm":      mainDst,
			"models/gta3.img":           gta3Dst,
		},
		provider: &mockProvider{
			patches: patches,
			exe:     exe10US,
		},
	}
}

func TestDefaultManifestContents(t *testing.T) {
	m := DefaultManifest()
	if m.TargetExeMD5 != "170b3a9108687b26da2d8901c6948a18" {
		t.Fatalf("unexpected TargetExeMD5: %s", m.TargetExeMD5)
	}
	if len(m.PatchFiles) != 15 {
		t.Fatalf("expected 15 patch files, got %d", len(m.PatchFiles))
	}

	wantEditions := map[string]Edition{
		"170b3a9108687b26da2d8901c6948a18": Edition10,
		"e7697a085336f974a4a6102a51223960": Edition10,
		"91a9f6611addfb46682b56f9e247db84": Edition10,
		"9369501599574d19ac93de41547c4ec1": Edition10,
		"5bfd4dd83989a8264de4b8e771f237fd": EditionSteam,
		"6687a315558935b3fc80cdbff04437a4": EditionRGL,
		"bf25c28e9f6c13bd2d9e28f151899373": Edition20,
		"4e99d762f44b1d5e7652dfa7e73d6b6f": Edition20,
		"a2929a61e4d63dd3c15749b2b7ed74ae": Edition101,
		"25405921d1c47747fd01fd0bfe0a05ae": Edition101,
	}
	for hash, want := range wantEditions {
		if got := m.ExeEditions[hash]; got != want {
			t.Errorf("ExeEditions[%s] = %v, want %v", hash, got, want)
		}
	}

	v2Count := 0
	var trak PatchFile
	for _, pf := range m.PatchFiles {
		if pf.V2Patch {
			v2Count++
		}
		if pf.Path == "audio/CONFIG/TrakLkup.dat" {
			trak = pf
		}
	}
	if v2Count != 5 {
		t.Fatalf("expected 5 V2Patch files, got %d", v2Count)
	}
	if !trak.MatchesPatched("78c9a387cd645327f40db34cddb4f54e", "") {
		t.Error("TrakLkup.dat should match Jetpack output MD5 in MatchesPatched")
	}
	if trak.MatchesPatched("528e75d663b8bae072a01351081a2145", "") {
		t.Error("TrakLkup.dat retail disc MD5 should not pass MatchesPatched")
	}
	if !trak.MatchesVerify("528e75d663b8bae072a01351081a2145", "") {
		t.Error("TrakLkup.dat retail disc MD5 should pass MatchesVerify")
	}
}

func TestDetectEdition(t *testing.T) {
	ctx := context.Background()
	fix := newSyntheticFixture()

	tests := []struct {
		name  string
		setup func(dir string)
		want  Edition
	}{
		{
			name: "RGL",
			setup: func(dir string) {
				writeTestFile(t, dir, "gta_sa.exe", fix.exeRGL)
			},
			want: EditionRGL,
		},
		{
			name: "Steam via gta-sa.exe",
			setup: func(dir string) {
				writeTestFile(t, dir, "gta-sa.exe", fix.exeSteam)
			},
			want: EditionSteam,
		},
		{
			name: "Steam via gta_sa.exe",
			setup: func(dir string) {
				writeTestFile(t, dir, "gta_sa.exe", fix.exeSteam)
			},
			want: EditionSteam,
		},
		{
			name: "Retail 2.0",
			setup: func(dir string) {
				writeTestFile(t, dir, "gta_sa.exe", fix.exe20)
			},
			want: Edition20,
		},
		{
			name: "Retail 1.01",
			setup: func(dir string) {
				writeTestFile(t, dir, "gta_sa.exe", fix.exe101)
			},
			want: Edition101,
		},
		{
			name: "PC 1.0 US",
			setup: func(dir string) {
				writeTestFile(t, dir, "gta_sa.exe", fix.exe10US)
			},
			want: Edition10,
		},
		{
			name: "PC 1.0 EU",
			setup: func(dir string) {
				writeTestFile(t, dir, "GTA_SA.EXE", fix.exe10EU)
			},
			want: Edition10,
		},
		{
			name: "Data-only PC 1.0 fallback",
			setup: func(dir string) {
				writeTestFile(t, dir, "data/script/main.scm", fix.targetData["data/script/main.scm"])
			},
			want: Edition10,
		},
		{
			name: "Data-only unpatched RGL/Steam fallback",
			setup: func(dir string) {
				for rel, content := range fix.srcData {
					writeTestFile(t, dir, rel, content)
				}
			},
			want: EditionDataOnly,
		},
		{
			name: "Data-only partially already 1.0 rejected",
			setup: func(dir string) {
				writeTestFile(t, dir, "audio/CONFIG/TrakLkup.dat", fix.targetData["audio/CONFIG/TrakLkup.dat"])
				writeTestFile(t, dir, "data/script/main.scm", fix.srcData["data/script/main.scm"])
				writeTestFile(t, dir, "models/gta3.img", fix.srcData["models/gta3.img"])
			},
			want: EditionUnknown,
		},
		{
			name: "Data-only missing file rejected",
			setup: func(dir string) {
				writeTestFile(t, dir, "data/script/main.scm", fix.srcData["data/script/main.scm"])
				writeTestFile(t, dir, "models/gta3.img", fix.srcData["models/gta3.img"])
			},
			want: EditionUnknown,
		},
		{
			name: "Unknown executable does not fall back to data-only",
			setup: func(dir string) {
				writeTestFile(t, dir, "gta_sa.exe", []byte("UNKNOWN-EXE"))
				for rel, content := range fix.srcData {
					writeTestFile(t, dir, rel, content)
				}
			},
			want: EditionUnknown,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.setup(dir)
			got, detail, err := detectEdition(ctx, dir, fix.manifest, 2)
			if err != nil {
				t.Fatalf("detectEdition error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("detectEdition = %v (%s), want %v", got, detail, tc.want)
			}
		})
	}
}

func TestValidateDirsRejectsSameOrNestedOutput(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "game")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := ValidateDirs(src, src); err == nil {
		t.Fatal("expected error when OutputDir == SourceDir")
	}

	nested := filepath.Join(src, "downgraded")
	if err := ValidateDirs(src, nested); err == nil {
		t.Fatal("expected error when OutputDir is nested inside SourceDir")
	}

	deepNested := filepath.Join(src, "a", "b", "out")
	if err := ValidateDirs(src, deepNested); err == nil {
		t.Fatal("expected error when OutputDir is deeply nested inside SourceDir")
	}

	// Verify symlink pointing to SourceDir is also rejected.
	linkPath := filepath.Join(base, "game-link")
	if err := os.Symlink(src, linkPath); err == nil {
		if err := ValidateDirs(src, linkPath); err == nil {
			t.Fatal("expected error when OutputDir symlinks to SourceDir")
		}
		if err := ValidateDirs(src, filepath.Join(linkPath, "out")); err == nil {
			t.Fatal("expected error when OutputDir is inside symlink to SourceDir")
		}
	}

	sibling := filepath.Join(base, "game-1.0")
	if err := ValidateDirs(src, sibling); err != nil {
		t.Fatalf("expected sibling OutputDir to be valid, got: %v", err)
	}
}

func snapshotDir(t *testing.T, root string) map[string]string {
	t.Helper()
	snap := make(map[string]string)
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		snap[filepath.ToSlash(rel)] = sha256Hex(data)
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return snap
}

func TestRunFullRGLDowngradeNonDestructive(t *testing.T) {
	ctx := context.Background()
	fix := newSyntheticFixture()

	srcDir := t.TempDir()
	outDir := filepath.Join(t.TempDir(), "pc-1.0")

	writeTestFile(t, srcDir, "gta_sa.exe", fix.exeRGL)
	for rel, content := range fix.srcData {
		writeTestFile(t, srcDir, rel, content)
	}
	writeTestFile(t, srcDir, "text/american.gxt", []byte("GXT-DATA"))
	writeTestFile(t, srcDir, "stream.ini", []byte("memory 13500"))
	writeTestFile(t, srcDir, "movies/GTAtitles.mpg", []byte("MPEG-INTRO"))
	writeTestFile(t, srcDir, "eax.dll", []byte("EAX-DLL"))

	// RGL extras and backup files must be excluded from output.
	writeTestFile(t, srcDir, "index.bin", []byte("RGL-INDEX"))
	writeTestFile(t, srcDir, "MTLX.dll", []byte("RGL-MTLX"))
	writeTestFile(t, srcDir, "models/gta3.img.jpb", []byte("BACKUP-JPB"))
	writeTestFile(t, srcDir, "data/script/main.scm.bak", []byte("BACKUP-BAK"))
	writeTestFile(t, srcDir, "stream.ini.orig", []byte("BACKUP-ORIG"))
	writeTestFile(t, srcDir, "stream.ini.old", []byte("BACKUP-OLD"))
	writeTestFile(t, srcDir, "stream.ini~", []byte("BACKUP-TILDE"))

	beforeSrc := snapshotDir(t, srcDir)

	var logBuf bytes.Buffer
	res, err := Run(ctx, Options{
		SourceDir: srcDir,
		OutputDir: outDir,
		For3DS:    false,
		Jobs:      4,
		Provider:  fix.provider,
		Log:       &logBuf,
		Manifest:  fix.manifest,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	if res.Edition != EditionRGL {
		t.Errorf("Edition = %v, want %v", res.Edition, EditionRGL)
	}
	if res.PatchedFiles != 3 {
		t.Errorf("PatchedFiles = %d, want 3", res.PatchedFiles)
	}
	if !res.ExeReplaced {
		t.Error("expected ExeReplaced = true")
	}
	if res.SkippedFiles != 7 {
		t.Errorf("SkippedFiles = %d, want 7", res.SkippedFiles)
	}

	// Source directory contents must remain completely untouched after downgrade completes.
	afterSrc := snapshotDir(t, srcDir)
	if len(beforeSrc) != len(afterSrc) {
		t.Fatalf("source file count changed: before=%d after=%d", len(beforeSrc), len(afterSrc))
	}
	for rel, sum := range beforeSrc {
		if afterSrc[rel] != sum {
			t.Errorf("source file %s was modified", rel)
		}
	}

	// Verify output contents and excluded files.
	outSnap := snapshotDir(t, outDir)
	for rel, wantBytes := range fix.targetData {
		if outSnap[rel] != sha256Hex(wantBytes) {
			t.Errorf("patched output %s mismatch", rel)
		}
	}
	if outSnap["gta_sa.exe"] != sha256Hex(fix.exe10US) {
		t.Error("output gta_sa.exe does not match target PC 1.0 executable")
	}
	if _, exists := outSnap["gta-sa.exe"]; exists {
		t.Error("RGL downgrade should not write gta-sa.exe")
	}
	for _, mustCopy := range []string{"text/american.gxt", "stream.ini", "movies/GTAtitles.mpg", "eax.dll"} {
		if _, ok := outSnap[mustCopy]; !ok {
			t.Errorf("expected unchanged file %s in output", mustCopy)
		}
	}
	for _, mustExclude := range []string{
		"index.bin", "MTLX.dll",
		"models/gta3.img.jpb", "data/script/main.scm.bak",
		"stream.ini.orig", "stream.ini.old", "stream.ini~",
	} {
		if _, exists := outSnap[mustExclude]; exists {
			t.Errorf("excluded file %s unexpectedly present in output", mustExclude)
		}
	}

	// Run verification against the downgraded directory to confirm digest integrity.
	vres, err := verifyWithManifest(ctx, outDir, false, fix.manifest, 2)
	if err != nil {
		t.Fatalf("verifyWithManifest error: %v", err)
	}
	if !vres.OK() {
		t.Fatalf("expected verification to pass, got passed=%d failed=%d missing=%d", vres.Passed, vres.Failed, vres.Missing)
	}
}

func TestRunSteamWritesBothExecutables(t *testing.T) {
	ctx := context.Background()
	fix := newSyntheticFixture()

	srcDir := t.TempDir()
	outDir := filepath.Join(t.TempDir(), "steam-1.0")

	writeTestFile(t, srcDir, "gta-sa.exe", fix.exeSteam)
	for rel, content := range fix.srcData {
		writeTestFile(t, srcDir, rel, content)
	}

	res, err := Run(ctx, Options{
		SourceDir: srcDir,
		OutputDir: outDir,
		Jobs:      2,
		Provider:  fix.provider,
		Manifest:  fix.manifest,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.Edition != EditionSteam || !res.ExeReplaced {
		t.Fatalf("unexpected result: %+v", res)
	}

	for _, exeName := range []string{"gta_sa.exe", "gta-sa.exe"} {
		got, err := os.ReadFile(filepath.Join(outDir, exeName))
		if err != nil {
			t.Fatalf("missing %s: %v", exeName, err)
		}
		if !bytes.Equal(got, fix.exe10US) {
			t.Errorf("%s contents mismatch", exeName)
		}
	}
}

func TestRun3DSFilterMode(t *testing.T) {
	ctx := context.Background()
	fix := newSyntheticFixture()

	srcDir := t.TempDir()
	outDir := filepath.Join(t.TempDir(), "3ds-data")

	writeTestFile(t, srcDir, "gta_sa.exe", fix.exeRGL)
	for rel, content := range fix.srcData {
		writeTestFile(t, srcDir, rel, content)
	}
	writeTestFile(t, srcDir, "anim/cuts.img", []byte("ANIM-DATA"))
	writeTestFile(t, srcDir, "text/american.gxt", []byte("GXT-DATA"))
	writeTestFile(t, srcDir, "stream.ini", []byte("memory 13500"))
	writeTestFile(t, srcDir, "gta3.ini", []byte("CONFIG"))

	// Verify that all non-3DS directories, binaries, and backups are excluded.
	writeTestFile(t, srcDir, "movies/GTAtitles.mpg", []byte("MOVIE"))
	writeTestFile(t, srcDir, "vorbis.dll", []byte("DLL"))
	writeTestFile(t, srcDir, "data/helper.dll", []byte("NESTED-DLL"))
	writeTestFile(t, srcDir, "models/tool.exe", []byte("NESTED-EXE"))
	writeTestFile(t, srcDir, "ReadMe.txt", []byte("README"))
	writeTestFile(t, srcDir, "index.bin", []byte("RGL"))
	writeTestFile(t, srcDir, "MTLX.dll", []byte("RGL"))
	writeTestFile(t, srcDir, "audio/CONFIG/TrakLkup.dat.jpb", []byte("BACKUP"))

	res, err := Run(ctx, Options{
		SourceDir: srcDir,
		OutputDir: outDir,
		For3DS:    true,
		Jobs:      3,
		Provider:  fix.provider,
		Manifest:  fix.manifest,
	})
	if err != nil {
		t.Fatalf("Run --3ds failed: %v", err)
	}
	if res.ExeReplaced {
		t.Error("--3ds must not replace or write executable")
	}

	outSnap := snapshotDir(t, outDir)
	mustExist := []string{
		"audio/CONFIG/TrakLkup.dat",
		"data/script/main.scm",
		"models/gta3.img",
		"anim/cuts.img",
		"text/american.gxt",
		"stream.ini",
		"gta3.ini",
	}
	for _, rel := range mustExist {
		if _, ok := outSnap[rel]; !ok {
			t.Errorf("expected %s in --3ds output", rel)
		}
	}

	mustNotExist := []string{
		"gta_sa.exe",
		"gta-sa.exe",
		"movies/GTAtitles.mpg",
		"vorbis.dll",
		"data/helper.dll",
		"models/tool.exe",
		"ReadMe.txt",
		"index.bin",
		"MTLX.dll",
		"audio/CONFIG/TrakLkup.dat.jpb",
	}
	for _, rel := range mustNotExist {
		if _, exists := outSnap[rel]; exists {
			t.Errorf("file %s must be excluded in --3ds mode", rel)
		}
	}

	vres, err := verifyWithManifest(ctx, outDir, true, fix.manifest, 2)
	if err != nil {
		t.Fatalf("verifyWithManifest --3ds error: %v", err)
	}
	if !vres.OK() {
		t.Fatalf("expected --3ds verification to pass, got %+v", vres)
	}
}

func TestRunRetail20AndEdition10WithoutProvider(t *testing.T) {
	ctx := context.Background()
	fix := newSyntheticFixture()

	// Retail 2.0 patches only V2Patch files while copying audio files unchanged.
	t.Run("Retail 2.0 patches only V2Patch files", func(t *testing.T) {
		srcDir := t.TempDir()
		outDir := filepath.Join(t.TempDir(), "v2-out")

		writeTestFile(t, srcDir, "gta_sa.exe", fix.exe20)
		writeTestFile(t, srcDir, "audio/CONFIG/TrakLkup.dat", fix.altTrakLkup)
		writeTestFile(t, srcDir, "data/script/main.scm", fix.srcData["data/script/main.scm"])
		writeTestFile(t, srcDir, "models/gta3.img", fix.srcData["models/gta3.img"])

		// Provider omits TrakLkup.dat to prove Retail 2.0 never requests audio patches.
		v2Provider := &mockProvider{
			exe: fix.exe10US,
			patches: map[string][]byte{
				"data/script/main.scm": fix.provider.patches["data/script/main.scm"],
				"models/gta3.img":      fix.provider.patches["models/gta3.img"],
			},
		}

		res, err := Run(ctx, Options{
			SourceDir: srcDir,
			OutputDir: outDir,
			Jobs:      2,
			Provider:  v2Provider,
			Manifest:  fix.manifest,
		})
		if err != nil {
			t.Fatalf("Retail 2.0 Run failed: %v", err)
		}
		if res.PatchedFiles != 2 {
			t.Errorf("PatchedFiles = %d, want 2", res.PatchedFiles)
		}
		vres, err := verifyWithManifest(ctx, outDir, false, fix.manifest, 2)
		if err != nil || !vres.OK() {
			t.Fatalf("verify after Retail 2.0 downgrade failed: err=%v res=%+v", err, vres)
		}
	})

	// Retail 1.01 replaces only gta_sa.exe in standard mode and skips provider for 3DS.
	t.Run("Retail 1.01 replaces executable only and skips provider in 3ds mode", func(t *testing.T) {
		srcDir := t.TempDir()
		writeTestFile(t, srcDir, "gta_sa.exe", fix.exe101)
		writeTestFile(t, srcDir, "audio/CONFIG/TrakLkup.dat", fix.altTrakLkup)
		writeTestFile(t, srcDir, "data/script/main.scm", fix.targetData["data/script/main.scm"])
		writeTestFile(t, srcDir, "models/gta3.img", fix.targetData["models/gta3.img"])

		outPC := filepath.Join(t.TempDir(), "v101-pc")
		resPC, err := Run(ctx, Options{
			SourceDir: srcDir,
			OutputDir: outPC,
			Jobs:      2,
			Provider:  &mockProvider{exe: fix.exe10US},
			Manifest:  fix.manifest,
		})
		if err != nil {
			t.Fatalf("Retail 1.01 PC Run failed: %v", err)
		}
		if resPC.Edition != Edition101 || resPC.PatchedFiles != 0 || !resPC.ExeReplaced {
			t.Fatalf("unexpected Retail 1.01 PC result: %+v", resPC)
		}

		out3DS := filepath.Join(t.TempDir(), "v101-3ds")
		res3DS, err := Run(ctx, Options{
			SourceDir: srcDir,
			OutputDir: out3DS,
			For3DS:    true,
			Jobs:      2,
			Provider:  nil,
			Manifest:  fix.manifest,
		})
		if err != nil {
			t.Fatalf("Retail 1.01 3DS Run failed: %v", err)
		}
		if res3DS.PatchedFiles != 0 || res3DS.ExeReplaced {
			t.Fatalf("unexpected Retail 1.01 3DS result: %+v", res3DS)
		}
	})

	// Data-only RGL/Steam folder patches all manifest files even without a game executable.
	t.Run("Data-only fallback patches all files", func(t *testing.T) {
		srcDir := t.TempDir()
		outDir := filepath.Join(t.TempDir(), "data-only-out")
		for rel, content := range fix.srcData {
			writeTestFile(t, srcDir, rel, content)
		}

		res, err := Run(ctx, Options{
			SourceDir: srcDir,
			OutputDir: outDir,
			For3DS:    true,
			Jobs:      2,
			Provider:  fix.provider,
			Manifest:  fix.manifest,
		})
		if err != nil {
			t.Fatalf("data-only Run failed: %v", err)
		}
		if res.Edition != EditionDataOnly || res.PatchedFiles != 3 || res.ExeReplaced {
			t.Fatalf("unexpected data-only result: %+v", res)
		}
		vres, err := verifyWithManifest(ctx, outDir, true, fix.manifest, 2)
		if err != nil || !vres.OK() {
			t.Fatalf("verify after data-only downgrade failed: err=%v res=%+v", err, vres)
		}
	})

	// PC 1.0 skips the patch provider and verifies manifest files while copying.
	t.Run("Edition10 copies cleanly without provider", func(t *testing.T) {
		srcDir := t.TempDir()
		outDir := filepath.Join(t.TempDir(), "v10-out")

		writeTestFile(t, srcDir, "gta_sa.exe", fix.exe10EU)
		writeTestFile(t, srcDir, "audio/CONFIG/TrakLkup.dat", fix.altTrakLkup)
		writeTestFile(t, srcDir, "data/script/main.scm", fix.targetData["data/script/main.scm"])
		writeTestFile(t, srcDir, "models/gta3.img", fix.targetData["models/gta3.img"])
		writeTestFile(t, srcDir, "stream.ini", []byte("memory 13500"))

		res, err := Run(ctx, Options{
			SourceDir: srcDir,
			OutputDir: outDir,
			Jobs:      2,
			Provider:  nil,
			Manifest:  fix.manifest,
		})
		if err != nil {
			t.Fatalf("Edition10 Run failed: %v", err)
		}
		if res.Edition != Edition10 || res.PatchedFiles != 0 || res.ExeReplaced {
			t.Fatalf("unexpected Edition10 result: %+v", res)
		}

		vres, err := verifyWithManifest(ctx, outDir, false, fix.manifest, 2)
		if err != nil || !vres.OK() {
			t.Fatalf("verify Edition10 output failed: err=%v res=%+v", err, vres)
		}
	})
}

func TestRunRejectsCorruptPatchOutput(t *testing.T) {
	ctx := context.Background()
	fix := newSyntheticFixture()

	srcDir := t.TempDir()
	outDir := filepath.Join(t.TempDir(), "bad-out")

	writeTestFile(t, srcDir, "gta_sa.exe", fix.exeRGL)
	for rel, content := range fix.srcData {
		writeTestFile(t, srcDir, rel, content)
	}

	badProvider := &mockProvider{
		exe: fix.exe10US,
		patches: map[string][]byte{
			"audio/config/traklkup.dat": fix.provider.patches["audio/config/traklkup.dat"],
			"data/script/main.scm":      buildPatchEqlMod(0, nil, []byte("WRONG-OUTPUT")),
			"models/gta3.img":           fix.provider.patches["models/gta3.img"],
		},
	}

	_, err := Run(ctx, Options{
		SourceDir: srcDir,
		OutputDir: outDir,
		Jobs:      2,
		Provider:  badProvider,
		Manifest:  fix.manifest,
	})
	if err == nil {
		t.Fatal("expected verification error for mismatched patch output")
	}
	if !strings.Contains(err.Error(), "data/script/main.scm") {
		t.Errorf("expected error to name data/script/main.scm, got: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(outDir, "data/script/main.scm")); !os.IsNotExist(statErr) {
		t.Error("corrupt patched file should have been removed")
	}
}

func TestVerifyReportsCorruptedAndMissingFiles(t *testing.T) {
	ctx := context.Background()
	fix := newSyntheticFixture()

	dir := t.TempDir()
	writeTestFile(t, dir, "gta_sa.exe", fix.exe10US)
	writeTestFile(t, dir, "audio/config/traklkup.dat", fix.altTrakLkup)
	writeTestFile(t, dir, "data/script/main.scm", []byte("CORRUPTED-MAIN-SCM"))
	// Omit models/gta3.img intentionally to assert StatusMissing reporting.

	res, err := verifyWithManifest(ctx, dir, false, fix.manifest, 2)
	if err != nil {
		t.Fatalf("verifyWithManifest error: %v", err)
	}
	if res.OK() {
		t.Fatal("expected verification failure on corrupted and missing files")
	}
	if res.Passed != 2 || res.Failed != 1 || res.Missing != 1 {
		t.Fatalf("counts passed=%d failed=%d missing=%d, want 2/1/1", res.Passed, res.Failed, res.Missing)
	}

	statusByPath := make(map[string]FileCheckStatus, len(res.Checks))
	for _, c := range res.Checks {
		statusByPath[c.Path] = c.Status
	}
	if statusByPath["gta_sa.exe"] != StatusOK {
		t.Errorf("gta_sa.exe status = %v, want OK", statusByPath["gta_sa.exe"])
	}
	if statusByPath["audio/CONFIG/TrakLkup.dat"] != StatusOK {
		t.Errorf("TrakLkup.dat status = %v, want OK", statusByPath["audio/CONFIG/TrakLkup.dat"])
	}
	if statusByPath["data/script/main.scm"] != StatusMismatch {
		t.Errorf("main.scm status = %v, want MISMATCH", statusByPath["data/script/main.scm"])
	}
	if statusByPath["models/gta3.img"] != StatusMissing {
		t.Errorf("gta3.img status = %v, want MISSING", statusByPath["models/gta3.img"])
	}
}
