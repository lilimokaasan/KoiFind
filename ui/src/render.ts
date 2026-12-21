import { ItemMeta, PreviewPayload, SearchResult, iconURL, previewImageURL } from "./api";

export function escapeHtml(str: string): string {
  return str
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#39;");
}

export function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let val = bytes;
  let u = 0;
  while (val >= 1024 && u < units.length - 1) {
    val /= 1024;
    u++;
  }
  return u === 0 ? `${val} B` : `${val.toFixed(val >= 10 ? 1 : 2)} ${units[u]}`;
}

export function formatModTime(nano: number): string {
  if (!nano) return "";
  const ms = Math.floor(nano / 1_000_000);
  const diffSec = Math.floor((Date.now() - ms) / 1000);
  if (diffSec < 60 && diffSec >= 0) return "just now";
  if (diffSec < 3600 && diffSec >= 0) return `${Math.floor(diffSec / 60)}m ago`;
  if (diffSec < 86400 && diffSec >= 0) return `${Math.floor(diffSec / 3600)}h ago`;
  const d = new Date(ms);
  const yyyy = d.getFullYear();
  const mm = String(d.getMonth() + 1).padStart(2, "0");
  const dd = String(d.getDate()).padStart(2, "0");
  return `${yyyy}-${mm}-${dd}`;
}

export function renderHighlighted(text: string, spans?: [number, number][]): string {
  if (!spans || spans.length === 0) {
    return escapeHtml(text);
  }
  let out = "";
  let cursor = 0;
  for (const [start, end] of spans) {
    const s = Math.max(cursor, Math.min(start, text.length));
    const e = Math.max(s, Math.min(end, text.length));
    if (s > cursor) {
      out += escapeHtml(text.slice(cursor, s));
    }
    if (e > s) {
      out += `<mark>${escapeHtml(text.slice(s, e))}</mark>`;
    }
    cursor = e;
  }
  if (cursor < text.length) {
    out += escapeHtml(text.slice(cursor));
  }
  return out;
}

export function truncateParentMiddle(parentDir: string, maxChars = 64): string {
  if (parentDir.length <= maxChars) return parentDir;
  const keepLeft = Math.floor(maxChars * 0.44);
  const keepRight = maxChars - keepLeft - 3;
  return `${parentDir.slice(0, keepLeft)}...${parentDir.slice(parentDir.length - keepRight)}`;
}

export function renderResultRow(r: SearchResult, idx: number, selected: boolean): string {
  const icon = iconURL(r.path, r.ext, r.isDir);
  const nameHtml = renderHighlighted(r.name, r.nameSpans);
  const parentDisplay = r.parentSpans && r.parentSpans.length > 0
    ? renderHighlighted(r.parentDir, r.parentSpans)
    : escapeHtml(truncateParentMiddle(r.parentDir));
  const sizeStr = r.isDir ? "Folder" : formatBytes(r.size);
  const timeStr = formatModTime(r.modTime);

  return `
    <div class="result-row${selected ? " is-selected" : ""}" style="--row-i:${idx}" data-idx="${idx}" data-path="${escapeHtml(r.path)}" role="option" aria-selected="${selected}">
      <img class="result-icon" src="${escapeHtml(icon)}" alt="" loading="lazy" />
      <div class="result-text">
        <div class="result-name" title="${escapeHtml(r.name)}">${nameHtml}</div>
        <div class="result-parent" title="${escapeHtml(r.path)}">${parentDisplay}</div>
      </div>
      <div class="result-right">
        <div class="result-meta">
          <div>${escapeHtml(sizeStr)}</div>
          ${timeStr ? `<div>${escapeHtml(timeStr)}</div>` : ""}
        </div>
        <div class="row-actions">
          <button type="button" class="mini-action" data-row-action="copy-path" data-idx="${idx}" title="Copy Full Path (Ctrl+Shift+C)">Copy Path</button>
          <button type="button" class="mini-action" data-row-action="reveal" data-idx="${idx}" title="Reveal in Explorer (Ctrl+Enter)">Reveal</button>
          <button type="button" class="mini-action" data-row-action="menu" data-idx="${idx}" title="More Actions (Ctrl+M)">⋯</button>
        </div>
      </div>
    </div>`;
}

export function renderLocatorCard(items: ItemMeta[], sameNameMatches: SearchResult[]): string {
  if (items.length === 0) return "";
  const primary = items[0];
  const allPaths = items.map((i) => i.path);
  const icon = iconURL(primary.path, primary.ext, primary.isDir);
  const multiLabel = items.length > 1 ? ` · +${items.length - 1} more` : "";

  const copiesHtml =
    sameNameMatches.length > 0
      ? `
      <div class="locator-copies">
        <div class="locator-copies-title">Other copies on this PC (${sameNameMatches.length})</div>
        ${sameNameMatches
          .slice(0, 6)
          .map(
            (m) => `
          <div class="copy-hit" data-copy-hit="${escapeHtml(m.path)}" title="Click to copy path">
            <span class="copy-hit-path">${escapeHtml(m.path)}</span>
            <span class="btn-sakura-ghost" style="padding:2px 8px;font-size:10.5px;">Copy</span>
          </div>`
          )
          .join("")}
      </div>`
      : "";

  return `
    <section class="locator-card" aria-label="Located File">
      <div class="locator-head">
        <span class="locator-kicker">✦ Located File${escapeHtml(multiLabel)}</span>
        <button type="button" class="locator-dismiss" data-locator-dismiss>Dismiss ×</button>
      </div>
      <div class="locator-item">
        <img class="locator-icon" src="${escapeHtml(icon)}" alt="" />
        <div class="locator-meta">
          <div class="locator-name-row">
            <span class="locator-name">${escapeHtml(primary.name)}</span>
            <span class="locator-stats">${escapeHtml(primary.isDir ? "Folder" : formatBytes(primary.size))}${primary.modTime ? ` · ${escapeHtml(formatModTime(primary.modTime))}` : ""}</span>
          </div>
          <div class="locator-path">${escapeHtml(allPaths.join("\n"))}</div>
          <div class="locator-actions">
            <button type="button" class="btn-sakura-primary" data-locator-action="copy-path">
              ${items.length > 1 ? "Copy All Paths" : "Copy Path"}
            </button>
            <button type="button" class="btn-sakura-ghost" data-locator-action="copy-folder">Copy Folder</button>
            <button type="button" class="btn-sakura-ghost" data-locator-action="reveal">Reveal in Explorer</button>
            <button type="button" class="btn-sakura-ghost" data-locator-action="open">Open</button>
          </div>
        </div>
      </div>
      ${copiesHtml}
    </section>`;
}

export function renderPreviewDrawer(payload: PreviewPayload | null, loading: boolean): string {
  if (loading) {
    return `<aside class="preview-drawer"><div class="empty-state">Loading preview...</div></aside>`;
  }
  if (!payload) {
    return `<aside class="preview-drawer"><div class="empty-state">Select a result to preview</div></aside>`;
  }

  let bodyHtml = "";
  if (payload.kind === "image") {
    bodyHtml = `
      <div class="preview-media">
        <img src="${escapeHtml(previewImageURL(payload.path))}" alt="${escapeHtml(payload.name)}" />
      </div>`;
  } else if (payload.kind === "text") {
    bodyHtml = `<pre class="preview-code">${escapeHtml(payload.text || "(empty file)")}${payload.truncated ? "\n\n… (truncated at 8 KB)" : ""}</pre>`;
  } else if (payload.kind === "folder") {
    const items = payload.children ?? [];
    bodyHtml =
      items.length > 0
        ? `<ul class="preview-folder-list">${items
            .map(
              (c) => `<li><span>${c.isDir ? "📁 " : "📄 "}${escapeHtml(c.name)}</span><span>${c.isDir ? "" : escapeHtml(formatBytes(c.size))}</span></li>`
            )
            .join("")}</ul>`
        : `<div class="preview-media" style="height:80px;font-size:12px;color:var(--muted);">Empty folder</div>`;
  } else {
    bodyHtml = `
      <div class="preview-media" style="height:90px;">
        <img src="${escapeHtml(iconURL(payload.path, payload.ext, payload.isDir))}" alt="" style="width:42px;height:42px;" />
      </div>`;
  }

  return `
    <aside class="preview-drawer" aria-label="File Preview">
      ${bodyHtml}
      <div class="preview-info">
        <strong>${escapeHtml(payload.name)}</strong>
        <div>${escapeHtml(payload.isDir ? "Folder" : formatBytes(payload.size))} · ${escapeHtml(formatModTime(payload.modTime) || "—")}</div>
      </div>
      <div class="preview-fullpath">${escapeHtml(payload.path)}</div>
      <div style="display:flex;gap:6px;flex-wrap:wrap;">
        <button type="button" class="btn-sakura-primary" style="padding:5px 12px;font-size:11.5px;" data-preview-copy="${escapeHtml(payload.path)}">Copy Path</button>
        <button type="button" class="btn-sakura-ghost" style="padding:4px 10px;font-size:11.5px;" data-preview-reveal="${escapeHtml(payload.path)}">Reveal</button>
      </div>
    </aside>`;
}
