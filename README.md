# gta-sa-multiplatform-downgrader

Cross-platform CLI tool (Windows, macOS, Linux) that downgrades Grand Theft Auto: San Andreas (Rockstar Games Launcher, Steam Global, Retail 2.0, and Retail 1.01) to clean PC 1.0 into a separate output directory without modifying the original installation.

No game files or patches are hosted in this repository. On first run, the tool downloads and SHA-256-verifies `JPD_WithPatches.zip` (`2.3.0.1`) directly from [Zalexanninev15/Jetpack-Downgrader](https://github.com/Zalexanninev15/Jetpack-Downgrader/releases/tag/2.3.0.1) into the local user cache, or reads a local archive or extracted folder passed via `--patches`.

## What gets downgraded (including music)

Everything is restored in one pass with no separate audio step. For Rockstar Games Launcher and Steam installs, the tool automatically patches and verifies all 15 changed PC 1.0 data files (plus `gta_sa.exe` unless `--3ds` is passed):

- **Radio music and audio (10 files):** `audio/CONFIG/TrakLkup.dat`, `audio/streams/BEATS`, `audio/streams/CUTSCENE`, and the 7 cut radio station streams (`CH`, `CR`, `DS`, `MH`, `MR`, `RE`, `RG`), restoring all removed 1.0 tracks automatically.
- **Scripts, models, and animations (5 files):** `anim/anim.img`, `data/script/main.scm`, `data/script/script.img`, `models/gta_int.img`, and `models/gta3.img`.

## Download

Prebuilt static binaries for Windows (`x64`), macOS (`arm64` / `x64`), and Linux (`x64` / `arm64`) are published on [GitHub Releases](https://github.com/haritos90/gta-sa-multiplatform-downgrader/releases) alongside `SHA256SUMS`. On macOS, clear the download quarantine attribute if needed (`xattr -d com.apple.quarantine ./gta-sa-downgrader`).

## Build

Requires Go `>= 1.22` with zero external dependencies:

```sh
go build -o gta-sa-downgrader .
```

On Windows:

```sh
go build -o gta-sa-downgrader.exe .
```

## Usage

- Standard PC 1.0 downgrade: `gta-sa-downgrader <game-dir> <output-dir>`
- New 3DS SD-ready game data output (`--3ds`, omits `.exe`, `.dll`, `movies/`, and Rockstar Games Launcher files): `gta-sa-downgrader --3ds <game-dir> <output-dir>`
- Offline downgrade using a local patch archive or directory: `gta-sa-downgrader --patches /path/to/JPD_WithPatches.zip <game-dir> <output-dir>`
- Verify an existing PC 1.0 directory (add `--3ds` for data-only directories): `gta-sa-downgrader --verify <dir>`

## Flags

- `--3ds`: Produce a game-data-only output directory for New 3DS, omitting `.exe`, `.dll`, `movies/`, and Rockstar Games Launcher files.
- `--patches <path>`: Use a local `JPD_WithPatches.zip` archive or extracted patch directory instead of downloading.
- `--patch-url <url>`: Override the download URL for the patch archive.
- `--patch-sha256 <hex>`: Override the expected SHA-256 digest of the downloaded patch archive.
- `--no-download`: Fail instead of downloading if the patch archive is not already cached locally.
- `--jobs <n>`: Set the number of parallel worker goroutines for file processing.
- `--verify`: Verify an existing output directory against the target manifest without modifying files.
- `--version`: Print the tool version and exit.

## Credits & License

Patch archive and target manifest reference [Jetpack Downgrader](https://github.com/Zalexanninev15/Jetpack-Downgrader) (MIT). Released under the [MIT License](LICENSE).
