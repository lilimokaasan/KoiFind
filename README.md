# KoiFind

A lightweight, crash-proof Windows 11 desktop file search launcher inspired by **Everything** and **Listary**, styled in a frosted-glass aesthetic inspired by `blog.koimoe.com`.

Repository: https://github.com/lilimokaasan/KoiFind

## Key Features

- **Double-Tap `Ctrl` (`Ctrl × 2`) Global Launcher**: Tap `Ctrl` twice cleanly to toggle KoiFind centered on your active monitor with smooth show/disappear glide & fade transitions (preserves Win11 Acrylic blur at rest). Ignores `Ctrl+C`, `Ctrl+V`, `Ctrl+Click`, and long holds, and supports `Alt+Space` fallback.
- **Paste / Drop & Auto-Fill File Locator**: Press `Ctrl+V` with a copied file (`CF_HDROP` or copied path text), drag-and-drop any file onto KoiFind, or simply copy text/files before pressing `Ctrl × 2` to auto-fill the search bar, see its full path, copy the path in one click, reveal it in Explorer, and discover **other copies on this PC**.
- **Zero-Crash Hybrid Indexer**:
  - **Zero-Admin Mode (default)**: Two-stage parallel Win32 `FindFirstFileExW` (`FindExInfoBasic` + large fetch) + `ReadDirectoryChangesW` live watchers + atomic `%LOCALAPPDATA%\KoiFind\index.bin` cache.
  - **Optional Instant NTFS Service**: One-click UAC install from Settings (`--install-service`) enables NTFS MFT + USN Journal streaming over a local Named Pipe (`\\.\pipe\KoiFindIndexV1`) while keeping the main UI non-elevated so Explorer drag-and-drop works seamlessly.
- **Pastel Themes & Frosted-Glass UI**: Windows 11 DWM rounded corners & Acrylic/Frosted Glass backdrops with **Sakura Light**, **Soft Blue**, **Soft Yellow**, **Soft Mint**, **Soft Lavender**, **Sakura Night**, **Ocean Night**, and **Follow Windows**, plus optional drifting blossom petals, clickable color swatches, native Windows Shell icons, live file/folder/image preview drawer (`Ctrl+P`), and frecency ranking.
- **Built-in GitHub Auto-Updater**: Checks `https://github.com/lilimokaasan/KoiFind/releases/latest` automatically (or from Settings / System Tray → **Check for Updates**), streams updates with SHA-256 & PE header verification, and atomically swaps/restarts `KoiFind.exe`.

## Shortcuts

| Shortcut | Action |
|---|---|
| `Ctrl × 2` | Toggle KoiFind anywhere (configurable) |
| `Ctrl + V` | Paste file (`CF_HDROP`) or path to locate & copy its path |
| `Enter` | Open selected item (configurable to Copy Path or Reveal) |
| `Ctrl + Enter` | Reveal in Windows Explorer |
| `Ctrl + Shift + C` | Copy full path |
| `Ctrl + C` | Copy file object (`CF_HDROP`) to clipboard |
| `Ctrl + P` | Toggle split preview drawer |
| `Ctrl + M` / Right-Click | Open full action popover |
| `Esc` | Dismiss popover / locator / query / hide window |

## Search Syntax

- Multi-word `AND`: `koimoe css`
- Exact phrase: `"sakura diary"`
- Exclude terms: `!node_modules` or `-temp`
- Extension filter: `ext:png` or `ext:jpg;png;webp`
- Folders / files only: `folder:` / `file:`
- Drive / path filter: `d:` or `path:koimoe` or `src\app`
- Wildcards: `*.mp4`, `vrc*`
- Size / date: `size:>10mb`, `dm:today`, `dm:week`

## Build & Release

```powershell
# Build v1.0.0 and generate KoiFind.exe.sha256
.\build.ps1 -Version "v1.0.0"

# Run KoiFind
.\KoiFind.exe
```

When publishing a new GitHub Release (`vX.Y.Z`), attach both `KoiFind.exe` and `KoiFind.exe.sha256` to the release so installed clients can verify SHA-256 integrity before updating automatically.
