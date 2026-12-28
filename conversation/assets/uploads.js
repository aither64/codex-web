import {refreshPolicy} from "./refresh.js?v=1";

// Prefer file items so a clipboard exposing both collections attaches each file once.
export function clipboardFiles(data) {
  const items = Array.from(data?.items || []).filter(item => item.kind === "file")
    .map(item => item.getAsFile()).filter(Boolean);
  return items.length ? items : Array.from(data?.files || []);
}

function clipboardName(sourceName, number) {
  const dot = sourceName.lastIndexOf(".");
  const extension = dot > 0 ? sourceName.slice(dot) : "";
  const originalStem = dot > 0 ? sourceName.slice(0, dot) : sourceName;
  const suffix = `-${number}${extension}`;
  const encoder = new TextEncoder();
  const available = 255 - encoder.encode(suffix).length;
  if (available < 1) throw new Error("Filename is too long to number; shorten it and paste the file again");
  let stem = "", bytes = 0;
  for (const character of originalStem || "file") {
    bytes += encoder.encode(character).length;
    if (bytes > available) break;
    stem += character;
  }
  return stem + suffix;
}

function renamedFile(file, name) {
  return new File([file], name, {type: file.type, lastModified: file.lastModified});
}

const idPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

export function attachmentIDs(value = []) {
  if (!Array.isArray(value) || value.length > 100 ||
      value.some((id) => typeof id !== "string" || !idPattern.test(id)) || new Set(value).size !== value.length) {
    throw new TypeError("Invalid attachment IDs");
  }
  return [...value];
}

export function sameAttachments(left, right) {
  return JSON.stringify(attachmentIDs(left)) === JSON.stringify(attachmentIDs(right));
}

export function fileSize(bytes) {
  const units = ["B", "KiB", "MiB", "GiB"];
  let value = bytes;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit += 1; }
  return `${unit === 0 ? value : Number(value.toFixed(1))} ${units[unit]}`;
}

function localURL(value) {
  const parsed = new URL(value, globalThis.location?.href || "https://localhost/");
  const origin = globalThis.location?.origin || "https://localhost";
  if (parsed.origin !== origin || !value.startsWith("/") || value.startsWith("//") || parsed.username || parsed.password) {
    throw new TypeError("File endpoint must be on the current origin");
  }
  return parsed.pathname + parsed.search;
}

async function payload(response, signal, read) {
  let data;
  try { data = response.status === 204 ? {} : await response.json(); }
  catch (error) {
    signal?.throwIfAborted();
    if (response.ok && read) throw new Error("Invalid file status response");
    if (read && error?.name !== "SyntaxError") throw error;
    data = {};
  }
  signal?.throwIfAborted();
  if (!response.ok) {
    const error = new Error(data.error || `File operation failed (${response.status})`);
    error.status = response.status;
    throw error;
  }
  return data;
}

export function createUploadClient(basePath, options = {}) {
  const base = localURL(basePath);
  if (base.includes("?") || base.endsWith("/")) throw new TypeError("Invalid upload endpoint");
  const fetchRequest = options.fetch || globalThis.fetch.bind(globalThis);
  const request = async (suffix, init = {}) => {
    const read = !init.method || init.method === "GET";
    const deadline = read ? new AbortController() : null;
    const timer = deadline ? setTimeout(() => deadline.abort(new DOMException("File status request timed out", "TimeoutError")), options.readDeadlineMs || 10_000) : null;
    const signals = [options.signal, init.signal, deadline?.signal].filter(Boolean);
    const signal = signals.length ? AbortSignal.any(signals) : undefined;
    try {
      return await payload(await fetchRequest(base + suffix, {
        credentials: "same-origin", ...init, signal,
      }), signal, read);
    } finally { clearTimeout(timer); }
  };
  const path = (id) => { if (!idPattern.test(id)) throw new TypeError("Invalid upload ID"); return `/${id}`; };
  return {
    list: (read = {}) => request("", {signal: read.signal}),
    create: (file, clientId) => request("", {method: "POST", headers: {"Content-Type": "application/json"},
      body: JSON.stringify({name: file.name, size: file.size, clientId})}),
    status: (id) => request(path(id)),
    complete: (id) => request(path(id), {method: "POST"}),
    remove: (id, confirmed = false) => request(path(id) + (confirmed ? "?confirmed=true" : ""), {method: "DELETE"}),
    append: (id, offset, checksum, chunk, onProgress, signal) => {
      const XHR = options.XMLHttpRequest || globalThis.XMLHttpRequest;
      return new Promise((resolve, reject) => {
        const xhr = new XHR();
        const abort = () => xhr.abort();
        const cleanup = () => signal?.removeEventListener("abort", abort);
        xhr.open("PATCH", base + path(id));
        xhr.withCredentials = true;
        xhr.timeout = 120000;
        xhr.setRequestHeader("Content-Type", "application/octet-stream");
        xhr.setRequestHeader("Upload-Offset", String(offset));
        xhr.setRequestHeader("Upload-Checksum", checksum);
        xhr.upload.onprogress = (event) => onProgress?.(event.loaded);
        xhr.onload = () => {
          cleanup();
          let data = {};
          try { data = JSON.parse(xhr.responseText); } catch (_error) {}
          if (xhr.status >= 200 && xhr.status < 300) resolve(data);
          else { const error = new Error(data.error || `Upload failed (${xhr.status})`); error.status = xhr.status; reject(error); }
        };
        xhr.onerror = xhr.ontimeout = () => { cleanup(); reject(new Error("Upload connection interrupted")); };
        xhr.onabort = () => { cleanup(); reject(new DOMException("Upload cancelled", "AbortError")); };
        signal?.addEventListener("abort", abort, {once: true});
        if (signal?.aborted) { cleanup(); reject(new DOMException("Upload cancelled", "AbortError")); return; }
        xhr.send(chunk);
      });
    },
  };
}

async function checksum(blob) {
  const digest = await crypto.subtle.digest("SHA-256", await blob.arrayBuffer());
  return [...new Uint8Array(digest)].map((byte) => byte.toString(16).padStart(2, "0")).join("");
}

// Transfer reads at most one chunk into memory. After a reload the user must
// reselect the file; every already-acknowledged chunk is verified before append.
export async function transferUpload(client, record, file, limits, onProgress, signal) {
  let current = await client.status(record.id);
  if (current.name !== file.name || current.size !== file.size) throw new Error("Choose the same file to resume this upload");
  if (current.state === "ready") return current;
  if (current.state !== "uploading") throw new Error("This file is no longer available");
  let verified = 0;
  for (const expected of current.checksums || []) {
    if (signal?.aborted) throw new DOMException("Upload cancelled", "AbortError");
    const end = Math.min(verified + limits.chunkBytes, file.size);
    if (await checksum(file.slice(verified, end)) !== expected) throw new Error("The selected file differs from the uploaded data");
    verified = end;
  }
  if (verified !== current.offset) throw new Error("Stored upload progress is inconsistent");
  while (current.offset < file.size) {
    if (signal?.aborted) throw new DOMException("Upload cancelled", "AbortError");
    const offset = current.offset;
    const chunk = file.slice(offset, Math.min(offset + limits.chunkBytes, file.size));
    const hash = await checksum(chunk);
    let failure;
    for (let retry = 0; retry < 3; retry += 1) {
      try {
        current = await client.append(current.id, offset, hash, chunk,
          (bytes) => onProgress?.(offset + bytes, "uploading"), signal);
        failure = null;
        break;
      } catch (error) {
        if (error.name === "AbortError" || (error.status >= 400 && error.status < 500 && error.status !== 409)) throw error;
        failure = error;
        current = await client.status(current.id);
        if (current.offset === offset + chunk.size && current.checksums?.at(-1) === hash) { failure = null; break; }
        if (current.offset !== offset) throw new Error("Upload progress changed; reselect the file to resume");
        await new Promise((resolve) => setTimeout(resolve, 250 * (retry + 1)));
      }
    }
    if (failure) throw failure;
    onProgress?.(current.offset, "uploading");
  }
  onProgress?.(file.size, "finishing");
  if (signal?.aborted) throw new DOMException("Upload cancelled", "AbortError");
  return client.complete(current.id);
}

export function renderAttachments(files, options = {}) {
  const list = document.createElement("div");
  list.className = "codex-attachments";
  for (const file of files || []) {
    const item = document.createElement("div");
    item.className = "codex-attachment";
    const label = document.createElement(file.downloadUrl && file.state === "ready" ? "a" : "span");
    label.textContent = file.name;
    if (label.tagName === "A") { label.href = localURL(file.downloadUrl); label.setAttribute("download", ""); }
    const size = document.createElement("span");
    size.className = "codex-attachment-detail";
    size.textContent = `${fileSize(file.size)}${file.state === "deleted" ? " · File removed" : ""}`;
    item.append(label, size);
    if (file.deleteUrl && file.state === "ready" && options.onRemove) {
      const remove = document.createElement("button");
      remove.type = "button"; remove.className = "quiet"; remove.textContent = "Delete file";
      remove.addEventListener("click", async () => {
        const refs = file.references?.length ? ` Referenced by: ${file.references.join(", ")}.` : "";
        if (!globalThis.confirm(`Delete ${file.name}? Codex will no longer be able to read this file. This does not erase content it has already read.${refs}`)) return;
        remove.disabled = true;
        try { await options.onRemove(file); } catch (error) { size.textContent = error.message; remove.disabled = false; }
      });
      item.append(remove);
    }
    list.append(item);
  }
  return list;
}

// mountUploads owns draft selection only. Successfully submitted IDs are cleared
// from the composer without deleting their server-side files. An optional
// controlsRoot places the menu beside host actions, leaving root for draft cards.
export function mountUploads(root, options) {
  const storage = options.storage || globalThis.localStorage;
  const key = options.storageKey;
  const numberKey = `${key}.clipboard-numbers`;
  let clipboardNumbers = new Map();
  let numbersChanged = false;
  const reservedNames = new Set();
  const client = options.client || createUploadClient(options.basePath);
  let entries = [];
  let limits;
  let locked = false;
  let stopped = false;
  let active = 0;
  let resumeEntry = null;
  let selectionError = "";
  let persistenceError = "";
  let draftRevision = 0, metadataRead = null, metadataRetry = null, metadataDelay = 2000;
  let metadataFailedSince = null;
  let metadataPaused = Boolean(globalThis.document?.hidden), metadataFatal = false;
  let metadataActive = options.metadataActive !== false, metadataBusy = false, metadataError = "";
  const controllers = new Map();
  const controlsRoot = options.controlsRoot || root;
  const initiallyHidden = root.hidden;
  const controls = document.createElement("span");
  controls.className = "codex-upload-controls";
  const picker = document.createElement("input");
  picker.type = "file"; picker.multiple = true; picker.hidden = true;
  const button = document.createElement("button");
  button.type = "button"; button.className = "quiet codex-upload-toggle";
  button.disabled = true;
  button.setAttribute("aria-label", "Add attachments");
  button.setAttribute("aria-haspopup", "menu");
  button.setAttribute("aria-expanded", "false");
  const icon = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  icon.setAttribute("viewBox", "0 0 24 24"); icon.setAttribute("aria-hidden", "true");
  const path = document.createElementNS("http://www.w3.org/2000/svg", "path");
  path.setAttribute("d", "M12 5v14M5 12h14"); icon.append(path); button.append(icon);
  const menu = document.createElement("div");
  menu.className = "codex-upload-menu"; menu.popover = "auto";
  menu.id = `codex-upload-menu-${crypto.randomUUID()}`;
  menu.setAttribute("role", "menu"); menu.setAttribute("aria-label", "Attachments");
  button.setAttribute("aria-controls", menu.id);
  button.popoverTargetElement = menu;
  const attach = document.createElement("button");
  attach.type = "button"; attach.textContent = "Attach files"; attach.setAttribute("role", "menuitem");
  menu.append(attach);
  const isOpen = () => menu.matches(":popover-open");
  const closeMenu = (restoreFocus = false) => {
    if (!isOpen()) return;
    menu.hidePopover(); button.setAttribute("aria-expanded", "false");
    if (restoreFocus) button.focus();
  };
  const positionMenu = () => {
    if (!isOpen()) return;
    const anchor = button.getBoundingClientRect();
    const size = menu.getBoundingClientRect();
    const gap = 6, margin = 8;
    const above = anchor.top - size.height - gap;
    const top = above >= margin ? above : anchor.bottom + gap;
    menu.style.left = `${Math.max(margin, Math.min(anchor.left, innerWidth - size.width - margin))}px`;
    menu.style.top = `${Math.max(margin, Math.min(top, innerHeight - size.height - margin))}px`;
  };
  const openMenu = () => {
    if (button.disabled || stopped || isOpen()) return;
    menu.showPopover(); button.setAttribute("aria-expanded", "true"); positionMenu(); attach.focus();
  };
  button.addEventListener("click", (event) => { event.preventDefault(); if (isOpen()) closeMenu(true); else openMenu(); });
  button.addEventListener("keydown", (event) => {
    if (event.key === "ArrowDown" || event.key === "ArrowUp") { event.preventDefault(); openMenu(); }
  });
  menu.addEventListener("keydown", (event) => {
    if (event.key === "Escape") { event.preventDefault(); event.stopPropagation(); closeMenu(true); }
    else if (event.key === "Tab") closeMenu(true);
    else if (["ArrowDown", "ArrowUp", "Home", "End"].includes(event.key)) { event.preventDefault(); attach.focus(); }
  });
  menu.addEventListener("toggle", () => button.setAttribute("aria-expanded", String(isOpen())));
  globalThis.addEventListener("resize", positionMenu);
  globalThis.addEventListener("scroll", positionMenu, true);
  const notice = document.createElement("p");
  notice.className = "codex-upload-notice"; notice.setAttribute("role", "status");
  const summary = document.createElement("p");
  summary.className = "codex-upload-summary";
  const list = document.createElement("div"); list.className = "codex-attachments";
  root.classList.add("codex-upload-composer");
  controls.append(button, picker, menu); controlsRoot.append(controls);
  notice.hidden = true; summary.hidden = true; list.hidden = true;
  if (controlsRoot !== root) root.hidden = true;
  const retryMetadata = document.createElement("button");
  retryMetadata.type = "button"; retryMetadata.className = "quiet"; retryMetadata.textContent = "Retry file status";
  retryMetadata.hidden = true;
  retryMetadata.addEventListener("click", () => { void refreshMetadata(); });
  root.append(notice, retryMetadata, summary, list);
  const ready = () => Boolean(limits) && !persistenceError && entries.every((entry) => entry.state === "ready" && !entry.error && !entry.removing);
  const save = (next = entries) => {
    ++draftRevision;
    try {
      if (numbersChanged) {
        const value = JSON.stringify([...clipboardNumbers]);
        storage.setItem(numberKey, value);
        if (storage.getItem(numberKey) !== value) throw new Error("Browser storage could not retain clipboard numbering");
        numbersChanged = false;
      }
      const value = JSON.stringify(next.map(({file, progress, running, removing, task, ...entry}) => entry));
      storage.setItem(key, value);
      if (storage.getItem(key) !== value) throw new Error("Browser storage could not retain the attachment draft");
      persistenceError = "";
    } catch (error) { persistenceError = error.message; throw error; }
  };
  const failed = (entry, error) => {
    entry.error = error.message;
    try { save(); } catch (_error) { /* Keep removal available so persistence can be retried. */ }
  };
  const create = async (entry) => {
    // Save uncertainty before sending. Old drafts without this field are also
    // uncertain: their server acknowledgement may have been lost.
    const previous = entry.creation;
    entry.creation = "unknown";
    try { save(); } catch (error) { entry.creation = previous; throw error; }
    try {
      Object.assign(entry, await client.create(entry, entry.clientId));
      entry.creation = "created";
    } catch (error) {
      // Validation and quota rejection do not accept this creation request.
      // Other failures may hide an accepted upload and need reconciliation.
      if (error.status === 400 || error.status === 413) entry.creation = "rejected";
      throw error;
    }
    save();
  };
  const render = () => {
    if (stopped) return;
    button.disabled = locked || !limits; attach.disabled = button.disabled;
    button.setAttribute("aria-busy", String(metadataActive && !metadataPaused && (Boolean(metadataRead) || metadataBusy)));
    if (button.disabled) closeMenu();
    notice.textContent = persistenceError || metadataError || selectionError;
    retryMetadata.hidden = !metadataError || metadataFatal; retryMetadata.disabled = Boolean(metadataRead);
    notice.hidden = !notice.textContent; list.hidden = entries.length === 0;
    summary.hidden = entries.length === 0;
    const total = entries.reduce((sum, entry) => sum + entry.size, 0);
    const complete = entries.filter((entry) => entry.state === "ready").length;
    summary.textContent = entries.length === 0 ? "" :
      `${entries.length} ${entries.length === 1 ? "file" : "files"} · ${fileSize(total)} total${complete < entries.length ? ` · ${complete} of ${entries.length} complete` : ""}`;
    if (controlsRoot !== root) root.hidden = notice.hidden && list.hidden;
    list.replaceChildren();
    for (const entry of entries) {
      const card = document.createElement("div"); card.className = "codex-attachment";
      const label = document.createElement("span"); label.textContent = entry.name;
      const detail = document.createElement("span"); detail.className = "codex-attachment-detail";
      detail.textContent = entry.removing ? "Removing..." : entry.error || `${fileSize(entry.size)} · ${entry.state === "ready" ? "Ready" : entry.running ? `${Math.floor(100 * (entry.progress || 0) / Math.max(1, entry.size))}%` : "Paused"}`;
      card.append(label, detail);
      if (entry.state !== "ready") {
        const progress = document.createElement("progress"); progress.max = Math.max(1, entry.size); progress.value = entry.progress || 0;
        progress.setAttribute("aria-label", `Uploading ${entry.name}`); card.append(progress);
        if (!entry.running && entry.state !== "missing" && entry.state !== "deleted") {
          const retry = document.createElement("button"); retry.type = "button"; retry.className = "quiet";
          retry.textContent = entry.file ? "Retry" : entry.id ? "Choose file to resume" : "Choose file to retry";
          retry.disabled = locked || entry.removing || !limits;
          retry.addEventListener("click", () => { if (entry.file) { entry.error = null; pump(); } else { resumeEntry = entry; picker.multiple = false; picker.click(); } });
          card.append(retry);
        }
      }
      const remove = document.createElement("button"); remove.type = "button"; remove.className = "quiet"; remove.textContent = "Remove"; remove.disabled = locked || entry.removing;
      remove.setAttribute("aria-label", `Remove ${entry.name}`);
      remove.addEventListener("click", async () => {
        if (locked || stopped || entry.removing || !entries.includes(entry)) return;
        entry.removing = true;
        controllers.get(entry.clientId)?.abort();
        render();
        try {
          if (entry.task) await entry.task;
          if (!entry.id && entry.creation !== "new" && entry.creation !== "rejected") {
            // Reconcile only uncertain creations, including legacy drafts.
            try { await create(entry); } catch (error) { if (entry.creation !== "rejected") throw error; }
          }
          if (entry.id) {
            try { await client.remove(entry.id); } catch (error) {
              if (error.status !== 404) throw error;
              // Some hosts hide temporary scope/mutation refusals behind 404.
              // Only an authorized read can establish that the file is gone.
              const snapshot = await client.list();
              if (snapshot.files.some((file) => file.id === entry.id && file.state !== "deleted")) throw error;
            }
            // If persisting removal fails, the retained card must never expose
            // a deleted file as a ready attachment, even after another save.
            entry.state = "deleted";
          }
          const next = entries.filter((candidate) => candidate !== entry);
          save(next); entries = next;
          if (resumeEntry === entry) resumeEntry = null;
          render();
        } catch (error) { entry.removing = false; failed(entry, error); render(); }
      });
      card.append(remove); list.append(card);
    }
    options.onChange?.({ready: ready() && !locked, count: entries.length});
  };
  const pump = () => {
    if (stopped || locked || !limits) return;
    for (const entry of entries) {
      if (active >= 2) break;
      if (entry.removing || entry.running || entry.error || !entry.file || entry.state === "ready") continue;
      active += 1; entry.running = true;
      const controller = new AbortController(); controllers.set(entry.clientId, controller);
      entry.task = (async () => {
        try {
          if (entry.file.name !== entry.name || entry.file.size !== entry.size) throw new Error("Choose the same file to retry this upload");
          if (!entry.id) await create(entry);
          if (controller.signal.aborted) throw new DOMException("Upload cancelled", "AbortError");
          Object.assign(entry, await transferUpload(client, entry, entry.file, limits,
            (bytes) => { entry.progress = bytes; render(); }, controller.signal));
          save();
        } catch (error) { if (error.name !== "AbortError") failed(entry, error); }
        finally { entry.running = false; active -= 1; controllers.delete(entry.clientId); render(); pump(); }
      })();
    }
    render();
  };
  const numberedFile = (file) => {
    let number = clipboardNumbers.get(file.name) || 0;
    // Include submitted files and names created by another composer, even when
    // this browser has no sequence yet. Comparing generated names also covers
    // stems shortened to leave room for the numeric suffix.
    for (const name of reservedNames) {
      const match = name.match(/-([1-9][0-9]*)(?:\.[^.]*)?$/);
      if (!match) continue;
      const candidate = Number(match[1]);
      if (Number.isSafeInteger(candidate) && candidate > number && clipboardName(file.name, candidate) === name) number = candidate;
    }
    let name;
    do {
      number += 1;
      if (!Number.isSafeInteger(number)) throw new Error("Clipboard filename sequence is exhausted");
      name = clipboardName(file.name, number);
    } while (reservedNames.has(name));
    clipboardNumbers.set(file.name, number); numbersChanged = true;
    return renamedFile(file, name);
  };
  const add = (files, pasted = false) => {
    if (locked || !limits) return;
    selectionError = "";
    let total = entries.reduce((sum, entry) => sum + entry.size, 0);
    for (let file of files) {
      if (file.size > limits.fileBytes || entries.length >= limits.files || total + file.size > limits.promptBytes) {
        selectionError = `${file.name} exceeds the file or prompt upload limit.`; continue;
      }
      const sourceName = file.name;
      if (pasted) {
        try { file = numberedFile(file); }
        catch (error) { selectionError = error.message; continue; }
      }
      reservedNames.add(file.name);
      entries.push({clientId: crypto.randomUUID(), name: file.name, size: file.size, state: "uploading", creation: "new", file,
        ...(pasted ? {sourceName} : {})});
      total += file.size;
    }
    try { save(); pump(); } catch (_) { render(); }
  };
  attach.addEventListener("click", () => { closeMenu(true); resumeEntry = null; picker.multiple = true; picker.click(); });
  picker.addEventListener("change", () => {
    if (resumeEntry && entries.includes(resumeEntry) && picker.files[0]) {
      const file = picker.files[0];
      resumeEntry.file = file.name === resumeEntry.sourceName ? renamedFile(file, resumeEntry.name) : file;
      resumeEntry.error = null; resumeEntry = null; pump();
    }
    else add(picker.files);
    picker.value = "";
  });
  const dropTarget = options.dropTarget || root;
  const drag = (event) => { if (event.dataTransfer?.types?.includes("Files")) { event.preventDefault(); dropTarget.classList.add("codex-upload-drag"); } };
  const leave = () => dropTarget.classList.remove("codex-upload-drag");
  const drop = (event) => { if (!event.dataTransfer?.types?.includes("Files")) return; event.preventDefault(); leave(); add(event.dataTransfer.files); };
  dropTarget.addEventListener("dragover", drag); dropTarget.addEventListener("dragleave", leave); dropTarget.addEventListener("drop", drop);
  const pasteTarget = options.pasteTarget;
  const paste = event => {
    const files = clipboardFiles(event.clipboardData);
    if (!files.length || stopped || locked || !limits) return;
    // Let the browser paste accompanying text, preserving selection and undo.
    if (!event.clipboardData.getData("text/plain") && !event.clipboardData.getData("text/html")) event.preventDefault();
    add(files, true);
  };
  pasteTarget?.addEventListener("paste", paste);
  const refreshMetadata = () => {
    if (stopped || !metadataActive || metadataPaused || globalThis.document?.hidden || metadataFatal) return Promise.resolve();
    if (metadataRead) return metadataRead.promise;
    clearTimeout(metadataRetry); metadataRetry = null;
    const cycle = {controller: new AbortController(), promise: null}, revision = draftRevision;
    metadataRead = cycle;
    const current = () => metadataRead === cycle && !stopped && !metadataPaused;
    const signal = cycle.controller.signal;
    let rejectAbort;
    const aborted = new Promise((_, reject) => { rejectAbort = reject; });
    const onAbort = () => rejectAbort(signal.reason);
    signal.addEventListener("abort", onAbort, {once: true});
    const deadline = setTimeout(() => cycle.controller.abort(new DOMException("File status request timed out", "TimeoutError")), options.readDeadlineMs || 10_000);
    cycle.promise = (async () => {
      let reading = true;
      try {
        const snapshot = await Promise.race([Promise.resolve().then(() => client.list({signal})), aborted]);
        reading = false;
        if (!current() || signal.aborted) return;
        if (!snapshot || !Array.isArray(snapshot.files) || !snapshot.limits ||
            snapshot.files.some(file => !file || typeof file !== "object" || Array.isArray(file)) ||
            !["chunkBytes", "fileBytes", "promptBytes", "files"].every(field => Number.isSafeInteger(snapshot.limits[field]) && snapshot.limits[field] > 0)) {
          throw new Error("Invalid file status response");
        }
        limits = snapshot.limits;
        for (const file of [...entries, ...snapshot.files]) reservedNames.add(file.name);
        const available = new Map(snapshot.files.map(file => [file.id, file]));
        // An older listing cannot undo a selection, removal or transfer receipt.
        if (revision === draftRevision) {
          for (const entry of entries) {
            if (entry.running || entry.removing) continue;
            if (entry.id && available.has(entry.id)) {
              Object.assign(entry, available.get(entry.id)); entry.creation = "created";
              if (entry.state === "ready") entry.error = null;
            }
            if (entry.id && (!available.has(entry.id) || entry.state === "deleted")) {
              entry.state = "missing"; entry.error = "File expired or was removed. Remove it and upload again.";
            }
          }
        }
        save(); metadataFailedSince = null; metadataBusy = false; metadataError = ""; metadataDelay = 2000; selectionError = "";
      } catch (error) {
        if (!current()) return;
        // A host can temporarily hide the collection with 404. Keep a
        // returning tab quiet until a fresh read confirms a lasting failure.
        const retry = !persistenceError && error.status !== 401 && error.status !== 403;
        const transient = reading && retry && (error instanceof TypeError || error.name === "TimeoutError" ||
          error.name === "AbortError" || [404, 408, 429].includes(error.status) || error.status >= 500);
        if (transient) metadataFailedSince ??= Date.now();
        else if (error.status !== 423) metadataFailedSince = null;
        metadataBusy = error.status === 423 ||
          transient && Date.now() - metadataFailedSince < refreshPolicy.warningMs;
        metadataError = metadataBusy ? "" : error.message;
        if (retry) {
          metadataRetry = setTimeout(() => { metadataRetry = null; void refreshMetadata(); }, metadataDelay);
          metadataDelay = Math.min(30_000, metadataDelay * 2);
        }
      } finally {
        clearTimeout(deadline); signal.removeEventListener("abort", onAbort);
        if (metadataRead === cycle) { metadataRead = null; render(); }
      }
    })();
    render(); return cycle.promise;
  };
  const cancelMetadata = () => {
    if (metadataFailedSince !== null) metadataError = "";
    metadataFailedSince = null;
    clearTimeout(metadataRetry); metadataRetry = null;
    const old = metadataRead; metadataRead = null; old?.controller.abort();
  };
  const pauseMetadata = () => { metadataPaused = true; cancelMetadata(); };
  const resumeMetadata = () => {
    if (stopped || globalThis.document?.hidden) return;
    const wasPaused = metadataPaused;
    metadataPaused = false;
    if (wasPaused || metadataBusy || metadataError || !limits) void refreshMetadata();
  };
  const metadataVisibility = () => globalThis.document?.hidden ? pauseMetadata() : resumeMetadata();
  globalThis.document?.addEventListener?.("visibilitychange", metadataVisibility);
  globalThis.addEventListener?.("pagehide", pauseMetadata);
  globalThis.addEventListener?.("pageshow", resumeMetadata);
  const initialized = (async () => {
    try {
      const saved = JSON.parse(storage.getItem(key) || "[]");
      if (!Array.isArray(saved) || saved.length > 100 || saved.some(entry => !idPattern.test(entry.clientId))) throw new Error("Stored attachment draft is invalid");
      entries = saved;
      const numbers = JSON.parse(storage.getItem(numberKey) || "[]");
      if (!Array.isArray(numbers) || numbers.some(pair => !Array.isArray(pair) || pair.length !== 2 ||
          typeof pair[0] !== "string" || !Number.isSafeInteger(pair[1]) || pair[1] < 1)) throw new Error("Stored clipboard numbering is invalid");
      clipboardNumbers = new Map(numbers);
    } catch (error) { metadataFatal = true; persistenceError = error.message; render(); return; }
    await refreshMetadata();
  })();
  return {
    initialized,
    refresh: refreshMetadata,
    setMetadataActive: (value) => {
      if (value === metadataActive) return;
      metadataActive = value;
      if (value) void refreshMetadata();
      else { cancelMetadata(); render(); }
    },
    ready,
    count: () => entries.length,
    ids: () => { if (!ready()) throw new Error("Wait for uploads to finish, or remove the unfinished files"); return attachmentIDs(entries.map((entry) => entry.id)); },
    clear: () => { save([]); entries = []; render(); },
    lock: (value) => { locked = value; render(); if (!value) pump(); },
    destroy: () => {
      closeMenu(); pauseMetadata(); stopped = true;
      globalThis.document?.removeEventListener?.("visibilitychange", metadataVisibility);
      globalThis.removeEventListener?.("pagehide", pauseMetadata);
      globalThis.removeEventListener?.("pageshow", resumeMetadata);
      controllers.forEach((controller) => controller.abort());
      globalThis.removeEventListener("resize", positionMenu); globalThis.removeEventListener("scroll", positionMenu, true);
      dropTarget.removeEventListener("dragover", drag); dropTarget.removeEventListener("dragleave", leave); dropTarget.removeEventListener("drop", drop);
      pasteTarget?.removeEventListener("paste", paste);
      controls.remove(); root.replaceChildren(); root.hidden = initiallyHidden;
    },
  };
}
