import "./styles/koimoe.css";
import {
  AppConfig,
  IndexStats,
  ItemMeta,
  PreviewPayload,
  SearchResult,
  ThemeId,
  UpdateStatus,
  checkUpdates,
  executeAction,
  fetchConfig,
  fetchPreview,
  fetchStatus,
  fetchUpdateStatus,
  hideWindow,
  installService,
  installUpdate,
  locatePaths,
  readClipboard,
  rebuildIndex,
  resizeWindow,
  saveConfig,
  searchFiles,
  setWindowPinned,
  startWindowDrag,
  subscribeEvents,
  uninstallService,
} from "./api";
import {
  closeIconSvg,
  gearIconSvg,
  pasteIconSvg,
  pinIconSvg,
  previewIconSvg,
  sakuraLogoSvg,
  themeMoonSvg,
  themeSunSvg,
} from "./icons";
import { escapeHtml, renderLocatorCard, renderPreviewDrawer, renderResultRow } from "./render";

declare global {
  interface Window {
    __koifindPostDrop?: (files: FileList) => boolean;
    __koifindOnFileDrop?: (paths: string[]) => void;
    __koifindOnShow?: (source?: string) => void;
    __koifindOnHide?: () => void;
    __koifindResetShell?: () => void;
    __koifindOpenUpdates?: () => void;
    __koifindOnEscape?: () => void;
    chrome?: {
      webview?: unknown;
    };
  }
}

const CATEGORIES = [
  { id: "all", label: "All" },
  { id: "folders", label: "Folders" },
  { id: "images", label: "Images" },
  { id: "docs", label: "Docs" },
  { id: "code", label: "Code" },
  { id: "videos", label: "Videos" },
  { id: "apps", label: "Apps" },
];

interface AppState {
  query: string;
  category: string;
  results: SearchResult[];
  recent: SearchResult[];
  totalMatched: number;
  elapsedMs: number;
  selectedIdx: number;
  showPreview: boolean;
  previewPayload: PreviewPayload | null;
  previewLoading: boolean;
  showSettings: boolean;
  locatedItems: ItemMeta[];
  sameNameMatches: SearchResult[];
  stats: IndexStats | null;
  config: AppConfig | null;
  availableDrives: string[];
  popover: { x: number; y: number; path: string } | null;
  isDraggingFile: boolean;
  updateStatus: UpdateStatus | null;
  updateBannerDismissed: boolean;
}

const state: AppState = {
  query: "",
  category: "all",
  results: [],
  recent: [],
  totalMatched: 0,
  elapsedMs: 0,
  selectedIdx: 0,
  showPreview: false,
  previewPayload: null,
  previewLoading: false,
  showSettings: false,
  locatedItems: [],
  sameNameMatches: [],
  stats: null,
  config: null,
  availableDrives: ["C:"],
  popover: null,
  isDraggingFile: false,
  updateStatus: null,
  updateBannerDismissed: false,
};

const isWebView2 = Boolean(window.chrome && window.chrome.webview);
if (!isWebView2) {
  document.body.classList.add("web-preview-mode");
}

const appRoot = document.getElementById("app")!;
appRoot.innerHTML = `
  <div class="koifind-shell" id="shell">
    <div class="koifind-topline"></div>
    <div class="sakura-petal-layer" id="petalLayer" hidden></div>

    <header class="search-header" id="dragHeader">
      <div class="brand-emblem" id="brandEmblem" title="KoiFind · Drag to move">
        ${sakuraLogoSvg}
      </div>
      <div class="search-input-wrap">
        <input
          id="searchInput"
          class="search-input"
          type="text"
          autocomplete="off"
          spellcheck="false"
          placeholder="Search files, folders, ext:png, or Ctrl+V a file to find its path..."
          aria-label="Search files"
          autofocus
        />
        <button id="clearBtn" class="input-clear-btn" type="button" title="Clear (Esc)" hidden>
          ${closeIconSvg}
        </button>
      </div>
      <div class="header-tools">
        <button id="pasteBtn" class="tool-btn" type="button" title="Paste File / Path from Clipboard (Ctrl+V)">${pasteIconSvg}</button>
        <button id="previewBtn" class="tool-btn" type="button" title="Toggle Preview (Ctrl+P)">${previewIconSvg}</button>
        <button id="pinBtn" class="tool-btn" type="button" title="Pin Window">${pinIconSvg}</button>
        <button id="themeBtn" class="tool-btn" type="button" title="Switch Sakura Light / Night">${themeMoonSvg}</button>
        <button id="settingsBtn" class="tool-btn" type="button" title="Settings">${gearIconSvg}</button>
      </div>
    </header>

    <div class="filter-bar" id="filterBar">
      <div class="category-pills" id="categoryPills"></div>
      <div class="status-pill" id="statusPill">
        <span class="status-dot"></span>
        <span>Ready</span>
      </div>
    </div>

    <div id="updateBannerSlot"></div>

    <div id="locatorSlot"></div>

    <div id="mainContent"></div>

    <footer class="footer-bar" id="footerBar">
      <div class="footer-keys">
        <span><kbd>Ctrl × 2</kbd> Toggle</span>
        <span><kbd>Ctrl+V</kbd> Paste File</span>
        <span><kbd>Ctrl+Shift+C</kbd> Copy Path</span>
        <span><kbd>Ctrl+Enter</kbd> Reveal</span>
        <span><kbd>Ctrl+P</kbd> Preview</span>
      </div>
      <span id="latencyBadge"></span>
    </footer>

    <div class="drop-overlay" id="dropOverlay">
      <div>🌸 Drop file or folder here</div>
      <div style="font-size:12px;font-weight:500;color:var(--muted);">Locate it immediately and copy its full path</div>
    </div>
  </div>
  <div id="popoverSlot"></div>
  <div id="toastEl" class="sakura-toast" role="status" aria-live="polite"></div>
`;

const shellEl = document.getElementById("shell")!;
const petalLayerEl = document.getElementById("petalLayer")!;
const searchInput = document.getElementById("searchInput") as HTMLInputElement;
const clearBtn = document.getElementById("clearBtn") as HTMLButtonElement;
const pasteBtn = document.getElementById("pasteBtn") as HTMLButtonElement;
const previewBtn = document.getElementById("previewBtn") as HTMLButtonElement;
const pinBtn = document.getElementById("pinBtn") as HTMLButtonElement;
const themeBtn = document.getElementById("themeBtn") as HTMLButtonElement;
const settingsBtn = document.getElementById("settingsBtn") as HTMLButtonElement;
const filterBar = document.getElementById("filterBar")!;
const categoryPills = document.getElementById("categoryPills")!;
const statusPill = document.getElementById("statusPill")!;
const updateBannerSlot = document.getElementById("updateBannerSlot")!;
const locatorSlot = document.getElementById("locatorSlot")!;
const mainContent = document.getElementById("mainContent")!;
const latencyBadge = document.getElementById("latencyBadge")!;
const dropOverlay = document.getElementById("dropOverlay")!;
const popoverSlot = document.getElementById("popoverSlot")!;
const toastEl = document.getElementById("toastEl")!;
const dragHeader = document.getElementById("dragHeader")!;

let toastTimer: number | undefined;
let searchTimer: number | undefined;
let searchAbort: AbortController | null = null;
let previewReqToken = 0;
let lastStatusSig = "";
let lastAutoFilledClipSeq = 0;
let inputEditSeq = 0;

type EffectiveTheme = Exclude<ThemeId, "system">;

const DARK_THEMES = new Set<EffectiveTheme>(["sakura-night", "ocean-night"]);

const THEME_SWATCHES: { id: EffectiveTheme; label: string; dot: string }[] = [
  { id: "sakura-light", label: "Sakura", dot: "linear-gradient(135deg, #ffc4dd, #e674a0)" },
  { id: "soft-blue", label: "Blue", dot: "linear-gradient(135deg, #b8dcff, #4a8ee2)" },
  { id: "soft-yellow", label: "Yellow", dot: "linear-gradient(135deg, #ffe39a, #c98512)" },
  { id: "soft-mint", label: "Mint", dot: "linear-gradient(135deg, #b5f0db, #339e7a)" },
  { id: "soft-lavender", label: "Lavender", dot: "linear-gradient(135deg, #dbc8ff, #825cd6)" },
  { id: "sakura-night", label: "Night", dot: "linear-gradient(135deg, #4b3352, #fb98c0)" },
  { id: "ocean-night", label: "Ocean", dot: "linear-gradient(135deg, #1d2d45, #7cb9f8)" },
];

let lastLightTheme: EffectiveTheme = "sakura-light";

function showToast(msg: string): void {
  toastEl.textContent = msg;
  toastEl.classList.add("is-visible");
  if (toastTimer) window.clearTimeout(toastTimer);
  toastTimer = window.setTimeout(() => {
    toastEl.classList.remove("is-visible");
  }, 1800);
}

function resolveTheme(theme: ThemeId): EffectiveTheme {
  if (theme === "system") {
    return window.matchMedia("(prefers-color-scheme: dark)").matches ? "sakura-night" : "sakura-light";
  }
  return theme;
}

function applyAppearance(): void {
  const cfg = state.config;
  const effective = resolveTheme(cfg?.theme ?? "sakura-light");
  const dark = DARK_THEMES.has(effective);
  if (!dark) {
    lastLightTheme = effective;
  }
  document.body.setAttribute("data-theme", effective);
  document.body.setAttribute("data-mode", dark ? "dark" : "light");
  document.body.setAttribute("data-backdrop", cfg?.backdrop ?? "acrylic");
  themeBtn.innerHTML = dark ? themeSunSvg : themeMoonSvg;
  pinBtn.classList.toggle("is-active", Boolean(cfg?.pinned));
  previewBtn.classList.toggle("is-active", state.showPreview);
  settingsBtn.classList.toggle("is-active", state.showSettings);

  const sel = document.getElementById("cfgTheme") as HTMLSelectElement | null;
  if (sel && cfg) sel.value = cfg.theme;
  mainContent.querySelectorAll<HTMLElement>("[data-theme-pick]").forEach((el) => {
    el.classList.toggle("is-active", el.dataset.themePick === (cfg?.theme ?? "sakura-light"));
  });

  if (cfg?.sakuraPetals) {
    if (petalLayerEl.hidden) {
      petalLayerEl.hidden = false;
      if (petalLayerEl.childElementCount === 0) {
        for (let i = 0; i < 14; i++) {
          const p = document.createElement("span");
          p.className = "sakura-petal";
          p.style.left = `${(i * 9 + 3) % 96}%`;
          p.style.setProperty("--dur", `${7 + (i % 5) * 1.4}s`);
          p.style.setProperty("--drift", `${(i % 2 === 0 ? 1 : -1) * (28 + (i % 4) * 14)}px`);
          p.style.animationDelay = `${(i * 0.65) % 6}s`;
          petalLayerEl.appendChild(p);
        }
      }
    }
  } else {
    petalLayerEl.hidden = true;
  }
}

function triggerThemeSpin(): void {
  themeBtn.classList.remove("is-theme-spin");
  void themeBtn.offsetWidth;
  themeBtn.classList.add("is-theme-spin");
  window.setTimeout(() => {
    themeBtn.classList.remove("is-theme-spin");
  }, 360);
}

shellEl.addEventListener("animationend", (e) => {
  if (e.target === shellEl && e.animationName === "shell-enter") {
    shellEl.classList.remove("is-entering");
  }
});

window.matchMedia("(prefers-color-scheme: dark)").addEventListener("change", () => {
  if (state.config?.theme === "system") {
    applyAppearance();
  }
});

function persistQuickSettings(patch: Partial<AppConfig>, toastMsg: string): void {
  if (!state.config) return;
  const nextCfg: AppConfig = {
    ...state.config,
    ...patch,
  };
  state.config = nextCfg;
  applyAppearance();
  void saveConfig(nextCfg)
    .then((res) => {
      state.config = res.config;
      applyAppearance();
      showToast(toastMsg);
    })
    .catch(() => {
      showToast("Failed to save settings");
    });
}

function currentList(): SearchResult[] {
  if (state.query.trim() === "" && state.category === "all") {
    return state.recent;
  }
  return state.results;
}

function renderCategories(): void {
  categoryPills.innerHTML = CATEGORIES.map(
    (c) => `<button type="button" class="cat-pill${state.category === c.id ? " is-active" : ""}" data-cat="${c.id}">${c.label}</button>`
  ).join("");
}

function renderStatus(): void {
  const st = state.stats;
  if (!st) return;
  const busy = st.state === "indexing" || st.state === "loading";
  const count = (st.totalFiles + st.totalDirs).toLocaleString();
  const label = busy
    ? `Indexing ${st.indexingDrive || ""} · ${count}`
    : `${count} items · ${st.backend === "ntfs-service" || st.backend === "ntfs" ? "NTFS" : "Live"}`;
  const sig = `${busy ? "1" : "0"}:${label}`;
  if (sig === lastStatusSig) return;
  lastStatusSig = sig;
  shellEl.classList.toggle("is-indexing", busy);
  statusPill.innerHTML = `<span class="status-dot${busy ? " is-busy" : ""}"></span><span>${escapeHtml(label)}</span>`;
}

function renderUpdateBanner(): void {
  const u = state.updateStatus;
  if (
    !u ||
    state.showSettings ||
    state.updateBannerDismissed ||
    !["available", "downloading", "verifying", "ready", "applying"].includes(u.phase)
  ) {
    updateBannerSlot.innerHTML = "";
    return;
  }

  let msg = "";
  let actionHtml = "";
  let progressHtml = "";
  const pct = Math.max(0, Math.min(100, u.percent ?? 0));

  switch (u.phase) {
    case "available":
      msg = `Update available: <strong>${escapeHtml(u.latestVersion || "new version")}</strong> (current ${escapeHtml(u.currentVersion)})`;
      actionHtml = `<button type="button" class="btn-sakura-primary" style="padding:4px 12px;font-size:11px;" data-update-install>Update Now</button>`;
      break;
    case "downloading":
      msg = `Downloading <strong>${escapeHtml(u.latestVersion || "")}</strong> · ${pct}%`;
      progressHtml = `<div class="update-progress-track"><div class="update-progress-fill" style="width:${pct}%"></div></div>`;
      break;
    case "verifying":
      msg = `Verifying download integrity...`;
      progressHtml = `<div class="update-progress-track"><div class="update-progress-fill" style="width:100%"></div></div>`;
      break;
    case "ready":
      msg = `<strong>${escapeHtml(u.latestVersion || "Update")}</strong> is ready to install`;
      actionHtml = `<button type="button" class="btn-sakura-primary" style="padding:4px 12px;font-size:11px;" data-update-install>Restart &amp; Update</button>`;
      break;
    case "applying":
      msg = `Installing update and restarting KoiFind...`;
      progressHtml = `<div class="update-progress-track"><div class="update-progress-fill" style="width:100%"></div></div>`;
      break;
  }

  const canDismiss = u.phase === "available" || u.phase === "ready";
  updateBannerSlot.innerHTML = `
    <div class="update-banner" role="status">
      <div class="update-banner-row">
        <span class="update-banner-text">${msg}</span>
        <div class="update-banner-actions">
          ${actionHtml}
          ${canDismiss ? `<button type="button" class="locator-dismiss" data-update-dismiss>Later</button>` : ""}
        </div>
      </div>
      ${progressHtml}
    </div>`;
}

function updateSummaryBadgeText(u: UpdateStatus | null): string {
  if (!u) return "Not checked";
  switch (u.phase) {
    case "checking":
      return "Checking GitHub...";
    case "available":
      return `Update available: ${u.latestVersion || "new version"}`;
    case "up-to-date":
      return "Up to date";
    case "downloading":
      return `Downloading ${u.latestVersion || ""} (${u.percent ?? 0}%)`;
    case "verifying":
      return "Verifying SHA-256...";
    case "ready":
      return `Ready to install ${u.latestVersion || ""}`;
    case "applying":
      return "Applying & restarting...";
    case "error":
      return u.error || "Update check failed";
    default:
      return "Not checked yet";
  }
}

function renderLocator(): void {
  locatorSlot.hidden = state.showSettings;
  locatorSlot.innerHTML = renderLocatorCard(state.locatedItems, state.sameNameMatches);
}

function renderPopover(): void {
  if (!state.popover) {
    popoverSlot.innerHTML = "";
    return;
  }
  const { x, y, path } = state.popover;
  const left = Math.min(x, window.innerWidth - 224);
  const top = Math.min(y, window.innerHeight - 290);
  const items = [
    { act: "open", label: "Open", key: "Enter" },
    { act: "reveal", label: "Reveal in Explorer", key: "Ctrl+Enter" },
    { act: "copy-path", label: "Copy Full Path", key: "Ctrl+Shift+C" },
    { act: "copy-quoted-path", label: "Copy Quoted Path", key: "" },
    { act: "copy-folder", label: "Copy Folder Path", key: "" },
    { act: "copy-name", label: "Copy File Name", key: "" },
    { act: "copy-files", label: "Copy File to Clipboard", key: "Ctrl+C" },
    { act: "terminal", label: "Open Terminal Here", key: "" },
    { act: "properties", label: "Properties", key: "" },
  ];
  popoverSlot.innerHTML = `
    <div class="action-popover" style="left:${Math.max(8, left)}px;top:${Math.max(8, top)}px;" data-popover-path="${escapeHtml(path)}">
      ${items
        .map(
          (it) => `<button type="button" class="popover-item" data-popover-act="${it.act}"><span>${it.label}</span>${it.key ? `<kbd>${it.key}</kbd>` : ""}</button>`
        )
        .join("")}
    </div>`;
}

function updateSelectionDOM(): void {
  const rows = mainContent.querySelectorAll<HTMLElement>(".result-row");
  rows.forEach((row) => {
    const idx = Number(row.dataset.idx);
    const active = idx === state.selectedIdx;
    row.classList.toggle("is-selected", active);
    row.setAttribute("aria-selected", active ? "true" : "false");
  });
  mainContent.querySelector(".result-row.is-selected")?.scrollIntoView({ block: "nearest" });
}

function updatePreviewDrawerDOM(isOpening = false): void {
  if (state.showSettings) return;
  const body = mainContent.querySelector(".main-body");
  if (!body) {
    renderMain();
    return;
  }
  const existing = body.querySelector(".preview-drawer");
  if (!state.showPreview) {
    existing?.remove();
    return;
  }
  const tmp = document.createElement("div");
  tmp.innerHTML = renderPreviewDrawer(state.previewPayload, state.previewLoading);
  const nextDrawer = tmp.firstElementChild as HTMLElement | null;
  if (!nextDrawer) return;
  if (isOpening) {
    nextDrawer.classList.add("is-opening");
  }
  if (existing) {
    existing.replaceWith(nextDrawer);
  } else {
    body.appendChild(nextDrawer);
  }
}

function renderMain(animateRows = false): void {
  clearBtn.hidden = state.query === "";
  filterBar.hidden = state.showSettings;

  if (state.showSettings) {
    renderSettings();
    return;
  }

  const list = currentList();
  const isShowingRecent = state.query.trim() === "" && state.category === "all";

  if (state.query.trim() !== "" || state.category !== "all") {
    latencyBadge.textContent = `${state.totalMatched.toLocaleString()} matches · ${state.elapsedMs.toFixed(1)}ms`;
  } else if (list.length > 0) {
    latencyBadge.textContent = `${list.length} recent`;
  } else {
    latencyBadge.textContent = "";
  }

  if (isShowingRecent && list.length === 0) {
    mainContent.innerHTML = `
      <div class="tips-strip">
        <div class="tips-list">
          <span class="tip-chip"><kbd>Ctrl+V</kbd> Paste a file to locate &amp; copy path</span>
          <span class="tip-chip"><kbd>ext:png</kbd> Filter by extension</span>
          <span class="tip-chip"><kbd>folder:</kbd> Folders only</span>
          <span class="tip-chip"><kbd>size:&gt;10mb</kbd> Large files</span>
        </div>
      </div>`;
    return;
  }

  if (!isShowingRecent && list.length === 0) {
    mainContent.innerHTML = `
      <div class="main-body">
        <div class="results-pane">
          <div class="empty-state">No files matched "${escapeHtml(state.query)}". Try a broader keyword or clear filters.</div>
        </div>
      </div>`;
    return;
  }

  const rowsHtml = `
    ${isShowingRecent ? `<div class="section-label">Recent &amp; Frequent</div>` : ""}
    ${list.map((r, i) => renderResultRow(r, i, i === state.selectedIdx)).join("")}`;

  mainContent.innerHTML = `
    <div class="main-body">
      <div class="results-pane${animateRows ? " is-animated" : ""}" id="resultsPane" role="listbox">
        ${rowsHtml}
      </div>
      ${state.showPreview ? renderPreviewDrawer(state.previewPayload, state.previewLoading) : ""}
    </div>`;
}

function renderSettings(): void {
  const cfg = state.config;
  const st = state.stats;
  if (!cfg) {
    mainContent.innerHTML = `<div class="empty-state">Loading settings...</div>`;
    return;
  }

  const serviceBadge = st?.serviceRunning
    ? `<span class="stat-badge">Service: <strong>Running (NTFS Instant)</strong></span>`
    : st?.serviceInstalled
      ? `<span class="stat-badge">Service: <strong>Installed (Stopped)</strong></span>`
      : `<span class="stat-badge">Service: <strong>Zero-Admin Mode</strong></span>`;

  mainContent.innerHTML = `
    <section class="settings-pane" aria-label="Settings">
      <div class="settings-header">
        <h2>KoiFind Studio Settings</h2>
        <div class="settings-header-right">
          <span class="settings-autosave-hint">Appearance &amp; Hotkey save automatically</span>
          <button type="button" class="btn-sakura-ghost" id="closeSettingsBtn">Back to Search</button>
        </div>
      </div>

      <div class="settings-grid">
        <div class="settings-card">
          <h3>Double-Tap Hotkey</h3>
          <label class="field-row">
            <span>Trigger Key</span>
            <select id="cfgTriggerKey">
              <option value="ctrl" ${cfg.triggerKey === "ctrl" ? "selected" : ""}>Either Ctrl (Ctrl × 2)</option>
              <option value="lctrl" ${cfg.triggerKey === "lctrl" ? "selected" : ""}>Left Ctrl × 2</option>
              <option value="rctrl" ${cfg.triggerKey === "rctrl" ? "selected" : ""}>Right Ctrl × 2</option>
              <option value="alt" ${cfg.triggerKey === "alt" ? "selected" : ""}>Alt × 2</option>
              <option value="shift" ${cfg.triggerKey === "shift" ? "selected" : ""}>Shift × 2</option>
              <option value="off" ${cfg.triggerKey === "off" ? "selected" : ""}>Disabled</option>
            </select>
          </label>
          <label class="field-row">
            <span>Tap Interval (ms)</span>
            <input id="cfgDoubleTapMs" type="number" min="180" max="700" step="20" value="${cfg.doubleTapMs}" style="width:88px;" />
          </label>
          <label class="field-row">
            <span>Fallback Shortcut</span>
            <select id="cfgFallback">
              <option value="Alt+Space" ${cfg.fallbackHotkey === "Alt+Space" ? "selected" : ""}>Alt + Space</option>
              <option value="Ctrl+Space" ${cfg.fallbackHotkey === "Ctrl+Space" ? "selected" : ""}>Ctrl + Space</option>
              <option value="Win+Shift+F" ${cfg.fallbackHotkey === "Win+Shift+F" ? "selected" : ""}>Win + Shift + F</option>
              <option value="off" ${cfg.fallbackHotkey === "off" ? "selected" : ""}>Disabled</option>
            </select>
          </label>
        </div>

        <div class="settings-card">
          <h3>Appearance &amp; Behavior</h3>
          <label class="field-row">
            <span>Theme</span>
            <select id="cfgTheme">
              <option value="sakura-light" ${cfg.theme === "sakura-light" ? "selected" : ""}>Sakura Light Glass</option>
              <option value="soft-blue" ${cfg.theme === "soft-blue" ? "selected" : ""}>Soft Blue Glass</option>
              <option value="soft-yellow" ${cfg.theme === "soft-yellow" ? "selected" : ""}>Soft Yellow Glass</option>
              <option value="soft-mint" ${cfg.theme === "soft-mint" ? "selected" : ""}>Soft Mint Glass</option>
              <option value="soft-lavender" ${cfg.theme === "soft-lavender" ? "selected" : ""}>Soft Lavender Glass</option>
              <option value="sakura-night" ${cfg.theme === "sakura-night" ? "selected" : ""}>Sakura Night Glass</option>
              <option value="ocean-night" ${cfg.theme === "ocean-night" ? "selected" : ""}>Ocean Night Glass</option>
              <option value="system" ${cfg.theme === "system" ? "selected" : ""}>Follow Windows</option>
            </select>
          </label>
          <div class="theme-swatches" role="group" aria-label="Quick Theme Swatches">
            ${THEME_SWATCHES.map(
              (sw) => `<button type="button" class="theme-swatch${cfg.theme === sw.id ? " is-active" : ""}" data-theme-pick="${sw.id}" title="${sw.label}"><span class="theme-swatch-dot" style="background:${sw.dot};"></span><span>${sw.label}</span></button>`
            ).join("")}
          </div>
          <label class="field-row">
            <span>Window Backdrop</span>
            <select id="cfgBackdrop">
              <option value="acrylic" ${cfg.backdrop === "acrylic" ? "selected" : ""}>Win11 Acrylic Blur</option>
              <option value="glass" ${cfg.backdrop === "glass" ? "selected" : ""}>Frosted Sakura Glass</option>
            </select>
          </label>
          <label class="field-row">
            <span>Default Enter Action</span>
            <select id="cfgEnterAction">
              <option value="open" ${cfg.enterAction === "open" ? "selected" : ""}>Open File / Folder</option>
              <option value="copy-path" ${cfg.enterAction === "copy-path" ? "selected" : ""}>Copy Full Path</option>
              <option value="reveal" ${cfg.enterAction === "reveal" ? "selected" : ""}>Reveal in Explorer</option>
            </select>
          </label>
          <div style="display:flex;gap:12px;flex-wrap:wrap;">
            <label class="check-pill"><input id="cfgPetals" type="checkbox" ${cfg.sakuraPetals ? "checked" : ""} /> Sakura Petals</label>
            <label class="check-pill"><input id="cfgAutoStart" type="checkbox" ${cfg.startWithWindows ? "checked" : ""} /> Start with Windows</label>
            <label class="check-pill"><input id="cfgAutoPaste" type="checkbox" ${cfg.autoPasteClipboard ? "checked" : ""} /> Auto-fill Clipboard on Open</label>
          </div>
        </div>

        <div class="settings-card is-wide">
          <h3>File Index Engine</h3>
          <div class="index-stat-row">
            <span class="stat-badge">Files: <strong>${(st?.totalFiles ?? 0).toLocaleString()}</strong></span>
            <span class="stat-badge">Folders: <strong>${(st?.totalDirs ?? 0).toLocaleString()}</strong></span>
            <span class="stat-badge">Backend: <strong>${escapeHtml(st?.backend ?? "walker")}</strong></span>
            ${serviceBadge}
          </div>
          <div class="field-row" style="align-items:flex-start;flex-direction:column;gap:6px;">
            <span>Indexed Drives</span>
            <div class="drive-checks">
              ${state.availableDrives
                .map(
                  (d) =>
                    `<label class="check-pill"><input type="checkbox" class="cfg-drive" value="${escapeHtml(d)}" ${cfg.drives.includes(d) ? "checked" : ""} /> ${escapeHtml(d)}</label>`
                )
                .join("")}
            </div>
          </div>
          <div style="display:flex;gap:12px;flex-wrap:wrap;">
            <label class="check-pill"><input id="cfgHidden" type="checkbox" ${cfg.includeHidden ? "checked" : ""} /> Include Hidden Files</label>
            <label class="check-pill"><input id="cfgSystem" type="checkbox" ${cfg.includeSystem ? "checked" : ""} /> Include System Files</label>
          </div>
          <label style="display:flex;flex-direction:column;gap:5px;font-size:12px;">
            <span>Excluded Folders (one per line)</span>
            <textarea id="cfgExcludes" class="field-textarea">${escapeHtml(cfg.excludeDirs.join("\n"))}</textarea>
          </label>
          <div style="display:flex;gap:8px;flex-wrap:wrap;align-items:center;">
            <button type="button" class="btn-sakura-primary" id="saveSettingsBtn">Save Index Settings</button>
            <button type="button" class="btn-sakura-ghost" id="rebuildBtn">Rebuild Index</button>
            ${
              st?.serviceInstalled
                ? `<button type="button" class="btn-sakura-ghost" id="uninstallSvcBtn">Uninstall NTFS Service</button>`
                : `<button type="button" class="btn-sakura-ghost" id="installSvcBtn">Enable NTFS Instant Service (UAC)</button>`
            }
          </div>
        </div>

        <div class="settings-card is-wide">
          <h3>Updates (GitHub Releases)</h3>
          <div class="index-stat-row">
            <span class="stat-badge">Current: <strong>${escapeHtml(state.updateStatus?.currentVersion ?? "v1.0.0")}</strong></span>
            <span class="stat-badge">Repo: <strong>${escapeHtml(state.updateStatus?.repo ?? "lilimokaasan/KoiFind")}</strong></span>
            <span class="stat-badge">Status: <strong>${escapeHtml(updateSummaryBadgeText(state.updateStatus))}</strong></span>
          </div>
          ${
            state.updateStatus && (state.updateStatus.phase === "downloading" || state.updateStatus.phase === "verifying")
              ? `<div class="update-progress-track"><div class="update-progress-fill" style="width:${Math.max(0, Math.min(100, state.updateStatus.percent ?? 0))}%"></div></div>`
              : ""
          }
          ${
            state.updateStatus?.releaseNotes && (state.updateStatus.updateAvailable || state.updateStatus.phase === "ready")
              ? `<pre class="update-notes">${escapeHtml(state.updateStatus.releaseNotes)}</pre>`
              : ""
          }
          <div style="display:flex;gap:12px;flex-wrap:wrap;">
            <label class="check-pill"><input id="cfgAutoCheck" type="checkbox" ${cfg.autoCheckUpdates ? "checked" : ""} /> Auto-check Updates</label>
            <label class="check-pill"><input id="cfgAutoInstall" type="checkbox" ${cfg.autoInstallUpdates ? "checked" : ""} /> Auto-download &amp; Install</label>
          </div>
          <div style="display:flex;gap:8px;flex-wrap:wrap;align-items:center;">
            <button type="button" class="btn-sakura-ghost" id="checkUpdateBtn" ${state.updateStatus?.phase === "checking" || state.updateStatus?.phase === "downloading" ? "disabled" : ""}>Check for Updates</button>
            ${
              state.updateStatus && (state.updateStatus.updateAvailable || state.updateStatus.phase === "ready")
                ? `<button type="button" class="btn-sakura-primary" id="installUpdateBtn">${state.updateStatus.phase === "ready" ? "Restart &amp; Apply Update" : "Download &amp; Update Now"}</button>`
                : ""
            }
          </div>
        </div>
      </div>
    </section>`;
}

function updateAll(animateRows = false): void {
  applyAppearance();
  renderCategories();
  renderStatus();
  renderUpdateBanner();
  renderLocator();
  renderMain(animateRows);
  renderPopover();
}

async function runSearch(): Promise<void> {
  if (searchAbort) searchAbort.abort();
  searchAbort = new AbortController();
  try {
    const res = await searchFiles(state.query, state.category, state.config?.maxResults ?? 80, searchAbort.signal);
    state.results = res.results ?? [];
    state.recent = res.recent ?? state.recent;
    state.totalMatched = res.totalMatched ?? 0;
    state.elapsedMs = res.elapsedMs ?? 0;
    state.selectedIdx = 0;
    renderMain(true);
    if (state.showPreview) {
      void refreshPreviewForSelected();
    }
  } catch (err) {
    if ((err as Error).name !== "AbortError") {
      // ignore transient errors
    }
  }
}

function scheduleSearch(): void {
  if (searchTimer) window.clearTimeout(searchTimer);
  searchTimer = window.setTimeout(() => {
    void runSearch();
  }, 30);
}

async function refreshPreviewForSelected(isOpening = false): Promise<void> {
  if (!state.showPreview) return;
  const list = currentList();
  const target = list[state.selectedIdx];
  if (!target) {
    state.previewPayload = null;
    state.previewLoading = false;
    updatePreviewDrawerDOM(isOpening);
    return;
  }
  const tok = ++previewReqToken;
  state.previewLoading = true;
  updatePreviewDrawerDOM(isOpening);
  try {
    const payload = await fetchPreview(target.path);
    if (tok !== previewReqToken) return;
    state.previewPayload = payload;
  } catch {
    if (tok !== previewReqToken) return;
    state.previewPayload = null;
  } finally {
    if (tok === previewReqToken) {
      state.previewLoading = false;
      updatePreviewDrawerDOM(false);
    }
  }
}

async function doAction(action: string, path: string, paths?: string[]): Promise<void> {
  const res = await executeAction(action, path, paths);
  if (!res.ok) {
    showToast(res.error || "Action failed");
    return;
  }
  switch (action) {
    case "copy-path":
      showToast(paths && paths.length > 1 ? `Copied ${paths.length} paths!` : "Path copied!");
      break;
    case "copy-quoted-path":
      showToast("Quoted path copied!");
      break;
    case "copy-folder":
      showToast("Folder path copied!");
      break;
    case "copy-name":
      showToast("File name copied!");
      break;
    case "copy-files":
      showToast("File copied to clipboard!");
      break;
  }
}

async function handlePasteFileOrText(fromButton = false): Promise<void> {
  try {
    const clip = await readClipboard();
    if (clip.seq) lastAutoFilledClipSeq = clip.seq;
    if ((clip.kind === "files" || clip.kind === "path_text") && clip.items && clip.items.length > 0) {
      state.locatedItems = clip.items;
      state.sameNameMatches = clip.sameNameMatches ?? [];
      state.showSettings = false;
      state.category = "all";
      state.query = clip.items[0].path;
      searchInput.value = state.query;
      updateAll();
      searchInput.focus();
      searchInput.select();
      void runSearch();
      showToast(`Located ${clip.items[0].name}`);
      return;
    }
    if (clip.kind === "text" && clip.text) {
      if (fromButton) {
        state.query = clip.text.trim();
        searchInput.value = state.query;
      } else {
        const start = searchInput.selectionStart ?? searchInput.value.length;
        const end = searchInput.selectionEnd ?? searchInput.value.length;
        const val = searchInput.value;
        searchInput.value = val.slice(0, start) + clip.text + val.slice(end);
        const pos = start + clip.text.length;
        searchInput.setSelectionRange(pos, pos);
        state.query = searchInput.value;
      }
      scheduleSearch();
      return;
    }
    if (fromButton) {
      showToast("Clipboard has no file or path");
    }
  } catch {
    if (fromButton) showToast("Clipboard unavailable");
  }
}

async function autoFillFromClipboard(): Promise<void> {
  const startEditSeq = inputEditSeq;
  let clip;
  try {
    clip = await readClipboard();
  } catch {
    return;
  }
  if (inputEditSeq !== startEditSeq || !clip || clip.kind === "empty") {
    return;
  }
  if (clip.fromSelf) {
    if (clip.seq) lastAutoFilledClipSeq = clip.seq;
    return;
  }
  if (clip.seq && clip.seq === lastAutoFilledClipSeq) {
    return;
  }
  if (clip.seq) lastAutoFilledClipSeq = clip.seq;

  if ((clip.kind === "files" || clip.kind === "path_text") && clip.items && clip.items.length > 0) {
    state.locatedItems = clip.items;
    state.sameNameMatches = clip.sameNameMatches ?? [];
    state.showSettings = false;
    state.category = "all";
    state.query = clip.items[0].path;
    searchInput.value = state.query;
    updateAll();
    searchInput.focus();
    searchInput.select();
    void runSearch();
    showToast(`Auto-filled ${clip.items[0].name}`);
    return;
  }

  if (clip.kind === "text" && clip.text) {
    const raw = clip.text.trim();
    const lines = raw
      .split(/\r?\n/)
      .map((l) => l.trim())
      .filter(Boolean);
    if (lines.length === 0 || lines.length > 3) {
      return;
    }
    const cleaned = lines.join(" ");
    if (cleaned.length > 240) {
      return;
    }
    state.locatedItems = [];
    state.sameNameMatches = [];
    state.showSettings = false;
    state.category = "all";
    state.query = cleaned;
    searchInput.value = cleaned;
    updateAll();
    searchInput.focus();
    searchInput.select();
    void runSearch();
    showToast("Auto-filled from clipboard");
  }
}

// Native WebView2 & window hooks
window.__koifindOnShow = (source?: string) => {
  state.popover = null;
  shellEl.classList.remove("is-leaving", "is-entering");
  void shellEl.offsetWidth;
  shellEl.classList.add("is-entering");
  searchInput.focus();
  searchInput.select();
  if (source === "hotkey" && state.config?.autoPasteClipboard !== false) {
    void autoFillFromClipboard();
  }
  if (state.query.trim() === "" && state.category === "all") {
    void runSearch();
  }
};

window.__koifindOnHide = () => {
  shellEl.classList.remove("is-entering");
  shellEl.classList.add("is-leaving");
};

window.__koifindResetShell = () => {
  shellEl.classList.remove("is-entering", "is-leaving");
};

window.__koifindOpenUpdates = () => {
  state.showSettings = true;
  state.popover = null;
  void fetchConfig()
    .then((res) => {
      state.config = res.config;
      state.availableDrives = res.availableDrives;
      updateAll();
      return checkUpdates();
    })
    .then((st) => {
      state.updateStatus = st;
      state.updateBannerDismissed = false;
      renderUpdateBanner();
      if (state.showSettings) renderSettings();
    })
    .catch(() => {
      updateAll();
    });
};

window.__koifindOnFileDrop = async (paths: string[]) => {
  state.isDraggingFile = false;
  dropOverlay.classList.remove("is-visible");
  if (!paths || paths.length === 0) return;
  try {
    const loc = await locatePaths(paths);
    if (loc.items && loc.items.length > 0) {
      state.locatedItems = loc.items;
      state.sameNameMatches = loc.sameNameMatches ?? [];
      state.showSettings = false;
      updateAll();
      showToast(`Located ${loc.items[0].name}`);
    } else {
      showToast("Could not locate dropped item on disk");
    }
  } catch {
    showToast("Failed to locate dropped item");
  }
};

window.__koifindOnEscape = () => {
  if (state.popover) {
    state.popover = null;
    renderPopover();
    return;
  }
  if (state.showSettings) {
    state.showSettings = false;
    updateAll(true);
    searchInput.focus();
    return;
  }
  if (state.locatedItems.length > 0) {
    state.locatedItems = [];
    state.sameNameMatches = [];
    renderLocator();
    return;
  }
  if (state.query !== "" || state.category !== "all") {
    state.query = "";
    state.category = "all";
    searchInput.value = "";
    updateAll();
    void runSearch();
    return;
  }
  hideWindow();
};

// Event Wiring
dragHeader.addEventListener("pointerdown", (e) => {
  const target = e.target as HTMLElement;
  if (target.closest("input, button, select, textarea, a")) return;
  if (e.button === 0 && isWebView2) {
    startWindowDrag();
  }
});

searchInput.addEventListener("input", () => {
  inputEditSeq++;
  state.query = searchInput.value;
  if (state.showSettings) {
    state.showSettings = false;
    updateAll();
  } else {
    clearBtn.hidden = state.query === "";
  }
  scheduleSearch();
});

clearBtn.addEventListener("click", () => {
  state.query = "";
  searchInput.value = "";
  searchInput.focus();
  void runSearch();
});

pasteBtn.addEventListener("click", () => {
  void handlePasteFileOrText(true);
});

previewBtn.addEventListener("click", () => {
  state.showPreview = !state.showPreview;
  applyAppearance();
  if (state.showPreview) {
    void refreshPreviewForSelected(true);
  } else {
    updatePreviewDrawerDOM(false);
  }
});

pinBtn.addEventListener("click", async () => {
  if (!state.config) return;
  const next = !state.config.pinned;
  state.config.pinned = next;
  applyAppearance();
  await setWindowPinned(next);
  showToast(next ? "Window pinned" : "Auto-hide enabled");
});

themeBtn.addEventListener("click", async () => {
  if (!state.config) return;
  const cur = resolveTheme(state.config.theme);
  if (DARK_THEMES.has(cur)) {
    state.config.theme = cur === "ocean-night" ? "soft-blue" : lastLightTheme;
  } else {
    state.config.theme = cur === "soft-blue" ? "ocean-night" : "sakura-night";
  }
  triggerThemeSpin();
  applyAppearance();
  try {
    await saveConfig(state.config);
  } catch {
    showToast("Failed to save theme");
  }
});

settingsBtn.addEventListener("click", async () => {
  state.showSettings = !state.showSettings;
  state.popover = null;
  if (state.showSettings) {
    const res = await fetchConfig();
    state.config = res.config;
    state.availableDrives = res.availableDrives;
  }
  updateAll();
});

categoryPills.addEventListener("click", (e) => {
  const btn = (e.target as HTMLElement).closest<HTMLButtonElement>("[data-cat]");
  if (!btn) return;
  state.category = btn.dataset.cat || "all";
  renderCategories();
  void runSearch();
});

updateBannerSlot.addEventListener("click", (e) => {
  const target = e.target as HTMLElement;
  if (target.closest("[data-update-dismiss]")) {
    state.updateBannerDismissed = true;
    renderUpdateBanner();
    return;
  }
  if (target.closest("[data-update-install]")) {
    void installUpdate().then((res) => {
      state.updateStatus = res.status;
      renderUpdateBanner();
      if (state.showSettings) renderSettings();
    });
  }
});

locatorSlot.addEventListener("click", (e) => {
  const target = e.target as HTMLElement;
  if (target.closest("[data-locator-dismiss]")) {
    state.locatedItems = [];
    state.sameNameMatches = [];
    renderLocator();
    return;
  }
  const actBtn = target.closest<HTMLElement>("[data-locator-action]");
  if (actBtn && state.locatedItems.length > 0) {
    const action = actBtn.dataset.locatorAction!;
    const paths = state.locatedItems.map((i) => i.path);
    void doAction(action, paths[0], paths);
    return;
  }
  const copyHit = target.closest<HTMLElement>("[data-copy-hit]");
  if (copyHit) {
    const p = copyHit.dataset.copyHit!;
    void doAction("copy-path", p);
  }
});

mainContent.addEventListener("click", (e) => {
  const target = e.target as HTMLElement;
  state.popover = null;
  renderPopover();

  // Preview buttons
  const prevCopy = target.closest<HTMLElement>("[data-preview-copy]");
  if (prevCopy) {
    void doAction("copy-path", prevCopy.dataset.previewCopy!);
    return;
  }
  const prevRev = target.closest<HTMLElement>("[data-preview-reveal]");
  if (prevRev) {
    void doAction("reveal", prevRev.dataset.previewReveal!);
    return;
  }

  // Row inline actions
  const rowAct = target.closest<HTMLElement>("[data-row-action]");
  if (rowAct) {
    e.stopPropagation();
    const idx = Number(rowAct.dataset.idx);
    const list = currentList();
    const item = list[idx];
    if (!item) return;
    const act = rowAct.dataset.rowAction!;
    if (act === "menu") {
      const rect = rowAct.getBoundingClientRect();
      state.popover = { x: rect.left - 160, y: rect.bottom + 4, path: item.path };
      renderPopover();
    } else {
      void doAction(act, item.path);
    }
    return;
  }

  // Row selection
  const row = target.closest<HTMLElement>(".result-row");
  if (row) {
    state.selectedIdx = Number(row.dataset.idx);
    updateSelectionDOM();
    if (state.showPreview) {
      void refreshPreviewForSelected();
    }
    return;
  }

  // Settings actions
  const swatchBtn = target.closest<HTMLElement>("[data-theme-pick]");
  if (swatchBtn && state.config) {
    const picked = swatchBtn.dataset.themePick as EffectiveTheme;
    const sw = THEME_SWATCHES.find((s) => s.id === picked);
    const sel = document.getElementById("cfgTheme") as HTMLSelectElement | null;
    if (sel) sel.value = picked;
    triggerThemeSpin();
    persistQuickSettings({ theme: picked }, `Theme: ${sw?.label ?? picked}`);
    return;
  }
  if (target.id === "closeSettingsBtn") {
    state.showSettings = false;
    updateAll(true);
    searchInput.focus();
    return;
  }
  if (target.id === "saveSettingsBtn" && state.config) {
    const drives = Array.from(document.querySelectorAll<HTMLInputElement>(".cfg-drive:checked")).map((el) => el.value);
    const excludes = ((document.getElementById("cfgExcludes") as HTMLTextAreaElement)?.value || "")
      .split(/\r?\n/)
      .map((s) => s.trim())
      .filter(Boolean);
    const nextCfg: AppConfig = {
      ...state.config,
      triggerKey: (document.getElementById("cfgTriggerKey") as HTMLSelectElement).value,
      doubleTapMs: Number((document.getElementById("cfgDoubleTapMs") as HTMLInputElement).value) || 380,
      fallbackHotkey: (document.getElementById("cfgFallback") as HTMLSelectElement).value,
      theme: (document.getElementById("cfgTheme") as HTMLSelectElement).value as AppConfig["theme"],
      backdrop: (document.getElementById("cfgBackdrop") as HTMLSelectElement).value as AppConfig["backdrop"],
      enterAction: (document.getElementById("cfgEnterAction") as HTMLSelectElement).value as AppConfig["enterAction"],
      sakuraPetals: (document.getElementById("cfgPetals") as HTMLInputElement).checked,
      startWithWindows: (document.getElementById("cfgAutoStart") as HTMLInputElement).checked,
      autoPasteClipboard: (document.getElementById("cfgAutoPaste") as HTMLInputElement).checked,
      autoCheckUpdates: (document.getElementById("cfgAutoCheck") as HTMLInputElement).checked,
      autoInstallUpdates: (document.getElementById("cfgAutoInstall") as HTMLInputElement).checked,
      includeHidden: (document.getElementById("cfgHidden") as HTMLInputElement).checked,
      includeSystem: (document.getElementById("cfgSystem") as HTMLInputElement).checked,
      drives: drives.length > 0 ? drives : state.config.drives,
      excludeDirs: excludes,
    };
    void saveConfig(nextCfg)
      .then((res) => {
        state.config = res.config;
        applyAppearance();
        showToast("Settings saved!");
      })
      .catch(() => {
        showToast("Failed to save settings");
      });
    return;
  }
  if (target.id === "rebuildBtn") {
    void rebuildIndex().then(() => showToast("Index rebuild started"));
    return;
  }
  if (target.id === "installSvcBtn") {
    showToast("Requesting elevation for NTFS Service...");
    void installService().then((res) => {
      if (res.status) state.stats = res.status;
      renderStatus();
      if (state.showSettings) renderSettings();
      showToast(res.ok ? "NTFS Service enabled!" : res.error || "Service install canceled");
    });
    return;
  }
  if (target.id === "uninstallSvcBtn") {
    void uninstallService().then((res) => {
      if (res.status) state.stats = res.status;
      renderStatus();
      if (state.showSettings) renderSettings();
      showToast(res.ok ? "NTFS Service removed" : res.error || "Service removal canceled");
    });
    return;
  }
  if (target.id === "checkUpdateBtn") {
    showToast("Checking GitHub for updates...");
    void checkUpdates()
      .then((st) => {
        state.updateStatus = st;
        state.updateBannerDismissed = false;
        renderUpdateBanner();
        if (state.showSettings) renderSettings();
        if (st.phase === "available") {
          showToast(`Update ${st.latestVersion} available!`);
        } else if (st.phase === "up-to-date") {
          showToast("KoiFind is up to date");
        } else if (st.phase === "error") {
          showToast(st.error || "Update check failed");
        }
      })
      .catch(() => {
        showToast("Failed to check updates");
      });
    return;
  }
  if (target.id === "installUpdateBtn") {
    showToast("Starting update...");
    void installUpdate()
      .then((res) => {
        state.updateStatus = res.status;
        renderUpdateBanner();
        if (state.showSettings) renderSettings();
      })
      .catch(() => {
        showToast("Failed to start update");
      });
  }
});

mainContent.addEventListener("change", (e) => {
  const target = e.target as HTMLInputElement | HTMLSelectElement;
  if (!state.config || !target.id) return;
  switch (target.id) {
    case "cfgTheme":
      triggerThemeSpin();
      persistQuickSettings({ theme: target.value as AppConfig["theme"] }, "Theme updated");
      break;
    case "cfgBackdrop":
      persistQuickSettings({ backdrop: target.value as AppConfig["backdrop"] }, "Window backdrop updated");
      break;
    case "cfgEnterAction":
      persistQuickSettings({ enterAction: target.value as AppConfig["enterAction"] }, "Default Enter action saved");
      break;
    case "cfgPetals": {
      const checked = (target as HTMLInputElement).checked;
      persistQuickSettings({ sakuraPetals: checked }, checked ? "Sakura petals enabled" : "Sakura petals hidden");
      break;
    }
    case "cfgAutoStart": {
      const checked = (target as HTMLInputElement).checked;
      persistQuickSettings(
        { startWithWindows: checked },
        checked ? "Start with Windows enabled" : "Start with Windows disabled"
      );
      break;
    }
    case "cfgAutoPaste": {
      const checked = (target as HTMLInputElement).checked;
      persistQuickSettings(
        { autoPasteClipboard: checked },
        checked ? "Auto-fill clipboard enabled" : "Auto-fill clipboard disabled"
      );
      break;
    }
    case "cfgAutoCheck": {
      const checked = (target as HTMLInputElement).checked;
      persistQuickSettings(
        { autoCheckUpdates: checked },
        checked ? "Auto-check updates enabled" : "Auto-check updates disabled"
      );
      break;
    }
    case "cfgAutoInstall": {
      const checked = (target as HTMLInputElement).checked;
      persistQuickSettings(
        { autoInstallUpdates: checked },
        checked ? "Auto-download & install enabled" : "Auto-download & install disabled"
      );
      break;
    }
    case "cfgTriggerKey":
    case "cfgDoubleTapMs":
    case "cfgFallback": {
      const triggerKey = (document.getElementById("cfgTriggerKey") as HTMLSelectElement | null)?.value ?? state.config.triggerKey;
      const doubleTapMs =
        Number((document.getElementById("cfgDoubleTapMs") as HTMLInputElement | null)?.value) || state.config.doubleTapMs || 380;
      const fallbackHotkey = (document.getElementById("cfgFallback") as HTMLSelectElement | null)?.value ?? state.config.fallbackHotkey;
      persistQuickSettings({ triggerKey, doubleTapMs, fallbackHotkey }, "Hotkey saved");
      break;
    }
  }
});

mainContent.addEventListener("dblclick", (e) => {
  const row = (e.target as HTMLElement).closest<HTMLElement>(".result-row");
  if (!row) return;
  const idx = Number(row.dataset.idx);
  const item = currentList()[idx];
  if (item) {
    void doAction(state.config?.enterAction || "open", item.path);
  }
});

mainContent.addEventListener("contextmenu", (e) => {
  const row = (e.target as HTMLElement).closest<HTMLElement>(".result-row");
  if (!row) return;
  e.preventDefault();
  const idx = Number(row.dataset.idx);
  state.selectedIdx = idx;
  const item = currentList()[idx];
  if (!item) return;
  state.popover = { x: e.clientX, y: e.clientY, path: item.path };
  updateSelectionDOM();
  renderPopover();
});

popoverSlot.addEventListener("click", (e) => {
  const btn = (e.target as HTMLElement).closest<HTMLElement>("[data-popover-act]");
  const box = (e.target as HTMLElement).closest<HTMLElement>("[data-popover-path]");
  if (!btn || !box) return;
  const act = btn.dataset.popoverAct!;
  const p = box.dataset.popoverPath!;
  state.popover = null;
  renderPopover();
  void doAction(act, p);
});

document.addEventListener("keydown", (e) => {
  if (e.isComposing) return;

  // Intercept Ctrl+V to support CF_HDROP pasted files!
  if ((e.ctrlKey || e.metaKey) && !e.shiftKey && !e.altKey && e.key.toLowerCase() === "v") {
    const activeTag = document.activeElement?.tagName;
    if (activeTag !== "TEXTAREA") {
      e.preventDefault();
      void handlePasteFileOrText(false);
      return;
    }
  }

  if (e.key === "Escape") {
    e.preventDefault();
    window.__koifindOnEscape?.();
    return;
  }

  if (state.showSettings) return;

  const list = currentList();
  const selected = list[state.selectedIdx];

  if (e.key === "ArrowDown") {
    e.preventDefault();
    if (list.length > 0) {
      state.selectedIdx = Math.min(list.length - 1, state.selectedIdx + 1);
      updateSelectionDOM();
      if (state.showPreview) void refreshPreviewForSelected();
    }
    return;
  }

  if (e.key === "ArrowUp") {
    e.preventDefault();
    if (list.length > 0) {
      state.selectedIdx = Math.max(0, state.selectedIdx - 1);
      updateSelectionDOM();
      if (state.showPreview) void refreshPreviewForSelected();
    }
    return;
  }

  if (e.key === "Enter" && selected) {
    e.preventDefault();
    const act = e.ctrlKey ? "reveal" : state.config?.enterAction || "open";
    void doAction(act, selected.path);
    return;
  }

  if (e.ctrlKey && e.shiftKey && e.key.toLowerCase() === "c") {
    if (selected) {
      e.preventDefault();
      void doAction("copy-path", selected.path);
      return;
    }
    if (state.locatedItems.length > 0) {
      e.preventDefault();
      const paths = state.locatedItems.map((i) => i.path);
      void doAction("copy-path", paths[0], paths);
      return;
    }
  }

  if (e.ctrlKey && e.altKey && e.key.toLowerCase() === "c") {
    const targetPath = selected?.path ?? state.locatedItems[0]?.path;
    if (targetPath) {
      e.preventDefault();
      void doAction("copy-folder", targetPath);
      return;
    }
  }

  if (e.ctrlKey && !e.shiftKey && e.key.toLowerCase() === "c" && selected) {
    const hasSelection = (searchInput.selectionEnd ?? 0) > (searchInput.selectionStart ?? 0);
    if (!hasSelection && (document.activeElement !== searchInput || searchInput.value === "")) {
      e.preventDefault();
      void doAction("copy-files", selected.path);
      return;
    }
  }

  if (e.ctrlKey && e.key.toLowerCase() === "p") {
    e.preventDefault();
    previewBtn.click();
    return;
  }

  if (e.ctrlKey && e.key.toLowerCase() === "m" && selected) {
    e.preventDefault();
    const rowEl = document.querySelector(".result-row.is-selected");
    const rect = rowEl?.getBoundingClientRect();
    state.popover = {
      x: rect ? rect.right - 220 : 480,
      y: rect ? rect.bottom + 2 : 180,
      path: selected.path,
    };
    renderPopover();
  }
});

// Drag & Drop handlers
let dragDepth = 0;
window.addEventListener("dragenter", (e) => {
  e.preventDefault();
  dragDepth++;
  state.isDraggingFile = true;
  dropOverlay.classList.add("is-visible");
});
window.addEventListener("dragover", (e) => {
  e.preventDefault();
});
window.addEventListener("dragleave", (e) => {
  e.preventDefault();
  dragDepth = Math.max(0, dragDepth - 1);
  if (dragDepth === 0) {
    state.isDraggingFile = false;
    dropOverlay.classList.remove("is-visible");
  }
});
window.addEventListener("drop", (e) => {
  e.preventDefault();
  dragDepth = 0;
  state.isDraggingFile = false;
  dropOverlay.classList.remove("is-visible");
  const files = e.dataTransfer?.files;
  if (files && files.length > 0 && window.__koifindPostDrop) {
    if (window.__koifindPostDrop(files)) {
      return;
    }
  }
  const text = e.dataTransfer?.getData("text/plain");
  if (text) {
    void locatePaths(text.split(/\r?\n/)).then((loc) => {
      if (loc.items?.length) {
        state.locatedItems = loc.items;
        state.sameNameMatches = loc.sameNameMatches ?? [];
        updateAll();
        showToast(`Located ${loc.items[0].name}`);
      }
    });
  }
});

// Dynamic height sync for WebView2 floating window
if (isWebView2 && typeof ResizeObserver !== "undefined") {
  let resizeTimer: number | undefined;
  const ro = new ResizeObserver(() => {
    if (resizeTimer) window.clearTimeout(resizeTimer);
    resizeTimer = window.setTimeout(() => {
      const h = Math.ceil(shellEl.getBoundingClientRect().height);
      if (h > 0) resizeWindow(h);
    }, 24);
  });
  ro.observe(shellEl);
}

// Initial bootstrap
async function bootstrap(): Promise<void> {
  updateAll();
  try {
    const [cfgRes, st, updSt] = await Promise.all([fetchConfig(), fetchStatus(), fetchUpdateStatus()]);
    state.config = cfgRes.config;
    state.availableDrives = cfgRes.availableDrives;
    state.stats = st;
    state.updateStatus = updSt;
    updateAll();
    await runSearch();
    subscribeEvents(
      (nextSt) => {
        const prevState = state.stats?.state;
        state.stats = nextSt;
        renderStatus();
        if (state.query.trim() !== "" && (prevState !== "ready" && nextSt.state === "ready")) {
          scheduleSearch();
        }
      },
      (nextUpd) => {
        const prevPhase = state.updateStatus?.phase;
        state.updateStatus = nextUpd;
        if (nextUpd.phase === "available" && prevPhase !== "available") {
          state.updateBannerDismissed = false;
        }
        renderUpdateBanner();
        if (state.showSettings) {
          renderSettings();
        }
      }
    );
  } catch {
    // ignore startup race
  }
}

void bootstrap();
