export interface SearchResult {
  path: string;
  name: string;
  parentDir: string;
  ext: string;
  size: number;
  modTime: number;
  isDir: boolean;
  drive: string;
  score: number;
  nameSpans?: [number, number][];
  parentSpans?: [number, number][];
}

export interface SearchResponse {
  query: string;
  category: string;
  totalMatched: number;
  elapsedMs: number;
  results: SearchResult[];
  recent?: SearchResult[];
}

export interface ItemMeta {
  path: string;
  name: string;
  parentDir: string;
  ext: string;
  size: number;
  modTime: number;
  isDir: boolean;
  drive: string;
}

export interface ClipboardResponse {
  kind: "files" | "path_text" | "text" | "empty";
  paths?: string[];
  text?: string;
  items?: ItemMeta[];
  sameNameMatches?: SearchResult[];
  seq?: number;
  fromSelf?: boolean;
}

export interface LocateResponse {
  items: ItemMeta[];
  sameNameMatches?: SearchResult[];
}

export interface IndexStats {
  totalFiles: number;
  totalDirs: number;
  state: "loading" | "indexing" | "ready";
  backend: string;
  indexingDrive: string;
  lastScanMs: number;
  watching: boolean;
  drives: string[];
  serviceInstalled: boolean;
  serviceRunning: boolean;
  elevated: boolean;
  lastError?: string;
}

export type ThemeId =
  | "sakura-light"
  | "sakura-night"
  | "soft-blue"
  | "soft-yellow"
  | "soft-mint"
  | "soft-lavender"
  | "ocean-night"
  | "system";

export interface AppConfig {
  triggerKey: string;
  doubleTapMs: number;
  maxHoldMs: number;
  fallbackHotkey: string;
  drives: string[];
  excludeDirs: string[];
  includeHidden: boolean;
  includeSystem: boolean;
  theme: ThemeId;
  backdrop: "acrylic" | "glass";
  sakuraPetals: boolean;
  enterAction: "open" | "copy-path" | "reveal";
  pinned: boolean;
  startWithWindows: boolean;
  autoPasteClipboard: boolean;
  autoCheckUpdates: boolean;
  autoInstallUpdates: boolean;
  maxResults: number;
}

export interface UpdateStatus {
  currentVersion: string;
  repo: string;
  phase: "idle" | "checking" | "available" | "up-to-date" | "downloading" | "verifying" | "ready" | "applying" | "error";
  latestVersion?: string;
  updateAvailable: boolean;
  releaseName?: string;
  releaseNotes?: string;
  releaseUrl?: string;
  publishedAt?: string;
  assetName?: string;
  assetUrl?: string;
  assetSize?: number;
  checksumUrl?: string;
  bytesDownloaded?: number;
  totalBytes?: number;
  percent?: number;
  checkedAt?: number;
  error?: string;
}

export interface PreviewPayload {
  path: string;
  name: string;
  parentDir: string;
  ext: string;
  size: number;
  modTime: number;
  isDir: boolean;
  kind: "image" | "text" | "folder" | "binary";
  text?: string;
  truncated?: boolean;
  children?: { name: string; path: string; isDir: boolean; size: number }[];
  imageMime?: string;
}

export function getToken(): string {
  const meta = document.querySelector('meta[name="koifind-token"]');
  return meta?.getAttribute("content") ?? "";
}

async function apiFetch<T>(url: string, init?: RequestInit): Promise<T> {
  const headers = new Headers(init?.headers ?? {});
  headers.set("X-KoiFind-Token", getToken());
  if (init?.body && !headers.has("Content-Type")) {
    headers.set("Content-Type", "application/json");
  }
  const resp = await fetch(url, { ...init, headers });
  if (!resp.ok) {
    throw new Error(`HTTP ${resp.status}`);
  }
  return resp.json() as Promise<T>;
}

export function searchFiles(q: string, category: string, limit = 80, signal?: AbortSignal): Promise<SearchResponse> {
  const params = new URLSearchParams({ q, category, limit: String(limit) });
  return apiFetch<SearchResponse>(`/api/search?${params.toString()}`, { signal });
}

export function readClipboard(): Promise<ClipboardResponse> {
  return apiFetch<ClipboardResponse>("/api/clipboard");
}

export function locatePaths(paths: string[]): Promise<LocateResponse> {
  return apiFetch<LocateResponse>("/api/locate", {
    method: "POST",
    body: JSON.stringify({ paths }),
  });
}

export function executeAction(action: string, path: string, paths?: string[]): Promise<{ ok: boolean; copiedText?: string; error?: string }> {
  return apiFetch("/api/action", {
    method: "POST",
    body: JSON.stringify({ action, path, paths }),
  });
}

export function fetchPreview(path: string): Promise<PreviewPayload> {
  const params = new URLSearchParams({ path });
  return apiFetch<PreviewPayload>(`/api/preview?${params.toString()}`);
}

export function fetchStatus(): Promise<IndexStats> {
  return apiFetch<IndexStats>("/api/status");
}

export function fetchConfig(): Promise<{ config: AppConfig; availableDrives: string[] }> {
  return apiFetch("/api/config");
}

export function saveConfig(cfg: AppConfig): Promise<{ ok: boolean; config: AppConfig }> {
  return apiFetch("/api/config", {
    method: "POST",
    body: JSON.stringify(cfg),
  });
}

export function rebuildIndex(): Promise<{ ok: boolean }> {
  return apiFetch("/api/index/rebuild", { method: "POST" });
}

export function installService(): Promise<{ ok: boolean; status?: IndexStats; error?: string }> {
  return apiFetch("/api/service/install", { method: "POST" });
}

export function uninstallService(): Promise<{ ok: boolean; status?: IndexStats; error?: string }> {
  return apiFetch("/api/service/uninstall", { method: "POST" });
}

export function fetchUpdateStatus(): Promise<UpdateStatus> {
  return apiFetch<UpdateStatus>("/api/update/status");
}

export function checkUpdates(): Promise<UpdateStatus> {
  return apiFetch<UpdateStatus>("/api/update/check", { method: "POST" });
}

export function installUpdate(): Promise<{ ok: boolean; status: UpdateStatus }> {
  return apiFetch("/api/update/install", { method: "POST" });
}

export function resizeWindow(height: number): void {
  void apiFetch("/api/window/resize", {
    method: "POST",
    body: JSON.stringify({ height: Math.round(height) }),
  }).catch(() => {});
}

export function hideWindow(): void {
  void apiFetch("/api/window/hide", { method: "POST" }).catch(() => {});
}

export function startWindowDrag(): void {
  void apiFetch("/api/window/drag", { method: "POST" }).catch(() => {});
}

export function setWindowPinned(pinned: boolean): Promise<{ ok: boolean; pinned: boolean }> {
  return apiFetch("/api/window/pin", {
    method: "POST",
    body: JSON.stringify({ pinned }),
  });
}

export function iconURL(path: string, ext: string, isDir: boolean): string {
  const params = new URLSearchParams({
    path,
    ext: ext || "",
    dir: isDir ? "1" : "0",
    token: getToken(),
  });
  return `/api/icon?${params.toString()}`;
}

export function previewImageURL(path: string): string {
  const params = new URLSearchParams({
    path,
    token: getToken(),
  });
  return `/api/preview/image?${params.toString()}`;
}

export function subscribeEvents(
  onStatus: (st: IndexStats) => void,
  onUpdate?: (ust: UpdateStatus) => void
): () => void {
  const es = new EventSource(`/api/events?token=${encodeURIComponent(getToken())}`);
  es.addEventListener("status", (ev) => {
    try {
      const data = JSON.parse((ev as MessageEvent).data) as IndexStats;
      onStatus(data);
    } catch {
      // ignore malformed event
    }
  });
  if (onUpdate) {
    es.addEventListener("update", (ev) => {
      try {
        const data = JSON.parse((ev as MessageEvent).data) as UpdateStatus;
        onUpdate(data);
      } catch {
        // ignore malformed event
      }
    });
  }
  return () => es.close();
}
