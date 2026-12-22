import {attachmentIDs, sameAttachments, mountUploads, renderAttachments} from "./uploads.js?v=8";
import {citationCopyText, createCitationMessage} from "./citations.js?v=1";
export {citationCopyText, createCitationMessage} from "./citations.js?v=1";
export {attachmentIDs, sameAttachments, mountUploads, renderAttachments, createUploadClient} from "./uploads.js?v=8";
import {createConversationSync, renderConnectionStatus} from "./sync.js?v=4";
export {createConversationSync, renderConnectionStatus, connectionMessage} from "./sync.js?v=4";
import {refreshPolicy, createRefreshNotice} from "./refresh.js?v=1";
import {mountRetryControls} from "./retry.js?v=1";
export {createDeliveryRetryScheduler} from "./delivery_retry.js?v=1";
import {createDeliveryRetryScheduler} from "./delivery_retry.js?v=1";
import {createDeliverySender, mountDeliveryStatuses, deliveryStatusPresentation, validateDeliveryCollection, validateDeliveryStatusV2, validateDeliveryCollectionV2} from "./deliveries.js?v=5";
export {mountDeliveryStatuses, validateDeliveryStatus, validateDeliveryCollection, deliveryStatusPresentation} from "./deliveries.js?v=5";
export {mountGoalView, validGoalSnapshot, sameGoalIntent} from "./goal-ui.js?v=15";
export {mountRetryControls, retryStatusText} from "./retry.js?v=1";
export {mountRetryActivity, retryActivityPresentation} from "./retry_activity.js?v=2";
import {createAsyncQuestions, bindQuestionAnswerKeyboard} from "./questions.js?v=4";
export {createAsyncQuestions, asyncQuestionReply, bindQuestionAnswerKeyboard} from "./questions.js?v=4";
export {refreshPolicy, createRefreshNotice} from "./refresh.js?v=1";
import {automaticGoalSelection, blockedGoalPair, markAdvancingGoalReadFailure, newGoalDirectoryReadDeadline, newGoalObjectiveReadInterruption} from "./goal-ui.js?v=15";

const defaultLabels = {
  send: "Send",
  sending: "Sending",
  interrupt: "Interrupt",
  reconnecting: "Reconnecting",
  idle: "Idle",
};

const conversationTargetIdentities = new WeakMap();

function timestampFormatters({locales, timeZone} = {}) {
  return {
    clock: new Intl.DateTimeFormat(locales, {
      timeZone, hour: "2-digit", minute: "2-digit", hourCycle: "h23",
    }),
    title: new Intl.DateTimeFormat(locales, {
      timeZone, dateStyle: "full", timeStyle: "long", hourCycle: "h23",
    }),
    date: new Intl.DateTimeFormat(locales, {timeZone, dateStyle: "long"}),
    key: new Intl.DateTimeFormat("en", {
      timeZone, calendar: "gregory", numberingSystem: "latn",
      year: "numeric", month: "2-digit", day: "2-digit",
    }),
  };
}

let localTimestampFormatters;

// Shared by the mounted interface and applications that render their own
// transcript. Date keys follow the displayed local calendar day, not UTC.
export function formatTranscriptTimestamp(entry, options) {
  const timestamp = typeof entry?.timestamp === "string" ? new Date(entry.timestamp) : null;
  if (!timestamp || !Number.isFinite(timestamp.getTime())) {
    return {
      text: "Time unavailable", title: "This message has no recorded time.",
      dateTime: "", dateKey: "", dateLabel: "", approximate: false,
    };
  }
  const format = options ? timestampFormatters(options) :
    (localTimestampFormatters ||= timestampFormatters());
  const approximate = entry.timestampApproximate === true;
  const day = Object.fromEntries(format.key.formatToParts(timestamp).map(({type, value}) => [type, value]));
  return {
    text: `${approximate ? "~" : ""}${format.clock.format(timestamp)}`,
    title: `${format.title.format(timestamp)}${approximate ? " (approximate, based on turn timing)" : ""}`,
    dateTime: timestamp.toISOString(),
    dateKey: `${day.year}-${day.month}-${day.day}`,
    dateLabel: format.date.format(timestamp),
    approximate,
  };
}

function createElement(name, attributes = {}, text = "") {
  const element = document.createElement(name);
  Object.entries(attributes).forEach(([key, value]) => element.setAttribute(key, value));
  element.textContent = text;
  return element;
}

// Host-supplied communication metadata affects presentation only. Never infer
// identity or authorization from a message's text or its display label.
export function transcriptEntryPresentation(entry) {
  if (entry?.kind === "error") return {kind: "error", label: "Error", team: false};
  const communication = entry?.communication;
  if (communication && typeof communication === "object" && !Array.isArray(communication) &&
      communication.kind === "team") {
    const from = typeof communication.from === "string" ? communication.from : "";
    const to = typeof communication.to === "string" ? communication.to : "";
    const label = from && to ? `${from} → ${to}` : from ? `Team · ${from}` : to ? `Team → ${to}` : "Team";
    return {kind: "team", label, team: true};
  }
  if (entry?.activity && typeof entry.activity === "object" && !Array.isArray(entry.activity)) {
    return {kind: "event", label: "Activity", team: false};
  }
  if (entry?.kind === "userMessage") return {kind: "user", label: "You", team: false};
  if (["agentMessage", "reasoning", "plan"].includes(entry?.kind)) {
    return {kind: "agent", label: entry.kind === "reasoning" ? "Reasoning" : entry.kind === "plan" ? "Plan" : "Codex", team: false};
  }
  return {kind: "event", label: entry?.kind || "Activity", team: false};
}

export function transcriptEntryVisible(entry, filter = "all") {
  const presentation = transcriptEntryPresentation(entry);
  if (presentation.kind === "error") return true;
  if (filter === "team") return presentation.team;
  if (filter === "messages") return !presentation.team && ["user", "agent"].includes(presentation.kind);
  if (filter === "activity") return !presentation.team && presentation.kind === "event";
  return true;
}

// This is display text, never a delivery decision or an instruction to clear
// receipts. Only an explicit server refusal establishes a definitely unsent input.
export function submissionFailurePresentation(error) {
  if (error?.code === "daybreak_queue_unavailable" && error?.notQueued === true) {
    return {message: "Daybreak is on. Send this message directly when the worker is idle.", uncertain: false};
  }
  const uncertain = error?.notSent !== true;
  const knownDelivery = ["message_not_sent", "message_delivery_unknown"].includes(error?.code);
  const detail = !knownDelivery && typeof error?.message === "string" ? error.message.trim().slice(0, 512) : "";
  const guidance = uncertain ? "Delivery could not be confirmed. Retry the original submission to check its status." :
    error?.retryable === true ? "The message was not sent. Retrying automatically." : "The message was not sent. Try again.";
  return {message: detail ? `${detail} ${guidance}` : guidance, uncertain};
}

// Shared typed activity body. Thread identities are text only: a transcript
// event cannot grant navigation to another conversation. URL schemes and
// credentials are checked again at the browser boundary.
export function createTranscriptActivity(entry) {
  if (!entry?.activity || typeof entry.activity !== "object" || Array.isArray(entry.activity)) return null;
  const activity = entry.activity;
  const statusLabels = {
    inProgress: "In progress", completed: "Completed", failed: "Failed", pendingInit: "Starting",
    running: "Running", interrupted: "Interrupted", shutdown: "Stopped", notFound: "Not found",
    started: "Started", interacted: "Updated", errored: "Failed",
    passed: "Passed", incomplete: "Incomplete",
  };
  const statusText = (status) => statusLabels[status] || status;
  const body = createElement("div", {class: "codex-typed-activity"});
  body.append(createElement("p", {class: "codex-activity-summary"}, entry.summary || "Activity"));
  if (activity.status) body.append(createElement("span", {class: "codex-activity-status"}, statusText(activity.status)));
  for (const query of Array.isArray(activity.queries) ? activity.queries : []) {
    if (typeof query === "string") body.append(createElement("p", {class: "codex-activity-query"}, query));
  }
  const text = typeof entry.displayText === "string" ? entry.displayText : entry.text;
  if (text) body.append(createElement("p", {}, text));
  const links = createElement("ul", {class: "codex-activity-links"});
  for (const link of Array.isArray(activity.links) ? activity.links : []) {
    if (typeof link?.url !== "string") continue;
    let url;
    try { url = new URL(link.url); } catch { continue; }
    if (!["https:", "http:"].includes(url.protocol) || !url.hostname || url.username || url.password ||
        /[\u0000-\u0020\u007f]/.test(link.url)) continue;
    const row = createElement("li");
    row.append(createElement("a", {href: url.href, target: "_blank", rel: "noopener noreferrer"},
      typeof link.title === "string" && link.title ? link.title : url.href));
    links.append(row);
  }
  if (links.childNodes.length) body.append(links);
  if (activity.agentPath) body.append(createElement("p", {class: "codex-activity-agent"}, activity.agentPath));
  const agents = Array.isArray(activity.agents) ? activity.agents : [];
  if (agents.length) {
    const list = createElement("ul", {class: "codex-activity-agents"});
    for (const agent of agents) {
      if (!agent || typeof agent !== "object" || Array.isArray(agent)) continue;
      const row = createElement("li");
      row.append(createElement("span", {}, [agent.threadId, statusText(agent.status)].filter(Boolean).join(" · ")));
      if (agent.message) {
        const details = createElement("details");
        details.append(createElement("summary", {}, "Agent result"), createElement("pre", {}, agent.message));
        row.append(details);
      }
      list.append(row);
    }
    body.append(list);
  }
  const settings = [activity.model, activity.reasoningEffort].filter(Boolean).join(" · ");
  if (settings) body.append(createElement("p", {class: "codex-activity-settings"}, settings));
  if (entry.details) {
    const details = createElement("details", {class: "codex-activity-details"});
    details.append(createElement("summary", {}, "Details"), createElement("pre", {}, entry.details));
    body.append(details);
  }
  return body;
}

// Copy source fields rather than rendered DOM so collapsed details and Markdown
// survive, while headings, controls and timestamps stay out of the clipboard.
export function transcriptEntryCopyText(entry) {
  const text = typeof entry?.text === "string" ? entry.text : "";
  const summary = typeof entry?.summary === "string" ? entry.summary : "";
  const details = typeof entry?.details === "string" ? entry.details : "";
  if (["agentMessage", "reasoning", "plan"].includes(entry?.kind)) return citationCopyText(entry);
  if (entry?.kind === "userMessage") return text;
  if (entry?.kind === "commandExecution") {
    return [summary.replace(/^\$ /, ""), details].filter(Boolean).join("\n");
  }
  if (entry?.kind === "fileChange") {
    let changes;
    try { changes = JSON.parse(details); } catch (_error) { return details; }
    if (!Array.isArray(changes)) return details;
    return changes.map((change) => {
      if (!change || typeof change !== "object" || Array.isArray(change)) {
        return JSON.stringify(change);
      }
      return [change.path, change.kind?.move_path, change.diff]
        .filter((value) => typeof value === "string" && value.length > 0).join("\n") || JSON.stringify(change);
    }).join("\n\n");
  }
  return [summary, text, details].filter(Boolean).join("\n\n");
}

// Text callbacks are read on click so streamed messages and changing links copy
// their current value. Icons use SVG elements and inherit the surrounding color.
export function createCopyButton({text = "", getText, label = "Copy"} = {}) {
  const button = createElement("button", {
    type: "button", class: "codex-copy-button", title: label,
    "aria-label": label, "data-copy-state": "idle",
  });
  const icon = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  for (const [name, value] of Object.entries({
    viewBox: "0 0 16 16", width: "16", height: "16", fill: "none",
    stroke: "currentColor", "stroke-width": "1.4", "stroke-linecap": "round",
    "stroke-linejoin": "round", "aria-hidden": "true", focusable: "false",
  })) icon.setAttribute(name, value);
  const path = document.createElementNS("http://www.w3.org/2000/svg", "path");
  icon.append(path);
  const feedback = createElement("span", {
    class: "codex-copy-feedback", role: "status", "aria-live": "polite",
  });
  button.append(icon, feedback);
  const paths = {
    idle: "M6 5V2.5h7.5V10H11 M2.5 6H10v7.5H2.5Z",
    copied: "m3 8 3 3 7-7",
    error: "M8 2 1 14h14L8 2Zm0 4v4m0 2v.1",
  };
  const setState = (state) => {
    const status = state === "copied" ? "Copied" : state === "error" ? "Copy failed. Try again." : "";
    path.setAttribute("d", paths[state]);
    feedback.textContent = status;
    button.setAttribute("aria-label", status || label);
    button.setAttribute("title", status || label);
    button.setAttribute("data-copy-state", state);
  };
  setState("idle");
  let feedbackTimer;
  button.addEventListener("click", async () => {
    clearTimeout(feedbackTimer);
    button.disabled = true;
    try {
      const value = typeof getText === "function" ? getText() : typeof text === "function" ? text() : text;
      await globalThis.navigator.clipboard.writeText(value);
      setState("copied");
    } catch (_error) {
      setState("error");
    } finally {
      button.disabled = false;
      feedbackTimer = setTimeout(() => setState("idle"), 2000);
    }
  });
  return button;
}

export function createTranscriptCopyButton(entry) {
  const label = ["userMessage", "agentMessage"].includes(entry?.kind) ? "Copy message" : "Copy activity";
  const button = createCopyButton({getText: () => transcriptEntryCopyText(entry), label});
  button.setAttribute("class", "codex-copy-button codex-entry-copy");
  return button;
}

const goalDirectoryToken = /^[A-Za-z0-9_-]{1,256}$/;
const goalDirectoryID = /^[0-9a-f]{32}$/;
const goalDirectoryStatuses = new Set(["active", "paused", "blocked", "completed", "cancelled", "replaced", "usage_limited", "budget_limited"]);
const goalDirectoryFields = new Set(["objective", "blocker", "wait_for"]);
const signedInt64Max = "9223372036854775807";

function exactObjectKeys(value, expected) {
  if (value === null || typeof value !== "object" || Array.isArray(value)) return false;
  const actual = Object.keys(value).sort();
  const wanted = [...expected].sort();
  return actual.length === wanted.length && actual.every((key, index) => key === wanted[index]);
}

function validGoalCounter(value, positive = false) {
  if (typeof value !== "string" || !/^(0|[1-9][0-9]*)$/.test(value) || (positive && value === "0")) return false;
  return value.length < signedInt64Max.length ||
    (value.length === signedInt64Max.length && value <= signedInt64Max);
}

function validGoalLiteral(value, field) {
  if (value === null) return field !== "objective";
  if (typeof value !== "string" || value.length === 0 || value.includes("\0")) return false;
  const limit = field === "objective" ? 1 << 20 : 64 << 10;
  if (value.length > limit) return false;
  for (let index = 0; index < value.length; index++) {
    const unit = value.charCodeAt(index);
    if (unit >= 0xd800 && unit <= 0xdbff) {
      const next = value.charCodeAt(++index);
      if (!(next >= 0xdc00 && next <= 0xdfff)) return false;
    } else if (unit >= 0xdc00 && unit <= 0xdfff) return false;
  }
  return new TextEncoder().encode(value).length <= limit;
}

function validateGoalPage(payload, cursor, accounting) {
  if (!exactObjectKeys(payload, ["scope", "goals", "next"]) || typeof payload.scope !== "string" ||
      !goalDirectoryToken.test(payload.scope) ||
      !Array.isArray(payload.goals) || payload.goals.length > 64 ||
      !(payload.next === null || typeof payload.next === "string" && goalDirectoryToken.test(payload.next)) ||
      payload.next !== null && payload.goals.length !== 64 || cursor !== undefined && payload.goals.length === 0 ||
      cursor !== undefined && payload.next === cursor) {
    throw new Error("Invalid goal directory response");
  }
  const seen = new Set();
  for (const row of payload.goals) {
    const keys = ["id", "status", "revision", "locked", "turns", "parent", "replacedBy"];
    if (accounting && row && Object.hasOwn(row, "accounting")) keys.push("accounting");
    if (!exactObjectKeys(row, keys) ||
        typeof row.id !== "string" || !goalDirectoryID.test(row.id) || seen.has(row.id) ||
        !goalDirectoryStatuses.has(row.status) ||
        !validGoalCounter(row.revision, true) || typeof row.locked !== "boolean" || !validGoalCounter(row.turns) ||
        !(row.parent === null || typeof row.parent === "string" && goalDirectoryID.test(row.parent)) ||
        !(row.replacedBy === null || typeof row.replacedBy === "string" && goalDirectoryID.test(row.replacedBy))) {
      throw new Error("Invalid goal directory response");
    }
    if (keys.includes("accounting")) {
      const value = row.accounting;
      if (!exactObjectKeys(value, ["tokenBudget", "tokensUsed", "activeMs"]) ||
          !(value.tokenBudget === null || validGoalCounter(value.tokenBudget, true)) ||
          !(value.tokensUsed === null || validGoalCounter(value.tokensUsed)) ||
          !(value.activeMs === null || validGoalCounter(value.activeMs))) {
        throw new Error("Invalid goal directory accounting");
      }
    }
    seen.add(row.id);
  }
  return payload;
}

function validateGoalField(payload, selection) {
  if (!exactObjectKeys(payload, ["scope", "id", "field", "value"]) || payload.scope !== selection.scope ||
      payload.id !== selection.id || payload.field !== selection.field || !validGoalLiteral(payload.value, selection.field)) {
    throw new Error("Invalid goal field response");
  }
  return payload;
}

const goalObjectiveOpen = "goal?view=directory&accounting=true&objective=auto";
const goalDetailsOpen = "goal?view=directory&accounting=true&details=auto";
const readStepHeader = "X-Workspace-Read-Step";
const ownerReadLifetime = Symbol("owner read lifetime");

const maxReadProgressBytes = 256;
const readProgressEnvelope = /^[ \t\r\n]*\{[ \t\r\n]*"continuation"[ \t\r\n]*:[ \t\r\n]*"([a-f0-9]{64})"[ \t\r\n]*\}[ \t\r\n]*$/;
const invalidReadProgress = () => new Error("Invalid conversation read progress");

async function readProgressToken(response, signal) {
  const headers = response.headers;
  const cache = headers.get("Cache-Control")?.toLowerCase().split(",").map(value => value.trim());
  if (response.redirected || !response.body || !cache?.includes("no-store") ||
      !/^application\/json(?:\s*;|$)/i.test(headers.get("Content-Type") || "") ||
      [...headers.keys()].some(name => name.startsWith("x-workspace-"))) {
    void response.body?.cancel().catch(() => {});
    throw invalidReadProgress();
  }
  const reader = response.body.getReader(), decoder = new TextDecoder("utf-8", {fatal: true});
  const cancel = () => { void reader.cancel().catch(() => {}); };
  signal.addEventListener("abort", cancel, {once: true});
  try {
    let bytes = 0, text = "";
    for (;;) {
      signal.throwIfAborted();
      const {done, value} = await reader.read();
      if (done) break;
      bytes += value.byteLength;
      if (bytes > maxReadProgressBytes) throw invalidReadProgress();
      text += decoder.decode(value, {stream: true});
    }
    signal.throwIfAborted();
    const token = readProgressEnvelope.exec(text + decoder.decode())?.[1];
    if (!token) throw invalidReadProgress();
    return token;
  } catch {
    cancel();
    signal.throwIfAborted();
    throw invalidReadProgress();
  } finally {
    signal.removeEventListener("abort", cancel);
    reader.releaseLock();
  }
}

// Each adapter supplies the exact admitted read. The token stays in this
// call, and only validated advancement renews a per-step deadline.
export async function readConversationSteps(readStep, finish, {signal: owner, timeoutMs, onAdvance,
  deadlineError = () => new Error("Conversation request timed out")} = {}) {
  const ownerOnly = owner && timeoutMs === ownerReadLifetime;
  if (!ownerOnly && (!Number.isSafeInteger(timeoutMs) || timeoutMs <= 0 || timeoutMs > 0x7fffffff)) {
    throw new TypeError("Invalid conversation read deadline");
  }
  const deadline = ownerOnly ? null : new AbortController();
  const signal = deadline && owner ? AbortSignal.any([owner, deadline.signal]) : (deadline?.signal ?? owner);
  signal.throwIfAborted();
  const continuations = new Set();
  let timer, abort;
  const renew = () => {
    if (!deadline) return;
    clearTimeout(timer);
    timer = setTimeout(() => deadline.abort(deadlineError()), timeoutMs);
  };
  const canceled = new Promise((_, reject) => {
    abort = () => reject(signal.reason);
    signal.addEventListener("abort", abort, {once: true});
  });
  const read = async () => {
    let step = "1";
    for (;;) {
      signal.throwIfAborted();
      const response = await readStep(step, signal);
      if (signal.aborted) void response.body?.cancel().catch(() => {});
      signal.throwIfAborted();
      if (response.status !== 202) {
        if (response.redirected || response.ok && response.status !== 200) {
          void response.body?.cancel().catch(() => {});
          throw invalidReadProgress();
        }
        const result = await finish(response, signal);
        signal.throwIfAborted();
        return result;
      }
      const next = await readProgressToken(response, signal);
      signal.throwIfAborted();
      if (continuations.has(next)) throw invalidReadProgress();
      continuations.add(next);
      step = next;
      onAdvance?.();
      renew();
    }
  };
  try {
    renew();
    return await Promise.race([read(), canceled]);
  } finally {
    clearTimeout(timer);
    signal.removeEventListener("abort", abort);
    continuations.clear();
  }
}

export function createConversationClient(options) {
  const target = conversationTarget(options);
  const fetchRequest = options.fetch || globalThis.fetch.bind(globalThis);
  const request = async (operation, init = {}, expectedStatus, onAdvance) => {
    const headers = {...(init.headers || {})};
    if (init.body !== undefined) headers["Content-Type"] = "application/json";
    const reading = !init.method || init.method === "GET";
    const directoryMutation = operation === "goal?view=directory" && init.method === "POST";
    const goalRead = reading && (operation === "goal" || operation.startsWith("goal?"));
    const combinedGoalRead = reading && (operation === goalObjectiveOpen || operation === goalDetailsOpen);
    const directoryRead = goalRead && operation.startsWith("goal?view=directory");
    const deadlineMs = goalRead ? Math.min(refreshPolicy.readDeadlineMs, refreshPolicy.transcriptDeadlineMs / 2) : 35_000;
    const deadlineError = directoryRead ? newGoalDirectoryReadDeadline : undefined;
    const eligibleStep = reading && (operation === "thread/page" || operation.startsWith("thread/page?cursor=") ||
      operation === goalDetailsOpen || operation.startsWith("goal?view=directory&scope="));
    const fetchReply = async (signal, step) => {
      try {
        return await fetchRequest(joinURLPath(target.apiBase, operation), {
          credentials: "same-origin", ...init, signal,
          ...(step ? {redirect: "error"} : {}),
          headers: step ? {...headers, [readStepHeader]: step} : headers,
        });
      } catch (error) {
        if (combinedGoalRead && error instanceof TypeError && error.status === undefined) {
          signal.throwIfAborted();
          throw newGoalObjectiveReadInterruption(error);
        }
        throw error;
      }
    };
    const parseReply = async (response, signal) => {
      if (eligibleStep && response.status === 202) {
        void response.body?.cancel().catch(() => {});
        throw invalidReadProgress();
      }
      const payload = await response.json().catch(error => {
        // An unreadable success can be an interrupted protected write.
        // An HTTP refusal still carries its status even without a body.
        if (combinedGoalRead && response.ok) {
          signal.throwIfAborted();
          throw newGoalObjectiveReadInterruption(error);
        }
        return {};
      });
      signal?.throwIfAborted();
      if (!response.ok) {
        const error = new Error(payload.error || `Request failed (${response.status})`);
        error.status = response.status;
        error.code = typeof payload.code === "string" ? payload.code : "";
        error.notSent = payload.notSent === true;
        error.notQueued = payload.notQueued === true;
        error.proof = payload.proof;
		error.snapshot = payload.snapshot;
		error.stop = payload.stop;
        error.retryable = payload.retryable === true;
        error.pending = payload.pending === true;
        error.clientUserMessageId = typeof payload.clientUserMessageId === "string" ? payload.clientUserMessageId : "";
        error.delivery = typeof payload.delivery === "string" ? payload.delivery : "";
        throw error;
      }
      if (expectedStatus !== undefined && response.status !== expectedStatus) {
        throw new Error("Missing durable delivery acknowledgement");
      }
      return payload;
    };
    const signals = [options.signal, init.signal].filter(Boolean);
    if (eligibleStep && options.readSteps === true) {
      const owner = signals.length ? AbortSignal.any(signals) : undefined;
      let advanced = false;
      try {
        return await readConversationSteps((step, signal) => fetchReply(signal, step), parseReply, {
          signal: owner, timeoutMs: operation === goalDetailsOpen && init.signal ? ownerReadLifetime : deadlineMs,
          deadlineError,
          onAdvance() {
            advanced = true;
            onAdvance?.();
          },
        });
      } catch (error) {
        if (goalRead && advanced) markAdvancingGoalReadFailure(error);
        throw error;
      }
    }
    const deadline = reading || directoryMutation ? new AbortController() : null;
    const timer = deadline ? setTimeout(() => deadline.abort(
      deadlineError?.() ?? new Error("Conversation request timed out")), deadlineMs) : null;
    if (deadline) signals.push(deadline.signal);
    const signal = signals.length ? AbortSignal.any(signals) : undefined;
    let abortListener;
    const perform = async () => parseReply(await fetchReply(signal), signal);
    try {
      if (!goalRead && !directoryMutation) return await perform();
      // Release a joined refresh or explicit goal control even if fetch or
      // response parsing ignores the composed abort signal.
      const canceled = new Promise((_, reject) => {
        abortListener = () => reject(signal.reason);
        if (signal.aborted) abortListener();
        else signal.addEventListener("abort", abortListener, {once: true});
      });
      return await Promise.race([
        Promise.resolve().then(() => { signal.throwIfAborted(); return perform(); }), canceled,
      ]);
    } finally {
      clearTimeout(timer);
      if (abortListener) signal.removeEventListener("abort", abortListener);
    }
  };
  const read = (operation, options = {}) => request(operation, {signal: options.signal}, undefined, options.onAdvance);
  const client = {
    thread: (options) => read("thread", options),
    threadPage: ({cursor, signal, onAdvance} = {}) => read(
      cursor ? `thread/page?cursor=${encodeURIComponent(cursor)}` : "thread/page", {signal, onAdvance}),
    activity: (options) => read("activity", options),
    provider: (options) => read("provider", options),
	goal: (options) => read("goal", options),
	goalPage: async ({cursor, accounting = false, signal} = {}) => {
	  if (cursor !== undefined && (typeof cursor !== "string" || !goalDirectoryToken.test(cursor))) {
	    throw new TypeError("Invalid goal directory cursor");
	  }
	  const query = new URLSearchParams({view: "directory"});
	  if (cursor !== undefined) query.set("cursor", cursor);
	  if (accounting) query.set("accounting", "true");
	  return validateGoalPage(await read(`goal?${query}`, {signal}), cursor, accounting);
	},
	goalPageWithObjective: async ({signal} = {}) => {
	  const payload = await read(goalObjectiveOpen, {signal});
	  if (!exactObjectKeys(payload, ["scope", "goals", "next", "objective"])) {
	    throw new Error("Invalid goal directory response");
	  }
	  const {objective, ...page} = payload;
	  validateGoalPage(page, undefined, true);
	  const row = automaticGoalSelection(page);
	  if (row) validateGoalField(objective, {scope: page.scope, id: row.id, field: "objective"});
	  else if (objective !== null) throw new Error("Invalid goal field response");
	  return payload;
	},
	...(options.readSteps === true ? {async goalPageWithDetails({signal} = {}) {
	  const payload = await read(goalDetailsOpen, {signal});
	  if (!exactObjectKeys(payload, ["scope", "goals", "next", "fields"]) || !Array.isArray(payload.fields)) {
	    throw new Error("Invalid goal directory response");
	  }
	  const {fields, ...page} = payload;
	  validateGoalPage(page, undefined, true);
	  const pair = blockedGoalPair(page);
	  const single = pair ? null : automaticGoalSelection(page);
	  const selections = pair ? [...goalDirectoryFields].flatMap(field => pair.map(row => ({id: row.id, field}))) :
	    single ? [{id: single.id, field: "objective"}] : [];
	  if (fields.length !== selections.length) throw new Error("Invalid goal field response");
	  selections.forEach((selection, index) => validateGoalField(fields[index], {scope: page.scope, ...selection}));
	  return payload;
	}} : {}),
	goalField: async ({scope, id, field, signal} = {}) => {
	  if (typeof scope !== "string" || !goalDirectoryToken.test(scope) || typeof id !== "string" ||
	      !goalDirectoryID.test(id) || typeof field !== "string" || !goalDirectoryFields.has(field)) {
	    throw new TypeError("Invalid goal field selection");
	  }
	  const selection = {scope, id, field};
	  const query = `view=directory&scope=${encodeURIComponent(scope)}&id=${id}&field=${field}`;
	  return validateGoalField(await read(`goal?${query}`, {signal}), selection);
	},
	mutateGoalDirectory: async (change, {signal} = {}) => {
	  const {scope, id, action} = change;
	  const creating = action === "create";
	  if (typeof scope !== "string" || !goalDirectoryToken.test(scope) ||
	      (creating ? id !== undefined : typeof id !== "string" || !goalDirectoryID.test(id))) {
	    throw new TypeError("Invalid goal directory selection");
	  }
	  const result = await request("goal?view=directory", {method: "POST", body: JSON.stringify(change), signal});
	  if (!exactObjectKeys(result, ["scope", "id"]) || typeof result.scope !== "string" ||
	      !goalDirectoryToken.test(result.scope) || typeof result.id !== "string" ||
	      !goalDirectoryID.test(result.id) || !creating && result.id !== id) {
	    throw new Error("Invalid goal change result");
	  }
	  return result;
	},
	mutateGoal: (change, options = {}) => request("goal", {method: "POST", body: JSON.stringify(change), signal: options.signal}),
    workerProvider: (options) => read("worker-provider", options),
    workerProviderModels: (providerId, options) => read(
      `worker-provider/models?providerId=${encodeURIComponent(providerId)}`, options,
    ),
    changeWorkerProvider: (change, options = {}) => request("worker-provider", {
      method: "POST", body: JSON.stringify(change), signal: options.signal,
    }),
    workerProviderOperation: (operationId, options) => read(
      `worker-provider/operation?operationId=${encodeURIComponent(operationId)}`, options,
    ),
    retry: (options) => read("retry", options),
    setRetryEnabled: (enabled) => request("retry/enabled", {method: "POST", body: JSON.stringify({enabled})}),
    cancelRetry: () => request("retry/cancel", {method: "POST", body: "{}"}),
    retryActivity: (options) => read("retry/activity", options),
    retryNow: (token) => request("retry/now", {method: "POST", body: JSON.stringify({token})}),
    stopRetry: (token) => request("retry/stop", {method: "POST", body: JSON.stringify({token})}),
    pending: async (options) => (await read("pending", options)) || [],
    deliveries: (options) => read("deliveries", options),
    delivery: (id, options) => read(`deliveries/${encodeOpaquePathSegment(id, "delivery id")}`, options),
    admitDelivery: (input) => request("deliveries", {method: "POST", body: JSON.stringify(input)}),
    deliveriesV2: async ({scope, signal} = {}) => validateDeliveryCollectionV2(await read("deliveries", {signal}), scope),
    deliveryV2: async (id, {scope, signal} = {}) => validateDeliveryStatusV2(
      await read(`deliveries/${encodeOpaquePathSegment(id, "delivery id")}`, {signal}), scope, id,
    ),
    admitDeliveryV2: async (input, {scope, signal} = {}) => {
      const status = validateDeliveryStatusV2(await request("deliveries", {
        method: "POST", body: JSON.stringify(input), signal,
      }, 202), scope, input.clientUserMessageId);
      if (status.mode !== undefined && status.mode !== input.mode) throw new Error("Delivery mode changed");
      return status;
    },
    dropDeliveryV2: async (id, {scope, signal} = {}) => validateDeliveryStatusV2(
      await request(`deliveries/${encodeOpaquePathSegment(id, "delivery id")}`, {method: "DELETE", signal}), scope, id,
    ),
    models: async (options) => (await read("models", options)) || [],
    modes: async (options) => (await read("collaboration-modes", options)) || [],
    queue: async (options) => (await read("queue", options)) || [],
    mutateQueue: (attempt, {signal} = {}) => request("queue/mutate", {
      method: "POST", signal, body: JSON.stringify(attempt),
    }),
    reconcileQueue: (options = {}) => request("queue/reconcile", {method: "POST", body: "{}", signal: options.signal}),
    message: (message, clientUserMessageId, retry = false, attachments = [], delivery = undefined) => request("message", {
      method: "POST", body: JSON.stringify({message, clientUserMessageId, retry, ...(delivery ? {delivery} : {}), ...(attachments.length ? {attachmentIds: attachmentIDs(attachments)} : {})}),
    }),
    acknowledgeMessages: (acknowledgements) => request("message-ack", {
      method: "POST", body: JSON.stringify({acknowledgements}),
    }),
    queueMessage: (message, clientUserMessageId, attachments = []) => request("queue", {
      method: "POST", body: JSON.stringify({message, clientUserMessageId, ...(attachments.length ? {attachmentIds: attachmentIDs(attachments)} : {})}),
    }),
    deleteQueued: (id) => request(
      `queue/${encodeOpaquePathSegment(id, "queued message id")}`, {method: "DELETE"},
    ),
    startQueue: (queuedSubmissionId) => request("queue/start", {
      method: "POST", body: JSON.stringify({
        queuedSubmissionId: validateOpaquePathSegment(queuedSubmissionId, "queued message id"),
      }),
    }),
    currentSettings: (options) => read("settings", options),
    settings: (model, reasoningEffort, collaborationMode, daybreakEnabled) => {
      const body = {};
      if (model !== undefined) body.model = model;
      if (reasoningEffort !== undefined) body.reasoningEffort = reasoningEffort;
      if (collaborationMode !== undefined) body.collaborationMode = collaborationMode;
      if (daybreakEnabled !== undefined) body.daybreakEnabled = daybreakEnabled;
      return request("settings", {method: "POST", body: JSON.stringify(body)});
    },
    interrupt: () => request("interrupt", {method: "POST", body: "{}"}),
    respond: (id, payload) => request("respond", {
      method: "POST", body: JSON.stringify({id, ...payload}),
    }),
    snooze: (id, token) => request("respond", {
      method: "POST", body: JSON.stringify({id, snooze: true, ...(token ? {token} : {})}),
    }),
    eventsPath: () => joinURLPath(target.apiBase, "events"),
  };
  conversationTargetIdentities.set(client, target);
  return client;
}

export function transcriptEntryKey(entry, index = 0, entries = []) {
  const turnID = entry?.turnId || "";
  const itemID = entry?.itemId || "";
  if (turnID && itemID) return JSON.stringify([turnID, itemID]);
  if (turnID && entry?.kind === "error") return JSON.stringify([turnID, "turn-error"]);
  let occurrence = 0;
  for (let priorIndex = 0; priorIndex < index; priorIndex += 1) {
    const prior = entries[priorIndex];
    if (!prior?.itemId && (prior?.turnId || "") === turnID &&
        (prior?.kind || "") === (entry?.kind || "")) occurrence += 1;
  }
  return JSON.stringify([turnID, itemID, entry?.kind || "", occurrence]);
}

function readAssistantPreview(value) {
  if (typeof value?.generation !== "string" || !value.generation || value.generation.length > 128 ||
      /[^A-Za-z0-9_-]/.test(value.generation) || !Number.isSafeInteger(value.revision) || value.revision <= 0 ||
      !Array.isArray(value.items) || value.items.length > 100) {
    throw new Error("Invalid assistant preview");
  }
  const seen = new Set(), encoder = new TextEncoder();
  const items = value.items.map(item => {
    if (typeof item?.itemId !== "string" || !item.itemId || encoder.encode(item.itemId).length > 256 ||
        /[\x00-\x1f\x7f-\x9f]/.test(item.itemId) || seen.has(item.itemId) ||
        typeof item.text !== "string" || encoder.encode(item.text).length > 16 * 1024 ||
        (item.clipped !== undefined && item.clipped !== true) ||
        (item.html !== undefined && typeof item.html !== "string")) {
      throw new Error("Invalid assistant preview item");
    }
    seen.add(item.itemId);
    return {itemId: item.itemId, text: item.text, ...(item.clipped ? {clipped: true} : {}),
      ...(item.html ? {html: item.html} : {})};
  });
  return {generation: value.generation, revision: value.revision, items};
}

export async function readTranscriptPage(client, {signal, cursor, legacy = false, expectedThreadId, onPageFallback} = {}) {
  const readLegacy = async () => {
    const thread = await client.thread({signal});
    if (!thread?.threadId || typeof thread.status !== "string" || !thread.status ||
        (expectedThreadId && thread.threadId !== expectedThreadId) ||
        !Array.isArray(thread.entries)) throw new Error("Invalid conversation response");
    const {assistantPreview, ...durable} = thread;
    return {...durable, legacy: true, hasOlder: false, olderCursor: null};
  };
  if (legacy || typeof client.threadPage !== "function") {
    if (cursor) throw new Error("Older history is unavailable on this server");
    return readLegacy();
  }
  let page;
  try {
    page = await client.threadPage({cursor, signal});
  } catch (error) {
    if (cursor || (error.status !== 404 &&
        !(error.status === 501 && error.code === "transcript_paging_unavailable"))) throw error;
    signal?.throwIfAborted();
    onPageFallback?.(error);
    return readLegacy();
  }
  if (!page?.threadId || typeof page.status !== "string" || !page.status ||
      (expectedThreadId && page.threadId !== expectedThreadId) ||
      !Array.isArray(page.entries) || page.entries.length > 100 || typeof page.hasOlder !== "boolean" ||
      (page.hasOlder && (typeof page.olderCursor !== "string" || !page.olderCursor || page.olderCursor === cursor))) {
    throw new Error("Invalid conversation page");
  }
  const {assistantPreview, ...durable} = page;
  const preview = !cursor && assistantPreview !== undefined ? {assistantPreview: readAssistantPreview(assistantPreview)} : {};
  return {...durable, ...preview, legacy: false, requestCursor: cursor || null};
}

export function createTranscriptHistory(options = {}) {
  const {keyFor = transcriptEntryKey} = options;
  const policy = {...refreshPolicy, ...options.policy};
  let threadId = "", rows = [], initialized = false, legacy = false;
  let olderCursor = null, hasOlder = false, gapCursor = null, gapStart = -1;
  let repairCursor = null, repairTarget = "", lastActiveRepair = -Infinity, cursorReset = false;
  let resetRecovery = null, repairVersion = 0;
  let previewRows = null, previewPosition = null, previewVersion = 0, previewSourceVersion = 0;
  const citationPages = new Map();
  const rememberCitations = (page) => {
    if (!page.requestCursor) return;
    if (page.entries.some(entry => entry.citationsPending)) citationPages.set(page.requestCursor, true);
    else citationPages.delete(page.requestCursor);
  };
  const pairs = (entries) => {
    const seen = new Set();
    return entries.map((entry, index) => {
      const key = keyFor(entry, index, entries);
      if (seen.has(key)) throw new Error("Conversation page repeated an entry");
      seen.add(key);
      return {key, entry};
    });
  };
  const distinct = (...groups) => {
    const seen = new Set();
    return groups.flat().filter((row) => {
      if (seen.has(row.key)) return false;
      seen.add(row.key);
      return true;
    });
  };
  const changes = (incoming, before = rows) => {
    const previous = new Map(before.map((row) => [row.key, row.entry]));
    return new Set(incoming.filter((row) => !previous.has(row.key) ||
      JSON.stringify(previous.get(row.key)) !== JSON.stringify(row.entry)).map((row) => row.key));
  };
  const updateRows = (incoming) => {
    const updates = new Map(incoming.map((row) => [row.key, row]));
    rows = rows.map((row) => updates.get(row.key) || row);
  };
  const clearAssistantPreview = () => {
    previewVersion++;
    const changed = Boolean(previewRows?.length);
    previewRows = null;
    return changed;
  };
  const applyAssistantPreview = (preview) => {
    if (!preview) {
      clearAssistantPreview();
      return [];
    }
    previewVersion++;
    if (previewPosition?.generation === preview.generation &&
        previewPosition.revision === preview.revision && previewRows !== null) return [];
    const incoming = pairs(preview.items.map(({itemId, text, clipped, html}) => ({
      itemId, kind: "agentMessage", text, ...(html ? {html} : {}), ...(clipped ? {displayText: text + "…"} : {}),
    })));
    const changed = changes(incoming, previewRows || []);
    // Only a known generation can establish that a cursor read started
    // against a different source.
    if (previewPosition && previewPosition.generation !== preview.generation) previewSourceVersion++;
    previewPosition = {generation: preview.generation, revision: preview.revision};
    previewRows = incoming;
    return changed;
  };
  const clear = (nextThread = "") => {
    citationPages.clear();
    clearAssistantPreview();
    previewSourceVersion++;
    previewPosition = null;
    threadId = nextThread; rows = []; initialized = false; legacy = false;
    olderCursor = null; hasOlder = false; gapCursor = null; gapStart = -1;
    repairCursor = null; repairTarget = ""; cursorReset = false; resetRecovery = null;
    repairVersion++;
    lastActiveRepair = -Infinity;
  };
  const displayResetRows = () => {
    const updates = new Map(resetRecovery.freshRows.map((row) => [row.key, row]));
    return distinct(resetRecovery.baseRows, resetRecovery.freshRows)
      .map((row) => updates.get(row.key) || row);
  };
  const completeReset = (page) => {
    rows = resetRecovery.freshRows;
    resetRecovery = null;
    repairVersion++;
    olderCursor = page.hasOlder ? page.olderCursor : null;
    hasOlder = Boolean(page.hasOlder);
    gapStart = -1; gapCursor = null; repairTarget = ""; repairCursor = null;
  };
  const applyNewest = (page, now = Date.now(), expectedPreviewVersion = previewVersion) => {
    if (!page?.threadId || !Array.isArray(page.entries)) throw new Error("Invalid conversation page");
    // A request started before a newer snapshot or local clear cannot
    // republish an older generation, including a snapshot with no overlay.
    if (expectedPreviewVersion !== previewVersion) return null;
    const reset = threadId !== page.threadId;
    const preview = page.legacy ? undefined : page.assistantPreview;
    if (!reset && preview && previewPosition?.generation === preview.generation &&
        preview.revision < previewPosition.revision) return null;
    if (reset) clear(page.threadId);
    rememberCitations(page);
    const incoming = pairs(page.entries);
    const changed = changes(incoming);
    const previewChanges = applyAssistantPreview(preview);
    if (!initialized || page.legacy) {
      if (initialized) repairVersion++;
      rows = incoming;
      olderCursor = page.olderCursor || null;
      hasOlder = Boolean(page.hasOlder);
      gapStart = -1; gapCursor = null; repairCursor = null; repairTarget = "";
      cursorReset = false; resetRecovery = null;
    } else if (cursorReset || resetRecovery) {
      const before = rows;
      if (cursorReset) {
        resetRecovery = {boundaryKey: rows[0]?.key || "", baseRows: rows,
          freshRows: [], cursor: null, newestKeys: new Set()};
        cursorReset = false;
        repairVersion++;
      }
      const recovery = resetRecovery;
      if (!page.hasOlder) {
        recovery.freshRows = incoming;
        completeReset(page);
      } else {
        const current = new Map(recovery.freshRows.map((row, index) => [row.key, index]));
        const overlap = incoming.find((row) => current.has(row.key));
        if (recovery.freshRows.length && !overlap) {
          recovery.freshRows = incoming;
          recovery.cursor = page.olderCursor;
          recovery.newestKeys = new Set();
          repairVersion++;
        } else if (overlap) {
          recovery.freshRows = distinct(recovery.freshRows.slice(0, current.get(overlap.key)), incoming);
        } else {
          recovery.freshRows = incoming;
          recovery.cursor = page.olderCursor;
        }
        incoming.forEach((row) => recovery.newestKeys.add(row.key));
        if (!recovery.boundaryKey || recovery.freshRows.some((row) => row.key === recovery.boundaryKey)) {
          completeReset(page);
        } else {
          rows = displayResetRows();
          olderCursor = null; hasOlder = false;
        }
      }
      updateRows(incoming);
      legacy = false;
      return {changed: new Set([...changes(rows, before), ...previewChanges]), reset};
    } else {
      const current = new Map(rows.map((row, index) => [row.key, index]));
      const firstOverlap = incoming.find((row) => current.has(row.key));
      if (!page.hasOlder) {
        repairVersion++;
        rows = incoming;
        olderCursor = null; hasOlder = false; gapStart = -1; gapCursor = null;
        repairTarget = ""; repairCursor = null; cursorReset = false;
      } else if (firstOverlap) {
        const index = current.get(firstOverlap.key);
        rows = distinct(rows.slice(0, index), incoming);
        if (gapStart >= 0 && index < gapStart) {
          gapStart = -1; gapCursor = null;
        } else if (gapStart >= 0) {
          gapCursor = page.olderCursor || null;
        }
      } else if (incoming.length) {
        if (gapStart < 0) gapStart = rows.length;
        rows = distinct(rows, incoming);
        gapCursor = page.olderCursor;
      } else if (page.hasOlder && rows.length) {
        if (gapStart < 0) gapStart = rows.length;
        gapCursor = page.olderCursor || null;
      }
    }
    updateRows(incoming);
    legacy = Boolean(page.legacy);
    if (!initialized) {
      olderCursor = page.olderCursor || null;
      hasOlder = Boolean(page.hasOlder);
    }
    initialized = true;
    if (!legacy && gapStart < 0 && !repairTarget && page.olderCursor &&
        now - lastActiveRepair >= policy.historyRepairMs) {
      const newest = new Set(incoming.map((row) => row.key));
      // Pending citations still need repair after a completed row leaves the
      // newest page. Keep the current target until pagination reaches it.
      const active = rows.find((row) => !newest.has(row.key) &&
        (row.entry.citationsPending || (row.entry.turnStatus &&
        !["completed", "failed", "interrupted", "error"].includes(row.entry.turnStatus))));
      if (active) {
        repairTarget = active.key;
        repairCursor = page.olderCursor;
        lastActiveRepair = now;
      }
    }
    for (const key of previewChanges) changed.add(key);
    return {changed, reset};
  };
  const applyOlder = (page) => {
    if (page.threadId !== threadId || !Array.isArray(page.entries)) throw new Error("Conversation history changed");
    rememberCitations(page);
    const incoming = pairs(page.entries);
    const changed = changes(incoming);
    rows = distinct(incoming, rows);
    updateRows(incoming);
    olderCursor = page.olderCursor || null;
    hasOlder = Boolean(page.hasOlder);
    return {changed};
  };
  const applyRepair = (page) => {
    if (page.threadId !== threadId || !Array.isArray(page.entries)) throw new Error("Conversation history changed");
    rememberCitations(page);
    const incoming = pairs(page.entries);
    if (resetRecovery) {
      const before = rows, recovery = resetRecovery;
      const current = new Map(recovery.freshRows.map((row) => [row.key, row]));
      const authoritative = incoming.map((row) => recovery.newestKeys.has(row.key) ? current.get(row.key) || row : row);
      recovery.freshRows = distinct(authoritative, recovery.freshRows);
      if (!page.hasOlder || (recovery.boundaryKey &&
          recovery.freshRows.some((row) => row.key === recovery.boundaryKey))) {
        completeReset(page);
      } else {
        recovery.cursor = page.olderCursor;
        rows = displayResetRows();
      }
      return {changed: changes(rows, before)};
    }
    const changed = changes(incoming);
    if (gapStart >= 0) {
      const old = new Map(rows.slice(0, gapStart).map((row, index) => [row.key, index]));
      const overlap = incoming.find((row) => old.has(row.key));
      if (overlap) {
        rows = distinct(rows.slice(0, old.get(overlap.key)), incoming, rows.slice(old.get(overlap.key)));
        gapStart = -1; gapCursor = null;
      } else if (page.hasOlder) {
        rows = distinct(rows.slice(0, gapStart), incoming, rows.slice(gapStart));
        gapStart += incoming.filter((row) => !old.has(row.key)).length;
        gapCursor = page.olderCursor;
      } else {
        rows = distinct(incoming, rows.slice(gapStart));
        gapStart = -1; gapCursor = null; olderCursor = null; hasOlder = false;
      }
    } else if (repairTarget) {
      const updates = new Map(incoming.map((row) => [row.key, row]));
      rows = rows.map((row) => updates.get(row.key) || row);
      if (updates.has(repairTarget) || !page.hasOlder) {
        repairTarget = ""; repairCursor = null;
      } else repairCursor = page.olderCursor;
    }
    updateRows(incoming);
    return {changed};
  };
  return {
    applyNewest, applyOlder, applyRepair, clear, clearAssistantPreview,
    invalidateCursor() {
      citationPages.clear();
      cursorReset = true; olderCursor = null; hasOlder = false;
      gapStart = -1; gapCursor = null; repairCursor = null; repairTarget = "";
      resetRecovery = null; repairVersion++;
    },
    get threadId() { return threadId; },
    get entries() { return rows.map((row) => row.entry); },
    get rows() { return rows; },
    get displayRows() {
      if (!previewRows?.length) return rows;
      // An exact terminal ID supersedes the preview. Keep all durable rows and
      // their occurrence keys, even when historical IDs are ambiguous.
      const visible = new Map(previewRows.map(row => [row.entry.itemId, row]));
      for (const {entry} of rows) {
        if (entry.kind === "agentMessage" && !entry.turnId) visible.delete(entry.itemId);
      }
      return visible.size ? distinct(rows, [...visible.values()]) : rows;
    },
    get previewVersion() { return previewVersion; },
    get previewSourceVersion() { return previewSourceVersion; },
    get initialized() { return initialized; },
    get legacy() { return legacy; },
    get olderCursor() { return olderCursor; },
    get hasOlder() { return hasOlder; },
    get gap() { return Boolean(resetRecovery) || gapStart >= 0 || Boolean(repairTarget) || cursorReset; },
    get repairCursor() { return resetRecovery?.cursor || (gapStart >= 0 ? gapCursor : repairCursor) || citationPages.keys().next().value; },
    get citationsPending() { return citationPages.size > 0; },
    get repairVersion() { return repairVersion; },
  };
}

function absoluteSameOriginPath(value, name) {
  if (typeof value !== "string" || !value.startsWith("/") ||
      /[\u0000-\u001f\u007f]/.test(value) || value.includes("?") || value.includes("#") ||
      value.includes("\\") || value.includes("%") ||
      !/^[A-Za-z0-9/._~!$&'()*+,;=:@-]+$/.test(value)) {
    throw new TypeError(`${name} must be an absolute URL path`);
  }
  if (value.includes("//")) {
    throw new TypeError(`${name} must be a canonical absolute URL path`);
  }
  const base = new URL("https://codex-web.invalid/");
  const resolved = new URL(value, base);
  if (resolved.origin !== base.origin) {
    throw new TypeError(`${name} must be an absolute same-origin URL path`);
  }
  if (resolved.pathname !== value) {
    throw new TypeError(`${name} must be a canonical absolute URL path`);
  }
  return resolved.pathname.length > 1 ? resolved.pathname.replace(/\/$/, "") : "/";
}

function joinURLPath(base, suffix) {
  return `${base === "/" ? "" : base}/${suffix}`;
}

function validateOpaquePathSegment(value, name) {
  if (typeof value !== "string" || !value || value === "." || value === ".." ||
      value.includes("/") || value.includes("\0")) {
    throw new TypeError(`${name} is invalid`);
  }
  try {
    encodeURIComponent(value);
  } catch {
    throw new TypeError(`${name} is invalid`);
  }
  if (new TextEncoder().encode(value).byteLength > 256) {
    throw new TypeError(`${name} is invalid`);
  }
  return value;
}

function encodeOpaquePathSegment(value, name) {
  return encodeURIComponent(validateOpaquePathSegment(value, name));
}

function conversationTarget(options) {
  if (!options || typeof options.id !== "string" || !options.id) {
    throw new TypeError("conversation id is required");
  }
  const encodedID = encodeOpaquePathSegment(options.id, "conversation id");
  const basePath = absoluteSameOriginPath(
    options.basePath === undefined ? "/codex" : options.basePath, "basePath",
  );
  const apiBase = options.conversationPath === undefined ?
    joinURLPath(basePath, `conversations/${encodedID}`) :
    absoluteSameOriginPath(options.conversationPath, "conversationPath");
  let durableNamespace;
  if (options.durableNamespace === undefined) {
    durableNamespace = options.conversationPath ? `path:${apiBase}` :
      `${basePath}:${encodedID}`;
  } else if (typeof options.durableNamespace !== "string" || !options.durableNamespace ||
      /[\u0000-\u001f\u007f]/.test(options.durableNamespace)) {
    throw new TypeError("durableNamespace must be a non-empty printable string");
  } else {
    durableNamespace = `namespace:${encodeURIComponent(options.durableNamespace)}`;
  }
  return Object.freeze({apiBase, basePath, durableNamespace, id: options.id});
}

const durableAttemptIDPattern =
  /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

// This is the browser persistence boundary shared by the standalone UI and
// application-owned integrations. A store can retain one attempt at a fixed
// compatibility key or multiple attempts below an application-owned prefix.
// All writes and removals are read back before they report success.
export function createDurableAttemptStore(options) {
  const storage = options?.storage;
  const singletonKey = options?.key;
  const prefix = options?.prefix;
  if ((typeof singletonKey === "string") === (typeof prefix === "string")) {
    throw new TypeError("exactly one durable storage key or prefix is required");
  }
  if (!(singletonKey || prefix)) throw new TypeError("durable storage key is required");
  const encode = options?.encode || ((attempt) => attempt);
  const decode = options?.decode || ((id, value) => ({...value, id}));
  const storageFunctionsAvailable = () => storage &&
    ["getItem", "setItem", "removeItem"].every((name) => typeof storage[name] === "function");
  const probeKey = singletonKey ? `${singletonKey}:probe` : `${prefix}probe`;
  const keyFor = (id) => singletonKey || `${prefix}${id}`;
  const keys = () => {
    if (!storageFunctionsAvailable()) return null;
    if (singletonKey) return [singletonKey];
    if (typeof storage.length !== "number" || typeof storage.key !== "function") return null;
    try {
      const found = [];
      for (let index = 0; index < storage.length; index += 1) {
        const key = storage.key(index);
        if (typeof key === "string" && key.startsWith(prefix)) found.push(key);
      }
      return found.sort();
    } catch (_error) {
      return null;
    }
  };
  const available = () => {
    if (!storageFunctionsAvailable()) return false;
    try {
      const previous = storage.getItem(probeKey);
      storage.setItem(probeKey, "available");
      if (storage.getItem(probeKey) !== "available") return false;
      if (previous === null) {
        storage.removeItem(probeKey);
        return storage.getItem(probeKey) === null;
      }
      storage.setItem(probeKey, previous);
      return storage.getItem(probeKey) === previous;
    } catch (_error) {
      return false;
    }
  };
  const load = () => {
    const storedKeys = keys();
    if (storedKeys === null) return null;
    try {
      const attempts = [];
      for (const key of storedKeys) {
        const encoded = storage.getItem(key);
        if (encoded === null) continue;
        const value = JSON.parse(encoded);
        const id = singletonKey ? value?.id : key.slice(prefix.length);
        if (!durableAttemptIDPattern.test(id)) return null;
        const attempt = decode(id, value);
        if (!attempt || attempt.id !== id) return null;
        attempts.push(attempt);
      }
      return attempts;
    } catch (_error) {
      return null;
    }
  };
  const store = (attempt) => {
    if (!storageFunctionsAvailable() || !attempt ||
        !durableAttemptIDPattern.test(attempt.id)) return false;
    try {
      const encoded = JSON.stringify(encode(attempt));
      const key = keyFor(attempt.id);
      storage.setItem(key, encoded);
      return storage.getItem(key) === encoded;
    } catch (_error) {
      return false;
    }
  };
  const remove = (id) => {
    if (!storageFunctionsAvailable() || !durableAttemptIDPattern.test(id)) return false;
    try {
      const key = keyFor(id);
      storage.removeItem(key);
      return storage.getItem(key) === null;
    } catch (_error) {
      return false;
    }
  };
  const clear = () => {
    const storedKeys = keys();
    if (storedKeys === null) return false;
    try {
      for (const key of storedKeys) storage.removeItem(key);
      return storedKeys.every((key) => storage.getItem(key) === null);
    } catch (_error) {
      return false;
    }
  };
  return {available, clear, load, remove, store};
}

function pendingAttemptStore(storage, key) {
  return createDurableAttemptStore({
    storage,
    key,
    decode: (id, value) => {
      if (!value || typeof value.message !== "string" || (!value.message.trim() && !value.attachmentIds?.length)) return null;
      const attachments = attachmentIDs(value.attachmentIds);
      return {
        id,
        message: value.message,
        ...(attachments.length ? {attachmentIds: attachments} : {}),
        receipt: value.receipt && typeof value.receipt === "object" ? value.receipt : null,
		...(value.retryable === true ? {retryable: true} : {}),
      };
    },
    encode: (attempt) => attempt,
  });
}

function parsePending(store) {
  const attempts = store.load();
  if (attempts === null || attempts.length > 1) {
    throw new Error("Stored conversation operation is invalid; clear it before retrying");
  }
  return attempts[0] || null;
}

export function createDurableSender(options) {
  if (!options?.client) throw new TypeError("conversation client is required");
  const storage = options.storage;
  const clientTarget = conversationTargetIdentities.get(options.client);
  const hasExplicitTarget = options.basePath !== undefined ||
    options.conversationPath !== undefined || options.durableNamespace !== undefined;
  if (!clientTarget && !hasExplicitTarget) {
    throw new TypeError("a custom conversation client requires an explicit durable target");
  }
  let target = clientTarget;
  if (!target || hasExplicitTarget) {
    target = conversationTarget(options);
    if (clientTarget && target.durableNamespace !== clientTarget.durableNamespace) {
      throw new TypeError("durable sender target does not match the conversation client");
    }
  } else if (options.id !== undefined && options.id !== clientTarget.id) {
    throw new TypeError("durable sender id does not match the conversation client");
  }
  const sendKey = `codex-web:send:${target.durableNamespace}`;
  const queueKey = `codex-web:queue:${target.durableNamespace}`;
  const sendStore = pendingAttemptStore(storage, sendKey);
  const queueStore = pendingAttemptStore(storage, queueKey);
  if (!sendStore.available()) throw new Error("Durable browser storage is unavailable");
  const randomUUID = options.randomUUID || (() => globalThis.crypto.randomUUID());
  const save = (store, value) => {
    if (!store.store(value)) {
      throw new Error("Durable browser storage did not retain the operation");
    }
  };
  const submit = async (kind, text, attachments = []) => {
    const ids = attachmentIDs(attachments);
    const store = kind === "send" ? sendStore : queueStore;
    const otherStore = kind === "send" ? queueStore : sendStore;
    const message = String(text || "").trim();
    if (!message && !ids.length) throw new Error("Enter a message or attach files first");
    if (parsePending(otherStore)) {
      throw new Error("Finish the pending conversation operation before starting another one");
    }
    let attempt = parsePending(store);
    if (attempt && (attempt.message !== message || !sameAttachments(attempt.attachmentIds, ids))) {
      throw new Error(`Retry the pending ${kind} operation before submitting another message`);
    }
    const retry = Boolean(attempt);
    if (!attempt) {
      attempt = {id: randomUUID(), message, receipt: null, ...(ids.length ? {attachmentIds: ids} : {})};
      save(store, attempt);
    }
    if (kind === "queue") {
      let entry;
      try {
        entry = await options.client.queueMessage(attempt.message, attempt.id, attempt.attachmentIds || []);
      } catch (error) {
        if (error?.status === 409 && error.code === "daybreak_queue_unavailable" &&
            error.notQueued === true && error.clientUserMessageId === attempt.id && !store.remove(attempt.id)) {
          throw new Error("Durable browser storage could not clear the refused queue operation");
        }
        throw error;
      }
      if (!store.remove(attempt.id)) {
        throw new Error("Durable browser storage did not clear the queued operation");
      }
      return entry;
    }
	delete attempt.retryable;
	save(store, attempt);
	let receipt;
	try { receipt = await options.client.message(attempt.message, attempt.id, retry, attempt.attachmentIds || []); }
	catch (error) {
	  if (error?.code === "message_not_sent" && error?.notSent === true && error?.retryable === true) {
	    attempt.retryable = true;
	    save(store, attempt);
	  }
	  throw error;
	}
    attempt.receipt = receipt;
    save(store, attempt);
    return receipt;
  };
  return {
    pending: () => parsePending(sendStore),
    pendingQueue: () => parsePending(queueStore),
    async send(text, attachments = []) {
      return submit("send", text, attachments);
    },
    async queue(text, attachments = []) {
      return submit("queue", text, attachments);
    },
    async acknowledge(entries) {
      const attempt = parsePending(sendStore);
      if (!attempt) return false;
      const entry = (entries || []).find((candidate) => (
        candidate.clientUserMessageId === attempt.id &&
        /^[0-9a-f]{64}$/.test(candidate.clientUserMessageDigest || "")
      ));
      if (!entry) return false;
      const result = await options.client.acknowledgeMessages([{
        clientUserMessageId: attempt.id,
        digest: entry.clientUserMessageDigest,
      }]);
      if (!(result.acknowledgedClientUserMessageIds || []).includes(attempt.id)) return false;
      if (!sendStore.remove(attempt.id)) {
        throw new Error("Durable browser storage did not clear the acknowledged operation");
      }
      return true;
    },
  };
}

export function createDurableDeliverySender(options) {
  const clientTarget = conversationTargetIdentities.get(options.client);
  const explicit = options.basePath !== undefined || options.conversationPath !== undefined || options.durableNamespace !== undefined;
  if (!clientTarget && !explicit) throw new TypeError("a custom conversation client requires an explicit durable target");
  const target = explicit ? conversationTarget(options) : clientTarget;
  if (clientTarget && target.durableNamespace !== clientTarget.durableNamespace) throw new TypeError("durable sender target does not match the conversation client");
  if (clientTarget && options.id !== undefined && options.id !== clientTarget.id) throw new TypeError("durable sender id does not match the conversation client");
  const store = createDurableAttemptStore({storage: options.storage,
    prefix: `codex-web:delivery:${target.durableNamespace}:${encodeURIComponent(options.scope)}:`,
    decode: (id, value) => value?.version === 1 && value.clientUserMessageId === id && typeof value.message === "string" &&
      /^[0-9a-f]{64}$/.test(value.selection) && ["", "steer", "followUp"].includes(value.delivery) && Array.isArray(value.attachmentIds) ? {id, ...value} : null,
    encode: ({id, ...value}) => value,
  });
  return createDeliverySender({...options, store});
}

export function mountConversation(root, options) {
  if (!(root instanceof Element)) throw new TypeError("conversation root must be an Element");
  const abort = new AbortController();
  const client = options?.client || createConversationClient({...options, signal: abort.signal});
  const labels = {...defaultLabels, ...(options?.labels || {})};
  const capabilities = {
    read: true,
    pending: true,
    queueRead: true,
    send: true,
    queue: true,
    interrupt: true,
    settings: true,
    respond: true,
    eventStream: true,
    retry: false,
    durableDelivery: false,
    ...(options?.capabilities || {}),
  };
  if (!capabilities.read) throw new TypeError("the mounted conversation requires read capability");
  const EventSourceClass = options?.EventSource === undefined ? globalThis.EventSource : options.EventSource;
  let sender = null;
  if (capabilities.send || capabilities.queue) {
    let storage;
    try { storage = options?.storage || globalThis.sessionStorage; } catch (_error) {}
    sender = createDurableSender({
      client, storage, id: options?.id, basePath: options?.basePath,
      conversationPath: options?.conversationPath,
      durableNamespace: options?.durableNamespace,
      randomUUID: options?.randomUUID,
    });
  }
  let currentThread = null;
  let modelCatalog = [];

  const status = createElement("span", {class: "codex-conversation-status"}, labels.reconnecting);
  const connectionStatus = createElement("div", {class: "codex-connection-status"});
  const transcript = createElement("ol", {class: "codex-conversation-transcript"});
  const filter = createElement("select", {class: "codex-conversation-filter", "aria-label": "Transcript filter"});
  for (const [value, label] of [["all", "All"], ["messages", "Messages"], ["team", "Team"], ["activity", "Activity"]]) {
    filter.append(createElement("option", {value}, label));
  }
  filter.value = "all";
  const historyControls = createElement("div", {class: "codex-history-controls"});
  const loadOlder = createElement("button", {type: "button"}, "Load older");
  const retryHistory = createElement("button", {type: "button"}, "Retry history");
  const historyStatus = createElement("span", {role: "status"});
  historyControls.append(loadOlder, historyStatus, retryHistory);
  const prompts = createElement("section", {class: "codex-conversation-prompts"});
  const optionalQuestions = createElement("section", {class: "codex-question-panel", "aria-label": "Optional questions"});
  optionalQuestions.hidden = true;
  const pendingStatus = createElement("div", {class: "codex-lane-status", role: "status"});
  const pendingStatusLabel = createElement("span", {}, "Loading requests…");
  const retryPending = createElement("button", {type: "button"}, "Retry requests");
  pendingStatus.append(pendingStatusLabel, retryPending);
  retryPending.hidden = true;
  const queue = createElement("section", {class: "codex-conversation-queue"});
  const queueStatus = createElement("div", {class: "codex-lane-status", role: "status"});
  const queueStatusLabel = createElement("span", {}, "Checking queued messages…");
  const retryQueue = createElement("button", {type: "button"}, "Retry queue");
  queueStatus.append(queueStatusLabel, retryQueue);
  retryQueue.hidden = true;
  const textarea = createElement("textarea", {"aria-label": "Message", rows: "5", required: "required"});
  const pending = sender?.pending() || sender?.pendingQueue();
  if (pending) textarea.value = pending.message;
  const send = createElement("button", {type: "submit"}, labels.send);
  const queueButton = createElement("button", {type: "button"}, "Queue");
  const interrupt = createElement("button", {type: "button"}, labels.interrupt);
  const actions = createElement("div", {class: "codex-conversation-actions"});
  if (capabilities.send) actions.append(send);
  if (capabilities.queue) actions.append(queueButton);
  if (capabilities.interrupt) actions.append(interrupt);
  const form = createElement("form", {class: "codex-conversation-form"});
  const submissionStatus = createElement("p", {class: "codex-submission-status", role: "status"});
  submissionStatus.hidden = true;
  let submissionFailure = null, deliveryRetries = null;
  const renderSubmissionFailure = () => {
    submissionStatus.hidden = !submissionFailure || submissionFailure.threadId !== currentThread?.threadId;
    submissionStatus.textContent = submissionFailure?.message || "";
  };
  const confirmSubmission = (action, attempt, threadId) => {
    if (action === "send" && attempt?.id) deliveryRetries?.stop(attempt.id);
    if (!attempt?.id || submissionFailure?.conversation !== client ||
        submissionFailure.threadId !== threadId || currentThread?.threadId !== threadId ||
        submissionFailure.action !== action || submissionFailure.attemptId !== attempt.id) return;
    submissionFailure = null;
    renderSubmissionFailure();
  };
  const failSubmission = (error, action, attempt, threadId) => {
    if (currentThread?.threadId === threadId && attempt?.id && history.entries.some(entry =>
      entry.kind === "userMessage" && entry.clientUserMessageId === attempt.id &&
      /^[0-9a-f]{64}$/.test(entry.clientUserMessageDigest || ""))) return;
    // A different operation cannot replace an unresolved attempt's warning.
    if (submissionFailure && (submissionFailure.conversation !== client ||
        submissionFailure.threadId !== threadId || submissionFailure.action !== action ||
        submissionFailure.attemptId !== attempt?.id)) return;
    submissionFailure = {conversation: client, threadId, action, attemptId: attempt?.id,
      message: submissionFailurePresentation(error).message};
    if (action === "send" && attempt?.id) deliveryRetries?.schedule(attempt.id, error);
    renderSubmissionFailure();
  };
  form.append(textarea, actions, submissionStatus);
  const policy = {...refreshPolicy, ...options?.refreshPolicy};
  const settingsBar = createElement("div", {class: "codex-conversation-settings"});
  const settingsSummary = createElement("span", {}, "Settings unavailable");
  const editSettings = createElement("button", {type: "button"}, "Edit");
  editSettings.disabled = true;
  const settingsDialog = createElement("dialog", {class: "codex-settings-dialog", "aria-label": "Codex settings"});
  const settingsForm = createElement("form");
  const closeSettings = createElement("button", {type: "button", "aria-label": "Close settings"}, "Close");
  const settingsError = createElement("p", {role: "status"});
  let settingsSaving = false, confirmedModel = "", confirmedEffort = "", settingsGeneration = 0;
  settingsBar.append(settingsSummary, editSettings);
  const model = createElement("select", {"aria-label": "Model"});
  const effort = createElement("select", {"aria-label": "Reasoning effort"});
  const mode = createElement("select", {"aria-label": "Collaboration mode"});
  mode.disabled = true;
  const modeStatus = createElement("span", {role: "status"}, "Checking mode…");
  const saveSettings = createElement("button", {type: "submit"}, "Save settings");
  const settingField = (title, select) => {
    const label = createElement("label", {}, title); label.append(select); return label;
  };
  settingsForm.append(settingField("Model", model), settingField("Reasoning effort", effort),
    settingField("Collaboration mode", mode), modeStatus, settingsError, saveSettings, closeSettings);
  settingsDialog.append(settingsForm);
  const children = [status, connectionStatus];
  if (capabilities.settings) children.push(settingsBar, settingsDialog);
  children.push(filter, historyControls, transcript);
  const retryControls = capabilities.retry ? createElement("section", {"aria-label": "Automatic retries"}) : null;
  if (retryControls) children.push(retryControls);
  if (capabilities.pending) children.push(pendingStatus, prompts);
  const dock = createElement("div", {class: "codex-conversation-dock"});
  dock.append(optionalQuestions);
  if (capabilities.queueRead) dock.append(queueStatus, queue);
  if (capabilities.send || capabilities.queue || capabilities.interrupt) dock.append(form);
  children.push(dock);
  root.replaceChildren(...children);
  const retryUI = retryControls ? mountRetryControls(retryControls, {client}) : null;
  let durableDeliverySender = null, deliveryView = null, deliveryMetadata = null, deliveryBaseline = null;
  let deliveryConfirmation = 0;
  let deliveryDraftRevision = 0;
  textarea.addEventListener("input", () => { deliveryDraftRevision++; });
  if (capabilities.durableDelivery) {
    const panel = createElement("section", {class: "codex-delivery-statuses", "aria-label": "Message delivery"});
    dock.insertBefore(panel, form);
    deliveryView = mountDeliveryStatuses(panel, {client,
      onMetadata: value => {
        deliveryMetadata = value;
        if (value?.canEnqueue && !deliveryBaseline) deliveryBaseline = {scope:value.scope,selection:value.selection};
        if (!value || durableDeliverySender) return;
        let storage; try { storage = options?.storage || globalThis.localStorage; } catch (_) {}
        durableDeliverySender = createDurableDeliverySender({...options, client, storage, scope: value.scope});
        if (!sender?.pending() && !sender?.pendingQueue() && durableDeliverySender.pending().length) {
          void durableDeliverySender.recover().then(statuses => { statuses.forEach(status => deliveryView.present(status)); return deliveryView.refresh(); }).catch(error => {
            if (!abort.signal.aborted) { submissionStatus.hidden = false; submissionStatus.textContent = error.message; }
          });
        }
      },
      onCopy: entry => { if (!textarea.value) { deliveryDraftRevision++; textarea.value = entry.message; textarea.focus(); } },
      isCurrent: () => !abort.signal.aborted,
    });
  }
  let uploads = null;
  if (options?.uploadBasePath && (capabilities.send || capabilities.queue)) {
    const uploadRoot = document.createElement("div");
    form.insertBefore(uploadRoot, actions);
    const uploadControls = document.createElement("span");
    actions.prepend(uploadControls);
    uploads = mountUploads(uploadRoot, {
      basePath: options.uploadBasePath, dropTarget: form, controlsRoot: uploadControls, pasteTarget: textarea,
      storage: options.storage || globalThis.localStorage,
      storageKey: `codex-web:uploads:${options.uploadBasePath}`,
      onChange: ({ready, count}) => { textarea.required = !count; send.disabled = !ready; queueButton.disabled = !ready; },
    });
  }
  const removeAttachment = async (file) => {
    await payloadForAttachmentRemoval(file.deleteUrl);
    await refresh();
  };

  const populateEfforts = (selectedEffort = "") => {
    const selected = modelCatalog.find((entry) => entry.model === model.value);
    effort.replaceChildren(...(selected?.supportedReasoningEfforts || []).map((entry) => (
      createElement("option", {value: entry.reasoningEffort}, entry.reasoningEffort)
    )));
    effort.value = selectedEffort || selected?.defaultReasoningEffort || "";
  };
  const applyThreadSettings = () => {
    if (!capabilities.settings || !currentThread) return;
    if ((currentThread.settingsGeneration ?? settingsGeneration) >= settingsGeneration &&
        currentThread.model && currentThread.reasoningEffort) {
      confirmedModel = currentThread.model; confirmedEffort = currentThread.reasoningEffort;
    }
    settingsSummary.textContent = [confirmedModel, confirmedEffort].filter(Boolean).join(" · ") || "Settings unavailable";
    editSettings.disabled = currentThread.status !== "idle" || settingsSaving;
    saveSettings.disabled = currentThread.status !== "idle" || settingsSaving || !modelCatalog.length;
    mode.disabled = !currentThread.collaborationMode;
    modeStatus.hidden = !mode.disabled;
    modeStatus.textContent = currentThread.metadataPending ? "Checking mode…" : "Mode unavailable";
    if (settingsDialog.open || modelCatalog.length === 0) return;
    if (modelCatalog.some((entry) => entry.model === confirmedModel)) {
      model.value = confirmedModel;
    }
    populateEfforts(confirmedEffort);
    mode.value = currentThread.collaborationMode || "";
  };
  editSettings.addEventListener("click", () => {
    if (editSettings.disabled) return;
    applyThreadSettings(); settingsError.textContent = ""; settingsDialog.showModal();
    if (!modelCatalog.length) void loadSettings().catch(error => {settingsError.textContent = error.message;});
  });
  closeSettings.addEventListener("click", () => { if (!settingsSaving) settingsDialog.close(); });
  settingsDialog.addEventListener("cancel", event => { if (settingsSaving) event.preventDefault(); });
  settingsDialog.addEventListener("close", applyThreadSettings);
  const loadSettings = async () => {
    const [models, modes] = await Promise.all([client.models(), client.modes()]);
    modelCatalog = models;
    model.replaceChildren(...models.map((entry) => createElement("option", {value: entry.model}, entry.displayName || entry.model)));
    mode.replaceChildren(...modes.map((entry) => createElement("option", {value: entry.mode}, entry.name || entry.mode)));
    model.value = confirmedModel;
    populateEfforts(confirmedEffort);
    mode.value = currentThread?.collaborationMode || "";
    applyThreadSettings();
  };
  model.addEventListener("change", () => populateEfforts());

  const renderQueue = (entries) => {
    queue.replaceChildren(createElement("h2", {}, "Queued messages"));
    for (const entry of entries || []) {
      const item = createElement("div", {class: "codex-queue-entry"});
      item.append(createElement("span", {}, entry.displayText ?? entry.text ?? "Queued message"));
      if (entry.attachments?.length) item.append(renderAttachments(entry.attachments));
      if (capabilities.queue) {
        const start = createElement("button", {type: "button"}, "Start");
        start.addEventListener("click", () => void client.startQueue(entry.id).then(() => {
          void refresh(); void refreshQueue(true);
        }).catch(error => { queueStatusLabel.textContent = error.message; queueStatus.hidden = false; }));
        const remove = createElement("button", {type: "button"}, "Remove");
        remove.addEventListener("click", () => void client.deleteQueued(entry.id).then(() => {
          void refreshQueue(true);
        }).catch(error => { queueStatusLabel.textContent = error.message; queueStatus.hidden = false; }));
        item.append(start, remove);
      }
      queue.append(item);
    }
  };

  let promptSignature = null;
  const answerDrafts = new Map();
  const renderPrompts = (entries) => {
    const signature = JSON.stringify(entries || []);
    if (signature === promptSignature) return;
    promptSignature = signature;
    const ids = new Set((entries || []).map(entry => entry.id));
    for (const id of answerDrafts.keys()) if (!ids.has(id)) answerDrafts.delete(id);
    prompts.replaceChildren(createElement("h2", {}, "Requests"));
    for (const entry of entries || []) {
      const item = createElement("div", {class: "codex-prompt"});
      item.append(createElement("pre", {}, JSON.stringify(entry.item || entry.params || {}, null, 2)));
      if (!capabilities.respond) {
        prompts.append(item);
        continue;
      }
      if (entry.kind === "userInput") {
        const answer = createElement("textarea", {
          "aria-label": "Answers as JSON", rows: "3", placeholder: '{"question":{"answers":["value"]}}',
        });
        answer.value = answerDrafts.get(entry.id) || "";
        answer.addEventListener("input", () => answerDrafts.set(entry.id, answer.value));
        const submit = createElement("button", {type: "button"}, "Submit answers");
        submit.addEventListener("click", () => {
          try {
            void client.respond(entry.id, {token: entry.token, answers: JSON.parse(answer.value)}).then(() => {
              void refresh(); void refreshPending(true);
            }).catch(error => { status.textContent = error.message; });
          } catch (error) {
            status.textContent = error.message;
          }
        });
        bindQuestionAnswerKeyboard(answer, submit);
        item.append(answer, submit);
        if (Number(entry.autoResolutionAtMs) > 0) {
          const snooze = createElement("button", {type: "button"}, "Snooze");
          snooze.addEventListener("click", () => void client.snooze(entry.id, entry.token).then(() => {
            void refreshPending(true);
          }).catch(error => { status.textContent = error.message; }));
          item.append(snooze);
        }
      } else {
        for (const decision of entry.availableDecisions || ["accept", "decline"]) {
          const button = createElement("button", {type: "button"}, decision);
          button.addEventListener("click", () => void client.respond(entry.id, {token: entry.token, decision}).then(() => {
            void refresh(); void refreshPending(true);
          }).catch(error => { status.textContent = error.message; }));
          item.append(button);
        }
      }
      prompts.append(item);
    }
  };

  const history = createTranscriptHistory({policy});
  let questionStorage;
  try { questionStorage = options?.storage || globalThis.localStorage; } catch (_) {}
  const questions = createAsyncQuestions({
    storage: questionStorage, namespace: conversationTargetIdentities.get(client)?.durableNamespace ||
      (capabilities.send ? conversationTarget(options).durableNamespace : options?.durableNamespace || options?.id),
    maxMessageBytes: options?.maxMessageBytes,
    canSend: () => capabilities.send && !settingsSaving,
    send: async ({threadId, message, id, retry}) => {
      if (currentThread?.threadId !== threadId) throw new Error("The conversation changed. Refresh before answering.");
      const receipt = await client.message(message, id, retry);
      void refresh(); return receipt;
    },
    acknowledge: entries => client.acknowledgeMessages(entries),
    onChange: () => questions.renderPinned(optionalQuestions),
    onPanelEmpty: () => textarea.focus({preventScroll: true}),
  });
  let legacy = false, historyRead = null, historyError = "", historyRetryTimer = null, historyFailureKind = null;
  let metadataRetryTimer = null, metadataRetryDelay = policy.retryInitialMs;
  let pendingRead = null, queueRead = null, pendingScope = null, queueScope = null;
  let pendingRetryTimer = null, queueRetryTimer = null;
  let pendingRetryDelay = policy.retryInitialMs, queueRetryDelay = policy.retryInitialMs, pendingLastRead = -Infinity;
  let pendingGeneration = 0, queueGeneration = 0, pendingRerun = false, queueRerun = false, pendingDueTimer = null, queueDueTimer = null;
  let lastSyncStatus = "", lastThreadStatus = "", destroyed = false, paused = false;
  let generation = 0, sync = null;
  let entryNodes = new Map();
  let historyNoticeState = {loading: false, warning: false}, historyRetryDelay = policy.retryInitialMs;
  const historyNotice = createRefreshNotice({policy, render: state => {historyNoticeState = state; renderHistoryControls();}});
  const pendingNotice = createRefreshNotice({policy, render: state => {
    pendingStatus.hidden = !state.loading && !state.warning;
    if (state.loading) pendingStatusLabel.textContent = "Loading requests…";
    retryPending.hidden = !state.warning;
  }});
  const queueNotice = createRefreshNotice({policy, render: state => {
    queueStatus.hidden = !state.loading && !state.warning;
    if (state.loading) queueStatusLabel.textContent = "Checking queued messages…";
    retryQueue.hidden = !state.warning;
  }});
  pendingStatus.hidden = queueStatus.hidden = true;
  const renderHistoryControls = () => {
    const older = history.hasOlder && !history.gap && !legacy;
    loadOlder.hidden = !older;
    loadOlder.disabled = Boolean(historyRead);
    retryHistory.hidden = !historyNoticeState.warning;
    retryHistory.disabled = Boolean(historyRead);
    historyStatus.textContent = historyNoticeState.warning ? historyError :
      historyRead?.kind === "older" && historyNoticeState.loading ? "Loading earlier messages…" : "";
    historyControls.hidden = !older && !historyStatus.textContent && retryHistory.hidden;
  };
  const laneRead = (timeout) => {
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(new Error("Conversation request timed out")), timeout);
    const signal = AbortSignal.any([abort.signal, controller.signal]);
    let abortListener;
    return {signal,
      run(operation) {
        const canceled = new Promise((_, reject) => {
          abortListener = () => reject(signal.reason);
          if (signal.aborted) abortListener();
          else signal.addEventListener("abort", abortListener, {once:true});
        });
        return Promise.race([Promise.resolve().then(() => {signal.throwIfAborted(); return operation();}), canceled]);
      },
      finish() { clearTimeout(timer); if (abortListener) signal.removeEventListener("abort", abortListener); },
      cancel: () => controller.abort()};
  };
  const entryElement = (entry) => {
    const timestamp = formatTranscriptTimestamp(entry);
    const presentation = transcriptEntryPresentation(entry);
    const item = createElement("li", {class: "codex-entry codex-entry-" + (presentation.team ? "team" : entry.kind || "unknown")});
    const header = createElement("div", {class: "codex-entry-header"});
    header.append(createElement("strong", {}, presentation.label));
    item.append(header);
    let body = createTranscriptActivity(entry);
    if (!body && ["user", "agent", "team"].includes(presentation.kind) && typeof entry.html === "string") {
      body = createElement("div", {class: "codex-entry-markdown"});
      // HTML is generated and sanitized by the trusted host presentation hook.
      body.innerHTML = entry.html;
    }
    if (!body && entry.citations?.length) body = createCitationMessage(entry);
    item.append(body || createElement("pre", {}, entry.displayText ?? entry.text ?? entry.summary ?? entry.details ?? ""));
    const questionControls = questions.inline(entry);
    if (questionControls) item.append(questionControls);
    if (entry.attachments?.length) item.append(renderAttachments(entry.attachments, {onRemove: removeAttachment}));
    const footer = createElement("div", {class: "codex-entry-footer"});
    const timeAttributes = {class: "codex-entry-time", title: timestamp.title};
    if (timestamp.dateTime) timeAttributes.datetime = timestamp.dateTime;
    footer.append(createTranscriptCopyButton(entry),
      createElement(timestamp.dateTime ? "time" : "span", timeAttributes, timestamp.text));
    item.append(footer);
    return item;
  };
  const patchEntries = (changed, prepend) => {
    const previousTop = transcript.scrollTop || 0, previousHeight = transcript.scrollHeight || 0;
    const follow = !prepend && ((transcript.scrollHeight || 0) -
      (transcript.clientHeight || 0) - previousTop <= 48);
    const bounds = transcript.getBoundingClientRect?.();
    const anchor = bounds && [...transcript.children].find(node =>
      node.getBoundingClientRect?.().bottom > bounds.top);
    const anchorKey = anchor && [...entryNodes].find(([, node]) => node === anchor)?.[0];
    const anchorTop = anchor?.getBoundingClientRect?.().top;
    const nextNodes = new Map(), desired = [];
    let previousDate = "", dateOccurrence = 0;
    for (const row of history.displayRows) {
      let item = entryNodes.get(row.key);
      if (!item || changed.has(row.key)) {
        const replacement = entryElement(row.entry);
        const oldDetails = item?.querySelectorAll?.("details") || [];
        const newDetails = replacement.querySelectorAll?.("details") || [];
        for (let index = 0; index < Math.min(oldDetails.length, newDetails.length); index += 1) {
          newDetails[index].open = oldDetails[index].open;
        }
        item = replacement;
      }
      // Keep excluded nodes current so filter changes retain disclosure state.
      nextNodes.set(row.key, item);
      if (!transcriptEntryVisible(row.entry, filter.value)) continue;
      const timestamp = formatTranscriptTimestamp(row.entry);
      if (timestamp.dateKey && timestamp.dateKey !== previousDate) {
        const dateKey = "date:" + timestamp.dateKey + ":" + dateOccurrence++;
        let separator = entryNodes.get(dateKey);
        if (!separator) {
          separator = createElement("li", {class: "codex-conversation-date"});
          separator.append(createElement("time", {datetime: timestamp.dateKey}, timestamp.dateLabel));
        }
        nextNodes.set(dateKey, separator); desired.push(separator);
        previousDate = timestamp.dateKey;
      }
      desired.push(item);
    }
    if (typeof transcript.insertBefore === "function") {
      desired.forEach((node, index) => {
        if (transcript.childNodes[index] !== node) transcript.insertBefore(node, transcript.childNodes[index] || null);
      });
      const retained = new Set(desired);
      for (const node of [...transcript.childNodes]) if (!retained.has(node)) node.remove();
    } else transcript.replaceChildren(...desired);
    entryNodes = nextNodes;
    const currentAnchor = nextNodes.get(anchorKey);
    if (follow) transcript.scrollTop = transcript.scrollHeight;
    else if (currentAnchor?.getBoundingClientRect && Number.isFinite(anchorTop)) {
      transcript.scrollTop = previousTop + currentAnchor.getBoundingClientRect().top - anchorTop;
    } else if (prepend) transcript.scrollTop = previousTop + Math.max(0, (transcript.scrollHeight || 0) - previousHeight);
    else transcript.scrollTop = previousTop;
  };
  const filterScroll = new Map();
  let activeFilter = filter.value;
  filter.addEventListener("change", () => {
    filterScroll.set(activeFilter, transcript.scrollTop || 0);
    activeFilter = filter.value;
    patchEntries(new Set(), true);
    transcript.scrollTop = filterScroll.get(activeFilter) || 0;
  });
  const clearAssistantPreview = () => {
    if (history.clearAssistantPreview()) patchEntries(new Set(), true);
  };
  const acknowledgeRetained = (threadId) => {
    if (!sender || !capabilities.send) return;
    const attempt = sender.pending(), draft = textarea.value;
    void sender.acknowledge(history.entries).then(acknowledged => {
      if (!acknowledged || currentThread?.threadId !== threadId) return;
      confirmSubmission("send", attempt, threadId);
      if (draft.trim() === attempt?.message && textarea.value === draft &&
          (!uploads || uploads.ready() && sameAttachments(uploads.ids(), attempt.attachmentIds || []))) {
        textarea.value = "";
        uploads?.clear();
      }
    }).catch(error => { status.textContent = error.message; });
  };
  const renderThread = (page, isCurrent = () => true, kind = "newest") => {
    if (!isCurrent()) return;
    const update = kind === "older" ? history.applyOlder(page) :
      kind === "repair" ? history.applyRepair(page) : history.applyNewest(page, Date.now(), page.previewVersion);
    if (!update) return;
    if (update.reset) { generation++; entryNodes.clear(); }
    questions.update({...((kind === "newest" ? page : currentThread) || page), entries: history.entries});
    patchEntries(update.changed, kind !== "newest");
    if (kind === "newest") {
      if (historyRead) page.entries.forEach((entry, index) => {
        historyRead.newerKeys.add(transcriptEntryKey(entry, index, page.entries));
      });
      const {assistantPreview, ...durable} = page;
      currentThread = durable;
      renderSubmissionFailure();
      legacy = Boolean(page.legacy);
      if (!history.gap && !historyRead) {historyError = ""; historyFailureKind = null; historyNotice.success();}
      applyThreadSettings();
      const active = page.status === "active";
      status.textContent = active ? "Working" : labels.idle;
      if (capabilities.interrupt) interrupt.disabled = !active;
      if (capabilities.queue) queueButton.hidden = !active;
      if (lastThreadStatus !== page.status) void refreshQueue(true);
      lastThreadStatus = page.status;
      if (metadataRetryTimer !== null) clearTimeout(metadataRetryTimer);
      metadataRetryTimer = null;
      if ((page.metadataPending || page.entries.some(entry => entry.citationsPending)) && !destroyed && !paused) {
        metadataRetryTimer = setTimeout(() => { metadataRetryTimer = null; sync?.scheduleRefresh(0); }, metadataRetryDelay);
        metadataRetryDelay = Math.min(policy.retryMaxMs, metadataRetryDelay * 2);
      } else metadataRetryDelay = policy.retryInitialMs;
      if (!sync?.pendingInvalidationSupported || Date.now() - pendingLastRead >= policy.pendingMs) void refreshPending();
    }
    if (submissionFailure && history.entries.some(entry => entry.kind === "userMessage" &&
        entry.clientUserMessageId === submissionFailure.attemptId &&
        /^[0-9a-f]{64}$/.test(entry.clientUserMessageDigest || ""))) {
      confirmSubmission(submissionFailure.action, {id: submissionFailure.attemptId}, page.threadId);
    }
    acknowledgeRetained(page.threadId);
    renderHistoryControls();
    scheduleHistoryRepair();
  };
  const schedulePending = () => {
    clearTimeout(pendingDueTimer); pendingDueTimer = null;
    if (destroyed || paused || globalThis.document?.hidden || !capabilities.pending) return;
    pendingDueTimer = setTimeout(() => { pendingDueTimer = null; void refreshPending(); },
      Math.max(0, policy.pendingMs - (Date.now() - pendingLastRead)));
  };
  const refreshPending = (force = false, manual = false) => {
    if (!capabilities.pending || destroyed || paused || globalThis.document?.hidden) return Promise.resolve();
    if (force) ++pendingGeneration;
    if (pendingRead) { if (force) pendingRerun = true; return pendingRead; }
    if (pendingRetryTimer !== null && !force) return Promise.resolve();
    if (!force && sync?.pendingInvalidationSupported && Date.now() - pendingLastRead < policy.pendingMs) {
      schedulePending(); return Promise.resolve();
    }
    clearTimeout(pendingRetryTimer); pendingRetryTimer = null;
    clearTimeout(pendingDueTimer); pendingDueTimer = null;
    const read = laneRead(policy.pendingDeadlineMs), threadId = currentThread?.threadId, generation = pendingGeneration;
    pendingScope = read;
    const current = () => !destroyed && !paused && pendingScope === read && generation === pendingGeneration &&
      (!threadId || currentThread?.threadId === threadId);
    pendingNotice.begin({manual});
    pendingRead = read.run(() => client.pending({signal: read.signal})).then(entries => {
      if (!current() || read.signal.aborted) return;
      if (!Array.isArray(entries)) throw new Error("Invalid pending requests");
      renderPrompts(entries); pendingNotice.success();
      pendingLastRead = Date.now(); pendingRetryDelay = policy.retryInitialMs;
      schedulePending();
    }).catch(error => {
      if (!current() || globalThis.document?.hidden) return;
      pendingLastRead = -Infinity;
      pendingStatusLabel.textContent = "Requests could not be refreshed. The last result may be out of date.";
      pendingNotice.failure(error);
      pendingRetryTimer = setTimeout(() => { pendingRetryTimer = null; void refreshPending(); }, pendingRetryDelay);
      pendingRetryDelay = Math.min(policy.retryMaxMs, pendingRetryDelay * 2);
    }).finally(() => {
      read.finish();
      if (pendingScope !== read) return;
      pendingScope = null; pendingRead = null;
      if (pendingRerun) { pendingRerun = false; void refreshPending(true); }
    });
    return pendingRead;
  };
  const scheduleQueue = () => {
    clearTimeout(queueDueTimer); queueDueTimer = null;
    if (destroyed || paused || globalThis.document?.hidden || !capabilities.queueRead) return;
    queueDueTimer = setTimeout(() => { queueDueTimer = null; void refreshQueue(); }, policy.queueMs);
  };
  const refreshQueue = (force = false, manual = false) => {
    if (!capabilities.queueRead || destroyed || paused || globalThis.document?.hidden) return Promise.resolve();
    if (force) ++queueGeneration;
    if (queueRead) { if (force) queueRerun = true; return queueRead; }
    if (queueRetryTimer !== null && !force) return Promise.resolve();
    clearTimeout(queueRetryTimer); queueRetryTimer = null;
    clearTimeout(queueDueTimer); queueDueTimer = null;
    const read = laneRead(policy.queueDeadlineMs), threadId = currentThread?.threadId, generation = queueGeneration;
    queueScope = read;
    const current = () => !destroyed && !paused && queueScope === read && generation === queueGeneration &&
      (!threadId || currentThread?.threadId === threadId);
    queueNotice.begin({manual});
    queueRead = read.run(async () => {
      if (capabilities.queue && typeof client.reconcileQueue === "function") await client.reconcileQueue({signal: read.signal});
      if (read.signal.aborted) read.signal.throwIfAborted();
      return client.queue({signal: read.signal});
    }).then(entries => {
      if (!current() || read.signal.aborted) return;
      if (!Array.isArray(entries)) throw new Error("Invalid queue");
      renderQueue(entries); queueNotice.success(); queueRetryDelay = policy.retryInitialMs;
      scheduleQueue();
    }).catch(error => {
      if (!current() || globalThis.document?.hidden) return;
      queueStatusLabel.textContent = "Queued messages could not be refreshed. The last result may be out of date.";
      queueNotice.failure(error);
      queueRetryTimer = setTimeout(() => { queueRetryTimer = null; void refreshQueue(); }, queueRetryDelay);
      queueRetryDelay = Math.min(policy.retryMaxMs, queueRetryDelay * 2);
    }).finally(() => {
      read.finish();
      if (queueScope !== read) return;
      queueScope = null; queueRead = null;
      if (queueRerun) { queueRerun = false; void refreshQueue(true); }
    });
    return queueRead;
  };
  const runHistoryRead = async (kind, manual = kind === "older") => {
    if (destroyed || paused || historyRead || legacy || globalThis.document?.hidden) return;
    const cursor = kind === "older" ? history.olderCursor : history.repairCursor;
    if (!cursor) return;
    const threadId = history.threadId, readGeneration = generation;
    const readVersion = history.repairVersion;
    const previewSourceVersion = history.previewSourceVersion;
    const read = laneRead(policy.transcriptDeadlineMs);
    const cycle = {...read, kind, newerKeys: new Set()};
    historyRead = cycle; historyError = ""; historyFailureKind = null; historyNotice.begin({manual}); renderHistoryControls();
    try {
      const page = await read.run(() => readTranscriptPage(client, {cursor, signal: read.signal, expectedThreadId: threadId}));
      if (destroyed || paused || historyRead !== cycle || read.signal.aborted || readGeneration !== generation || history.threadId !== threadId ||
          readVersion !== history.repairVersion) return;
      const current = new Map(history.rows.map(row => [row.key, row.entry]));
      const entries = page.entries.map((entry, index) => {
        const key = transcriptEntryKey(entry, index, page.entries);
        return cycle.newerKeys.has(key) ? current.get(key) || entry : entry;
      });
      renderThread({...page, entries}, () => true, kind);
      historyRetryDelay = policy.retryInitialMs; historyNotice.success();
    } catch (error) {
      if (destroyed || paused || historyRead !== cycle || readGeneration !== generation || history.threadId !== threadId) return;
      // Authority loss and an applicable source reset retire previews even
      // when a newest snapshot has already displaced this durable cursor.
      const denied = error.status === 401 || error.status === 403 || error.status === 404;
      const reset = error.code === "transcript_reset_required";
      if (!read.signal.aborted && (denied || (reset && previewSourceVersion === history.previewSourceVersion))) {
        clearAssistantPreview();
        if (denied || readVersion !== history.repairVersion) sync?.scheduleRefresh(0);
      }
      if (readVersion !== history.repairVersion) return;
      if (error.code === "transcript_cursor_expired" || reset) {
        history.invalidateCursor();
        historyError = "History changed. Reconnecting…";
        sync?.scheduleRefresh(0);
      } else if (error.status === 404 ||
          (error.status === 501 && error.code === "transcript_paging_unavailable")) {
        historyError = "Checking history on this server…";
        if (!denied) sync?.scheduleRefresh(0);
      } else {
        historyError = "Earlier messages could not be loaded. Retry.";
        historyFailureKind = kind;
        historyNotice.failure(error);
        if (kind === "repair" && error.status !== 401 && error.status !== 403) {
          historyRetryTimer = setTimeout(() => {historyRetryTimer = null; void runHistoryRead("repair");}, historyRetryDelay);
          historyRetryDelay = Math.min(policy.retryMaxMs, historyRetryDelay * 2);
        }
      }
    } finally {
      read.finish();
      if (historyRead !== cycle) return;
      historyRead = null; historyNotice.cancel(); renderHistoryControls();
      if (!historyError) scheduleHistoryRepair();
    }
  };
  const scheduleHistoryRepair = (delay = history.gap ? policy.historyPageMs : policy.retryInitialMs) => {
    if ((!history.gap && !history.citationsPending) || !history.repairCursor || historyRetryTimer !== null ||
        historyRead || historyError && historyFailureKind !== "repair" || legacy || destroyed || paused || globalThis.document?.hidden) return;
    historyRetryTimer = setTimeout(() => { historyRetryTimer = null; void runHistoryRead("repair"); }, delay);
  };
  loadOlder.addEventListener("click", () => { void runHistoryRead("older"); });
  retryHistory.addEventListener("click", () => {
    clearTimeout(historyRetryTimer); historyRetryTimer = null;
    historyError = "";
    if (history.repairCursor) void runHistoryRead("repair", true);
    else if (history.olderCursor) void runHistoryRead("older");
    else sync?.scheduleRefresh(0);
    renderHistoryControls();
  });
  retryPending.addEventListener("click", () => { void refreshPending(true, true); });
  retryQueue.addEventListener("click", () => { void refreshQueue(true, true); });
  const suspendLanes = () => {
    paused = true;
    clearAssistantPreview();
    ++pendingGeneration; ++queueGeneration;
    historyRead?.cancel(); historyRead = null; historyNotice.cancel();
    pendingScope?.cancel(); queueScope?.cancel();
    pendingScope = queueScope = null; pendingRead = queueRead = null;
    pendingRerun = queueRerun = false;
    clearTimeout(pendingDueTimer); pendingDueTimer = null;
    clearTimeout(queueDueTimer); queueDueTimer = null;
    pendingNotice.cancel(); queueNotice.cancel();
    for (const timer of [historyRetryTimer, metadataRetryTimer, pendingRetryTimer, queueRetryTimer]) clearTimeout(timer);
    historyRetryTimer = metadataRetryTimer = pendingRetryTimer = queueRetryTimer = null;
  };
  const onVisibility = () => {
    if (globalThis.document?.hidden) suspendLanes();
    else { paused = false; renderHistoryControls(); void refreshPending(true); void refreshQueue(true); scheduleHistoryRepair(historyFailureKind ? historyRetryDelay : policy.historyPageMs); }
  };
  const onPageshow = () => { paused = false; onVisibility(); };
  globalThis.document?.addEventListener?.("visibilitychange", onVisibility);
  globalThis.addEventListener?.("pagehide", suspendLanes);
  globalThis.addEventListener?.("pageshow", onPageshow);
  renderHistoryControls();

  sync = createConversationSync({
    EventSource: EventSourceClass, eventStream: capabilities.eventStream, policy,
    eventsPath: capabilities.eventStream ? client.eventsPath() : null,
    read: async signal => {
      const readGeneration = settingsGeneration;
      let previewVersion = history.previewVersion;
      const page = await readTranscriptPage(client, {
        signal, legacy,
        onPageFallback: () => {
          if (destroyed || paused || signal.aborted || previewVersion !== history.previewVersion) return;
          clearAssistantPreview();
          previewVersion = history.previewVersion;
        },
      });
      return {...page, settingsGeneration: readGeneration, previewVersion};
    },
    apply: (page, {isCurrent}) => renderThread(page, isCurrent),
    onPendingInvalidation: () => { void refreshPending(true); },
    onStateChange: state => {
      if (state.status === "reconnecting" || state.status === "offline") {
        clearAssistantPreview();
      }
      renderConnectionStatus(connectionStatus, state, () => sync.retry());
      if (state.status === "connected" && lastSyncStatus !== "connected") {
        void refreshPending(true); void refreshQueue(true);
      }
      lastSyncStatus = state.status;
    },
  });
  const refresh = () => sync.refresh();

  const confirmDeliverySelection = async expected => {
    const revision = ++deliveryConfirmation, scope = deliveryBaseline?.scope, thread = currentThread?.threadId, settingsRevision = settingsGeneration;
    if (!scope) return false;
    try {
      const value = validateDeliveryCollection(await client.deliveries(), scope);
      if (abort.signal.aborted || revision !== deliveryConfirmation || settingsGeneration !== settingsRevision || currentThread?.threadId !== thread || !value.canEnqueue ||
          value.settings?.model !== expected.model || (value.settings?.reasoningEffort || "") !== expected.reasoningEffort ||
          expected.collaborationMode !== undefined && (value.settings?.collaborationMode || "") !== expected.collaborationMode) return false;
      deliveryBaseline = {scope:value.scope,selection:value.selection}; deliveryMetadata = value;
      return true;
    } catch (_) { return false; }
  };

  const submitDurable = async requestedMode => {
    if (sender.pending() || sender.pendingQueue()) throw new Error("Resolve the original message before starting durable delivery.");
    const displayed = {selection: deliveryBaseline?.selection, scope: deliveryBaseline?.scope,
      model: confirmedModel || currentThread?.model, effort: confirmedEffort || currentThread?.reasoningEffort || "",
      mode: currentThread?.collaborationMode || (capabilities.settings ? mode.value : undefined)};
    const text = textarea.value, files = uploads?.ids() || [], revision = deliveryDraftRevision, threadId = currentThread?.threadId;
    const metadata = await deliveryView.refresh();
    if (!metadata?.canEnqueue || !durableDeliverySender || metadata.selection !== displayed.selection || metadata.scope !== displayed.scope ||
        metadata.settings?.model !== displayed.model || (metadata.settings?.reasoningEffort || "") !== displayed.effort ||
        displayed.mode !== undefined && (metadata.settings?.collaborationMode || "") !== displayed.mode) throw new Error("Refresh the selected settings before sending.");
    const delivery = requestedMode === undefined ? (metadata.deliveryModes.includes("") ? "" : metadata.deliveryModes.includes("steer") ? "steer" : null) : requestedMode;
    if (delivery === null || !metadata.deliveryModes.includes(delivery)) throw new Error("The selected delivery mode is unavailable.");
    const status = await durableDeliverySender.send(text, files, {selection: metadata.selection, delivery});
    if (abort.signal.aborted) return;
    if (currentThread?.threadId === threadId && revision === deliveryDraftRevision && textarea.value === text && sameAttachments(uploads?.ids() || [], files)) {
      textarea.value = ""; uploads?.clear();
    }
    deliveryView.present(status);
    await deliveryView.refresh();
  };

  const submitSend = async (retryID = null) => {
    if (settingsSaving) return;
    send.disabled = true;
    send.textContent = labels.sending;
    const threadId = currentThread?.threadId;
    let submittedAttempt, submittedAttachments = [];
    try {
      if (capabilities.durableDelivery && !retryID && !sender.pending() && !sender.pendingQueue()) { await submitDurable(); return; }
      const retained = retryID ? sender.pending() : null;
      if (retryID && retained?.id !== retryID) return;
      submittedAttachments = retained ? retained.attachmentIds || [] : uploads?.ids() || [];
      uploads?.lock(true);
      const submission = sender.send(retained?.message || textarea.value, submittedAttachments);
      submittedAttempt = sender.pending();
      await submission;
      confirmSubmission("send", submittedAttempt, threadId);
      questions.ordinaryAccepted();
      if (currentThread?.threadId === threadId && textarea.value.trim() === submittedAttempt?.message &&
          (!uploads || uploads.ready() && sameAttachments(uploads.ids(), submittedAttachments))) uploads?.clear();
      await refresh();
    } catch (error) {
      // An observed/acknowledged message takes precedence over a lost response.
      const retained = sender.pending();
      if (!submittedAttempt || retained?.id === submittedAttempt.id && !retained.receipt) {
        failSubmission(error, "send", submittedAttempt, threadId);
      }
    } finally {
      uploads?.lock(false);
      send.disabled = uploads ? !uploads.ready() : false;
      send.textContent = labels.send;
    }
  };

  deliveryRetries = createDeliveryRetryScheduler({
    isCurrent: id => !destroyed && sender?.pending()?.id === id,
    canRetry: () => currentThread?.threadId && !paused && !settingsSaving && !send.disabled && !globalThis.document?.hidden && globalThis.navigator?.onLine !== false,
    retry: id => submitSend(id),
  });
  if (sender?.pending()?.retryable) deliveryRetries.schedule(sender.pending().id, {code: "message_not_sent", notSent: true, retryable: true});
  if (capabilities.send) form.addEventListener("submit", async event => { event.preventDefault(); await submitSend(); });

  if (capabilities.settings) settingsForm.addEventListener("submit", async (event) => {
    event.preventDefault();
    if (settingsSaving || currentThread?.status !== "idle") return;
    const selected = {model: model.value, reasoningEffort: effort.value, ...(capabilities.durableDelivery && currentThread?.collaborationMode ? {collaborationMode:mode.value} : {})};
    if (!modelCatalog.some(entry => entry.model === selected.model &&
        entry.supportedReasoningEfforts?.some(option => option.reasoningEffort === selected.reasoningEffort))) return;
    settingsGeneration++;
    settingsSaving = true; saveSettings.disabled = true; closeSettings.disabled = true;
    model.disabled = effort.disabled = true;
    settingsError.textContent = "Saving settings…";
    try {
      const saved = await client.settings(selected.model, selected.reasoningEffort, currentThread?.collaborationMode ? mode.value : undefined);
      if (saved.model !== selected.model || saved.reasoningEffort !== selected.reasoningEffort || selected.collaborationMode !== undefined && saved.collaborationMode !== selected.collaborationMode) throw new Error("The settings update could not be confirmed.");
      confirmedModel = saved.model; confirmedEffort = saved.reasoningEffort;
      settingsGeneration++;
      settingsDialog.close(); await refresh();
      if (capabilities.durableDelivery) await confirmDeliverySelection({...saved, collaborationMode:selected.collaborationMode});
    } catch (error) {
      try {
        const observed = await client.thread();
        if (observed.model === selected.model && observed.reasoningEffort === selected.reasoningEffort && (selected.collaborationMode === undefined || observed.collaborationMode === selected.collaborationMode)) {
          confirmedModel = observed.model; confirmedEffort = observed.reasoningEffort;
          settingsGeneration++;
          settingsDialog.close(); await refresh();
          if (capabilities.durableDelivery) await confirmDeliverySelection({model:observed.model,reasoningEffort:observed.reasoningEffort,collaborationMode:selected.collaborationMode});
        } else settingsError.textContent = error.message;
      } catch (_) { settingsError.textContent = error.message; }
    } finally {
      settingsSaving = false; closeSettings.disabled = false; model.disabled = effort.disabled = false;
      applyThreadSettings();
    }
  });

  if (capabilities.queue) queueButton.addEventListener("click", async () => {
    if (settingsSaving) return;
    const message = textarea.value.trim();
    if (!message && !uploads?.count()) return;
    const threadId = currentThread?.threadId;
    let submittedAttempt, submittedAttachments = [];
    try {
      if (capabilities.durableDelivery && !sender.pending() && !sender.pendingQueue()) { await submitDurable("followUp"); return; }
      submittedAttachments = uploads?.ids() || [];
      uploads?.lock(true);
      const submission = sender.queue(message, submittedAttachments);
      submittedAttempt = sender.pendingQueue();
      await submission;
      confirmSubmission("queue", submittedAttempt, threadId);
      questions.ordinaryAccepted();
      if (currentThread?.threadId === threadId && textarea.value.trim() === message &&
          (!uploads || uploads.ready() && sameAttachments(uploads.ids(), submittedAttachments))) {
        uploads?.clear();
        textarea.value = "";
      }
      void refreshQueue(true);
      await refresh();
    } catch (error) {
      failSubmission(error, "queue", submittedAttempt, threadId);
    } finally { uploads?.lock(false); }
  });
  if (capabilities.interrupt) interrupt.addEventListener("click", () => void client.interrupt().then(refresh).catch((error) => {
    status.textContent = error.message;
  }));

  if (capabilities.settings) void loadSettings().catch(() => {});
  void refresh();
  void refreshPending();
  void refreshQueue();

  return () => {
    destroyed = true;
    deliveryView?.destroy();
    deliveryRetries?.destroy();
    suspendLanes();
    globalThis.document?.removeEventListener?.("visibilitychange", onVisibility);
    globalThis.removeEventListener?.("pagehide", suspendLanes);
    globalThis.removeEventListener?.("pageshow", onPageshow);
    uploads?.destroy();
    retryUI?.destroy();
    historyNotice.destroy(); pendingNotice.destroy(); queueNotice.destroy();
    abort.abort();
    sync.destroy();
    root.replaceChildren();
  };
}

async function payloadForAttachmentRemoval(path) {
  const parsed = new URL(path, globalThis.location.href);
  if (parsed.origin !== globalThis.location.origin) throw new Error("Invalid file endpoint");
  const response = await fetch(`${parsed.pathname}?confirmed=true`, {method: "DELETE", credentials: "same-origin"});
  const result = await response.json();
  if (!response.ok) throw new Error(result.error || "Unable to delete file");
}
