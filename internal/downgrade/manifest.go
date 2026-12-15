package downgrade

import (
	"path"
	"strings"
)

// Edition identifies the detected Grand Theft Auto: San Andreas installation type.
type Edition int

const (
	EditionUnknown Edition = iota
	Edition10
	EditionSteam
	EditionRGL
	Edition20
	Edition101
	EditionDataOnly
)

// String returns a human-readable label for the edition.
func (e Edition) String() string {
	switch e {
	case Edition10:
		return "PC 1.0"
	case EditionSteam:
		return "Steam Global"
	case EditionRGL:
		return "Rockstar Games Launcher"
	case Edition20:
		return "Retail 2.0"
	case Edition101:
		return "Retail 1.01"
	case EditionDataOnly:
		return "RGL/Steam (data-only)"
	default:
		return "Unknown"
	}
}

// NeedsPatchFile reports whether this edition requires patching the given manifest entry.
func (e Edition) NeedsPatchFile(pf PatchFile) bool {
	switch e {
	case EditionSteam, EditionRGL, EditionDataOnly:
		return true
	case Edition20:
		return pf.V2Patch
	default:
		return false
	}
}

// NeedsExecutable reports whether this edition requires extracting the PC 1.0 executable.
func (e Edition) NeedsExecutable(for3DS bool) bool {
	if for3DS {
		return false
	}
	switch e {
	case EditionSteam, EditionRGL, Edition20, Edition101, EditionDataOnly:
		return true
	default:
		return false
	}
}

// NeedsProvider reports whether downgrading this edition requires access to patch files.
func (e Edition) NeedsProvider(for3DS bool) bool {
	switch e {
	case EditionSteam, EditionRGL, Edition20, EditionDataOnly:
		return true
	case Edition101:
		return !for3DS
	default:
		return false
	}
}

// TargetExeMD5 is the verified MD5 digest of the PC 1.0 US executable.
const TargetExeMD5 = "170b3a9108687b26da2d8901c6948a18"

// PatchFile describes one patchable game data file and its PC 1.0 verification digests.
type PatchFile struct {
	Path    string
	MD5     string
	AltMD5s []string
	SHA256  string
	V2Patch bool
}

// MatchesPatched reports whether freshly patched output matches the expected target digests.
func (pf PatchFile) MatchesPatched(md5Hex, sha256Hex string) bool {
	if !strings.EqualFold(md5Hex, pf.MD5) {
		return false
	}
	if pf.SHA256 != "" && !strings.EqualFold(sha256Hex, pf.SHA256) {
		return false
	}
	return true
}

// MatchesAnyMD5 reports whether md5Hex matches the primary or any alternate PC 1.0 MD5.
func (pf PatchFile) MatchesAnyMD5(md5Hex string) bool {
	if strings.EqualFold(md5Hex, pf.MD5) {
		return true
	}
	for _, alt := range pf.AltMD5s {
		if strings.EqualFold(md5Hex, alt) {
			return true
		}
	}
	return false
}

// MatchesVerify reports whether an existing file satisfies PC 1.0 verification digests.
func (pf PatchFile) MatchesVerify(md5Hex, sha256Hex string) bool {
	if !pf.MatchesAnyMD5(md5Hex) {
		return false
	}
	if pf.SHA256 != "" && !strings.EqualFold(sha256Hex, pf.SHA256) {
		return false
	}
	return true
}

// Manifest defines edition hashes and target PC 1.0 data file verification entries.
type Manifest struct {
	TargetExeMD5 string
	ExeEditions  map[string]Edition
	PatchFiles   []PatchFile
	MainSCMPath  string
}

// IsValid10ExeMD5 reports whether md5Hex corresponds to any recognized PC 1.0 executable.
func (m *Manifest) IsValid10ExeMD5(md5Hex string) bool {
	return m.ExeEditions[strings.ToLower(md5Hex)] == Edition10
}

// MainSCM returns the manifest entry for main.scm when present.
func (m *Manifest) MainSCM() (PatchFile, bool) {
	target := m.MainSCMPath
	if target == "" {
		target = "data/script/main.scm"
	}
	for _, pf := range m.PatchFiles {
		if strings.EqualFold(pf.Path, target) {
			return pf, true
		}
	}
	return PatchFile{}, false
}

// DefaultManifest returns a fresh copy of the verified PC 1.0 target manifest.
func DefaultManifest() *Manifest {
	return &Manifest{
		TargetExeMD5: TargetExeMD5,
		MainSCMPath:  "data/script/main.scm",
		ExeEditions: map[string]Edition{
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
		},
		PatchFiles: []PatchFile{
			{
				Path:    "audio/CONFIG/TrakLkup.dat",
				MD5:     "78c9a387cd645327f40db34cddb4f54e",
				AltMD5s: []string{"528e75d663b8bae072a01351081a2145"},
			},
			{
				Path: "audio/streams/BEATS",
				MD5:  "e26d86c7805d090d8210086876d6c35c",
			},
			{
				Path: "audio/streams/CH",
				MD5:  "fe31259226e0b4a8a963c70840e1fe8f",
			},
			{
				Path: "audio/streams/CR",
				MD5:  "900148b8141ea4c1e782c3a48dbfbf3b",
			},
			{
				Path: "audio/streams/CUTSCENE",
				MD5:  "c25fcaa329b3d48f197ff4ed2a1d2a4d",
			},
			{
				Path: "audio/streams/DS",
				MD5:  "9b4c18e4f3e82f0fee41e30b2ea2246a",
			},
			{
				Path: "audio/streams/MH",
				MD5:  "909e7c4a7a29473e3885a96f987d7221",
			},
			{
				Path: "audio/streams/MR",
				MD5:  "a1ec1cbe16dbb9f73022c6f33658abe2",
			},
			{
				Path: "audio/streams/RE",
				MD5:  "49b83551c684e17164f2047dcba3e5aa",
			},
			{
				Path: "audio/streams/RG",
				MD5:  "7491dc5325854c7117af6e31900f38dd",
			},
			{
				Path:    "anim/anim.img",
				MD5:     "3359ba8cb820299161199ee7ef3f1c02",
				V2Patch: true,
			},
			{
				Path:    "data/script/main.scm",
				MD5:     "60ad23e272c3b0aa937053fe3006be93",
				SHA256:  "601def3baae766ce6a23e2f0b9b48f6b33c9a64e2fc32eb4f22ddea8b868b0fa",
				V2Patch: true,
			},
			{
				Path:    "data/script/script.img",
				MD5:     "9598b82cf1e5ae7a8558057a01f6f2ce",
				SHA256:  "582b2ad47aafa9867238aff2d2b07cce5cc85496612157e759a4f25aa9e83187",
				V2Patch: true,
			},
			{
				Path:    "models/gta_int.img",
				MD5:     "dbe7e372d55914c39eb1d565e8707c8c",
				V2Patch: true,
			},
			{
				Path:    "models/gta3.img",
				MD5:     "9282e0df8d7eee3c4a49b44758dd694d",
				V2Patch: true,
			},
		},
	}
}

var backupSuffixes = []string{".jpb", ".bak", ".orig", ".old", "~"}

var allowed3DSDirs = map[string]struct{}{
	"anim":   {},
	"audio":  {},
	"data":   {},
	"models": {},
	"text":   {},
}

var allowed3DSRootFiles = map[string]struct{}{
	"stream.ini": {},
	"gta3.ini":   {},
}

// IsBackupFile reports whether a filename ends with a known backup suffix.
func IsBackupFile(name string) bool {
	lower := strings.ToLower(path.Base(strings.ReplaceAll(name, "\\", "/")))
	for _, suffix := range backupSuffixes {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

// IsRGLExtra reports whether relPath is a Rockstar Games Launcher extra file.
func IsRGLExtra(relPath string) bool {
	base := path.Base(strings.ReplaceAll(relPath, "\\", "/"))
	return strings.EqualFold(base, "index.bin") || strings.EqualFold(base, "MTLX.dll")
}

// IsGameExecutable reports whether relPath is the root gta_sa.exe or gta-sa.exe file.
func IsGameExecutable(relPath string) bool {
	clean := normalizeRelPath(relPath)
	return strings.EqualFold(clean, "gta_sa.exe") || strings.EqualFold(clean, "gta-sa.exe")
}

// ShouldInclude reports whether relPath should be copied into the output directory.
func ShouldInclude(relPath string, for3DS bool) bool {
	clean := normalizeRelPath(relPath)
	if clean == "" || clean == "." {
		return false
	}
	base := path.Base(clean)
	if IsBackupFile(base) || IsRGLExtra(clean) {
		return false
	}
	if !for3DS {
		return true
	}

	lowerBase := strings.ToLower(base)
	if strings.HasSuffix(lowerBase, ".exe") || strings.HasSuffix(lowerBase, ".dll") {
		return false
	}

	lowerClean := strings.ToLower(clean)
	if slash := strings.IndexByte(lowerClean, '/'); slash < 0 {
		_, ok := allowed3DSRootFiles[lowerClean]
		return ok
	} else {
		_, ok := allowed3DSDirs[lowerClean[:slash]]
		return ok
	}
}

// ShouldDescendDir reports whether directory traversal should enter relDir.
func ShouldDescendDir(relDir string, for3DS bool) bool {
	if !for3DS {
		return true
	}
	clean := normalizeRelPath(relDir)
	if clean == "" || clean == "." {
		return true
	}
	lowerClean := strings.ToLower(clean)
	top := lowerClean
	if slash := strings.IndexByte(lowerClean, '/'); slash >= 0 {
		top = lowerClean[:slash]
	}
	_, ok := allowed3DSDirs[top]
	return ok
}

func normalizeRelPath(relPath string) string {
	s := strings.ReplaceAll(relPath, "\\", "/")
	s = strings.TrimPrefix(s, "./")
	s = strings.TrimPrefix(s, "/")
	return path.Clean(s)
}
