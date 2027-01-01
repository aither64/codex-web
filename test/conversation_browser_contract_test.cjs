const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");

const pathContract = JSON.parse(fs.readFileSync(
  path.join(__dirname, "../conversation/testdata/path_contract.json"), "utf8",
));
assert.equal(pathContract.schema, 1);

function contractID(testCase) {
  if (testCase.jsCodeUnits) return String.fromCharCode(...testCase.jsCodeUnits);
  if (testCase.repeatCount !== undefined) {
    return testCase.repeatValue.repeat(testCase.repeatCount);
  }
  return testCase.value;
}

class MemoryStorage {
  constructor() { this.values = new Map(); }
  get length() { return this.values.size; }
  getItem(key) { return this.values.has(key) ? this.values.get(key) : null; }
  key(index) { return Array.from(this.values.keys())[index] || null; }
  setItem(key, value) { this.values.set(key, value); }
  removeItem(key) { this.values.delete(key); }
}

(async () => {
  const {
    createConversationClient, createDurableAttemptStore, createDurableSender, mountConversation,
    formatTranscriptTimestamp, transcriptEntryCopyText, createTranscriptCopyButton, createCopyButton,
    createTranscriptActivity,
    transcriptEntryPresentation, transcriptEntryVisible, submissionFailurePresentation,
  } = await import(
    "../conversation/assets/conversation.js"
  );
  const kinds = ["userMessage", "agentMessage", "reasoning", "plan", "commandExecution", "futureKind", "error"];
  for (const [index, kind] of kinds.entries()) {
    const ordinary = {kind};
    const expected = index === 0 ? "user" : index < 4 ? "agent" : kind === "error" ? "error" : "event";
    assert.equal(transcriptEntryPresentation(ordinary).kind, expected);
    for (const communication of [undefined, null, [], "team", {kind: "future"}, {from: "sender"}]) {
      assert.deepEqual(transcriptEntryPresentation({...ordinary, communication}), transcriptEntryPresentation(ordinary));
    }
    const team = {...ordinary, communication: {kind: "team", from: "lead", to: "member"}};
    for (const [filter, visible] of Object.entries({all: true, messages: index < 4,
      activity: index >= 4, team: false, unknown: true})) {
      assert.equal(transcriptEntryVisible(ordinary, filter), visible || kind === "error");
      assert.equal(transcriptEntryVisible(team, filter), kind === "error" || ["all", "team", "unknown"].includes(filter));
    }
    assert.equal(transcriptEntryVisible(team), true);
  }
  assert.deepEqual(transcriptEntryPresentation({kind: "userMessage", communication: {kind: "team"}}),
    {kind: "team", label: "Team", team: true});
  assert.equal(transcriptEntryPresentation({communication: {kind: "team", from: "lead", to: "member"}}).label, "lead → member");
  assert.equal(transcriptEntryPresentation({communication: {kind: "team", from: "lead"}}).label, "Team · lead");
  assert.equal(transcriptEntryPresentation({communication: {kind: "team", to: "member"}}).label, "Team → member");
  assert.equal(transcriptEntryPresentation({communication: {kind: "team", from: {name: "bad"}}}).label, "Team");
  for (const kind of ["userMessage", "agentMessage", "futureKind", "error"]) {
    const entry = {kind, text: "Canonical input", activity: {status: "passed"}};
    assert.equal(transcriptEntryPresentation(entry).kind, kind === "error" ? "error" : "event");
    for (const [filter, visible] of Object.entries({all: true, activity: true, messages: false, team: false})) {
      assert.equal(transcriptEntryVisible(entry, filter), visible || kind === "error");
    }
    const team = {...entry, communication: {kind: "team", from: "lead", to: "member"}};
    assert.equal(transcriptEntryPresentation(team).kind, kind === "error" ? "error" : "team");
    assert.equal(transcriptEntryVisible(team, "team"), true);
    assert.equal(transcriptEntryVisible(team, "activity"), kind === "error");
    assert.equal(entry.kind, kind);
    assert.equal(transcriptEntryCopyText(entry), kind === "userMessage" ? "Canonical input" : transcriptEntryCopyText({...entry, activity: undefined}));
  }
  for (const activity of [undefined, null, false, "activity", [], 1]) {
    assert.equal(transcriptEntryPresentation({kind: "userMessage", activity}).kind, "user");
    assert.equal(createTranscriptActivity({kind: "userMessage", activity}), null);
  }
  for (const error of [undefined, new TypeError("Failed to fetch"), new DOMException("Aborted", "AbortError"),
    ...[502, 503, 504].map(status => Object.freeze({status, code: "transport", message: `Request failed (${status})`})),
    {notSent: "true"}]) {
    const before = error && {...error};
    const failure = submissionFailurePresentation(error);
    assert.equal(failure.uncertain, true);
    assert.match(failure.message, /Delivery could not be confirmed/);
    if (error) assert.deepEqual({...error}, before, "presentation must preserve error metadata");
  }
  assert.deepEqual(submissionFailurePresentation({notSent: true, message: "Access denied"}),
    {message: "Access denied The message was not sent. Try again.", uncertain: false});
  const timestampOptions = {locales: "en-GB", timeZone: "Europe/Amsterdam"};
  const evening = formatTranscriptTimestamp({timestamp: "2026-09-11T21:59:00Z"}, timestampOptions);
  assert.equal(evening.text, "23:59");
  assert.equal(evening.dateKey, "2026-09-11");
  assert.equal(evening.dateLabel, "11 September 2026");
  assert.equal(evening.dateTime, "2026-09-11T21:59:00.000Z");
  assert.match(evening.title, /23:59:00/);
  assert.equal(evening.approximate, false);
  const midnight = formatTranscriptTimestamp({
    timestamp: "2026-09-11T22:00:00Z", timestampApproximate: true,
  }, timestampOptions);
  assert.equal(midnight.text, "~00:00");
  assert.equal(midnight.dateKey, "2026-09-12");
  assert.equal(midnight.approximate, true);
  assert.match(midnight.title, /approximate, based on turn timing/);
  const winter = formatTranscriptTimestamp({timestamp: "2026-12-31T23:00:00Z"}, timestampOptions);
  assert.equal(winter.text, "00:00");
  assert.equal(winter.dateKey, "2027-01-01");
  for (const timestamp of [undefined, null, "", "not a date"]) {
    assert.deepEqual(formatTranscriptTimestamp({timestamp}, timestampOptions), {
      text: "Time unavailable", title: "This message has no recorded time.",
      dateTime: "", dateKey: "", dateLabel: "", approximate: false,
    });
  }
  const sourceMarkdown = "# Heading\n\nA **bold** [link](https://example.com).\n\n```sh\nprintf 'hello'\n```\n";
  for (const kind of ["userMessage", "agentMessage", "reasoning", "plan"]) {
    assert.equal(transcriptEntryCopyText({
      kind, text: sourceMarkdown, html: "<h1>Heading</h1>", summary: "Interface heading",
      timestamp: "2026-09-11T12:00:00Z",
    }), sourceMarkdown);
  }
  const commandOutput = "first line\n" + "full output\n".repeat(1000);
  assert.equal(transcriptEntryCopyText({
    kind: "commandExecution", summary: "$ printf 'full output'", details: commandOutput,
  }), "printf 'full output'\n" + commandOutput);
  assert.equal(transcriptEntryCopyText({kind: "commandExecution", summary: "$ true"}), "true");
  const sourcePatch = "@@ -1 +1 @@\n-old\n+new\n";
  assert.equal(transcriptEntryCopyText({
    kind: "fileChange", summary: "File changes · completed", details: JSON.stringify([
      {path: "first.txt", kind: {type: "update", move_path: "renamed.txt"}, diff: sourcePatch},
      {path: "second.txt", kind: {type: "add"}, diff: "+contents\n"},
    ]),
  }), "first.txt\nrenamed.txt\n" + sourcePatch + "\n\nsecond.txt\n+contents\n");
  assert.equal(transcriptEntryCopyText({kind: "fileChange", details: "incomplete JSON"}), "incomplete JSON");
  assert.equal(transcriptEntryCopyText({
    kind: "mcpToolCall", summary: "Tool · server/read", details: "{\"result\": \"done\"}",
  }), "Tool · server/read\n\n{\"result\": \"done\"}");
  assert.equal(transcriptEntryCopyText({
    kind: "error", summary: "Turn failed", text: "Disconnected", details: "{\"code\": 1}",
  }), "Turn failed\n\nDisconnected\n\n{\"code\": 1}");
  assert.equal(transcriptEntryCopyText({kind: "unknown", details: "full event"}), "full event");
  assert.equal(transcriptEntryCopyText({kind: "agentMessage", html: "<p>Rendered only</p>"}), "");
  const requests = [];
  const fetchRequest = async (path, options = {}) => {
    requests.push({path, options});
    return {ok: true, status: 200, json: async () => ({})};
  };
  const client = createConversationClient({id: "opaque", basePath: "/shared", fetch: fetchRequest});
  const goalRead = new AbortController();
  await client.goal({signal: goalRead.signal});
  const goalChange = {action: "edit", expectedGoal: {threadId: "trusted", objective: "Prior"}, objective: "Amended", tokenBudget: null};
  await client.mutateGoal(goalChange, {signal: goalRead.signal});
  const goalRequests = requests.splice(0);
  assert.deepEqual(goalRequests.map(({path}) => path), ["/shared/conversations/opaque/goal", "/shared/conversations/opaque/goal"]);
  assert.equal(goalRequests[0].options.method, undefined);
  assert.equal(goalRequests[1].options.method, "POST");
  assert.deepEqual(JSON.parse(goalRequests[1].options.body), goalChange);
  goalRead.abort();
  assert(goalRequests.every(({options}) => options.signal.aborted));

  const directoryRows = Array.from({length: 64}, (_, index) => ({
    id: (index + 1).toString(16).padStart(32, "0"), status: index === 0 ? "blocked" : "active",
    revision: index === 0 ? "9223372036854775807" : "1", locked: index === 0, turns: String(index),
    parent: index === 0 ? "00000000000000000000000000000002" : null,
    replacedBy: index === 0 ? "00000000000000000000000000000041" : null,
  }));
  const directoryRequests = [];
  const directoryClient = createConversationClient({id: "opaque", basePath: "/shared", fetch: async (path, options) => {
    directoryRequests.push({path, options});
    let payload;
    if (path.endsWith("cursor=next_cut")) payload = {
      scope: "scope_one", goals: Array.from({length: 4}, (_, index) => ({
        id: (index + 65).toString(16).padStart(32, "0"), status: "completed", revision: "2",
        locked: false, turns: "0", parent: null, replacedBy: null,
      })), next: null,
    };
    else if (path.includes("&field=wait_for")) payload = {
      scope: "scope_one", id: directoryRows[0].id, field: "wait_for", value: null,
    };
    else payload = {scope: "scope_one", goals: directoryRows, next: "next_cut"};
    return {ok: true, status: 200, json: async () => payload};
  }});
  const firstGoalPage = await directoryClient.goalPage();
  const secondGoalPage = await directoryClient.goalPage({cursor: firstGoalPage.next});
  const selectedGoalField = await directoryClient.goalField({
    scope: firstGoalPage.scope, id: firstGoalPage.goals[0].id, field: "wait_for",
  });
  assert.equal(firstGoalPage.goals[0].revision, "9223372036854775807");
  assert.equal(secondGoalPage.goals.length, 4);
  assert.equal(selectedGoalField.value, null);
  assert.deepEqual(directoryRequests.map(({path}) => path), [
    "/shared/conversations/opaque/goal?view=directory",
    "/shared/conversations/opaque/goal?view=directory&cursor=next_cut",
    `/shared/conversations/opaque/goal?view=directory&scope=scope_one&id=${directoryRows[0].id}&field=wait_for`,
  ]);
  assert(directoryRequests.every(({options}) => options.credentials === "same-origin" && options.signal));

  let invalidCalls = 0;
  const invalidDirectoryClient = createConversationClient({id: "opaque", fetch: async () => {
    invalidCalls++;
    return {ok: true, status: 200, json: async () => ({
      scope: "scope_one", goals: [{...directoryRows[0], revision: "9223372036854775808"}], next: null,
    })};
  }});
  await assert.rejects(invalidDirectoryClient.goalPage(), /Invalid goal directory response/);
  await assert.rejects(invalidDirectoryClient.goalPage({cursor: "bad/token"}), /Invalid goal directory cursor/);
  await assert.rejects(invalidDirectoryClient.goalField({scope: "scope_one", id: directoryRows[0].id, field: "private"}), /Invalid goal field selection/);
  assert.equal(invalidCalls, 1, "invalid selections must not reach transport");

  const invalidDirectoryPages = [
    {scope: null, goals: [], next: null},
    {scope: true, goals: [], next: null},
    {scope: "scope_one", goals: [{...directoryRows[0], id: null}], next: null},
    {scope: "scope_one", goals: [{...directoryRows[0], id: true}], next: null},
    {scope: "scope_one", goals: [
      {...directoryRows[0], id: [directoryRows[0].id]},
      {...directoryRows[1], id: [directoryRows[0].id]},
    ], next: null},
  ];
  for (const payload of invalidDirectoryPages) {
    const invalid = createConversationClient({id: "opaque", fetch: async () => ({
      ok: true, status: 200, json: async () => payload,
    })});
    await assert.rejects(invalid.goalPage(), /Invalid goal directory response/);
  }

  const crossedFieldClient = createConversationClient({id: "opaque", fetch: async () => ({
    ok: true, status: 200, json: async () => ({
      scope: "other_scope", id: directoryRows[0].id, field: "objective", value: "private",
    }),
  })});
  await assert.rejects(crossedFieldClient.goalField({
    scope: "scope_one", id: directoryRows[0].id, field: "objective",
  }), /Invalid goal field response/);
  const directoryID = directoryRows[0].id;
  const crossedDirectoryMutation = createConversationClient({id: "opaque", fetch: async () => ({
    ok: true, status: 200, json: async () => ({scope: "set_new", id: directoryRows[1].id}),
  })});
  await assert.rejects(crossedDirectoryMutation.mutateGoalDirectory({scope: "set_old", id: directoryID, action: "pause"}),
    /Invalid goal change result/);
  const invalidAccountingClient = createConversationClient({id: "opaque", fetch: async () => ({
    ok: true, status: 200, json: async () => ({scope: "set_old", next: null, goals: [{
      ...directoryRows[0], accounting: {tokenBudget: null, tokensUsed: "0", activeMs: "9223372036854775808"},
    }]}),
  })});
  await assert.rejects(invalidAccountingClient.goalPage({accounting: true}), /Invalid goal directory accounting/);
  let stopAttempts = 0;
  const partialStop = {goalPaused: true, interrupted: false, idle: false, interruptError: "unconfirmed"};
  const stopClient = createConversationClient({id: "opaque", fetch: async () => {
    ++stopAttempts;
    return {ok: false, status: 503, json: async () => ({code: "stop_incomplete", error: "Stop is incomplete", stop: partialStop})};
  }});
  await assert.rejects(stopClient.interrupt(), error => error.code === "stop_incomplete" && error.stop === partialStop);
  assert.equal(stopAttempts, 1, "uncertain Stop must never replay");
  const providerRead = new AbortController();
  await client.provider({signal: providerRead.signal});
  const providerRequest = requests.pop();
  assert.equal(providerRequest.path, "/shared/conversations/opaque/provider");
  assert.equal(providerRequest.options.credentials, "same-origin");
  assert.equal(providerRequest.options.method, undefined);
  providerRead.abort();
  const workerRead = new AbortController();
  await client.workerProvider({signal: workerRead.signal});
  await client.workerProviderModels("subscription", {signal: workerRead.signal});
  const workerChange = {operationId: "64a12fe8-b82a-4cb7-b777-dab94b7eb8c7", expectedRevision: "rev:one", providerId: "subscription", model: "target"};
  await client.changeWorkerProvider(workerChange, {signal: workerRead.signal});
  await client.workerProviderOperation(workerChange.operationId, {signal: workerRead.signal});
  const workerRequests = requests.splice(0);
  assert.deepEqual(workerRequests.map(({path}) => path), [
    "/shared/conversations/opaque/worker-provider",
    "/shared/conversations/opaque/worker-provider/models?providerId=subscription",
    "/shared/conversations/opaque/worker-provider",
    `/shared/conversations/opaque/worker-provider/operation?operationId=${workerChange.operationId}`,
  ]);
  assert.equal(workerRequests[2].options.method, "POST");
  assert.deepEqual(JSON.parse(workerRequests[2].options.body), workerChange);
  assert.equal("reasoningEffort" in JSON.parse(workerRequests[2].options.body), false);
  workerRead.abort();
  assert(workerRequests.every(({options}) => options.signal.aborted));
  assert.equal(providerRequest.options.signal.aborted, true);
  await client.thread();
  await client.threadPage();
  await client.threadPage({cursor: "A/B?=+"});
  await client.pending();
  await client.queue();
  await client.models();
  await client.modes();
  await client.message("hello", "2a0e3d66-f923-4c79-bde5-c25c1edfd02b", true);
  await client.acknowledgeMessages([]);
  await client.queueMessage("later", "1a0e3d66-f923-4c79-bde5-c25c1edfd02b");
  await client.deleteQueued("queued-1");
  await client.deleteQueued("start");
  await client.startQueue("queued-1");
  await client.settings("model", "high", "plan");
  await client.interrupt();
  await client.respond("request-1", {decision: "accept"});
  await client.snooze("request-2");
  assert.deepEqual(requests.map(({path}) => path), [
    "/shared/conversations/opaque/thread",
    "/shared/conversations/opaque/thread/page",
    "/shared/conversations/opaque/thread/page?cursor=A%2FB%3F%3D%2B",
    "/shared/conversations/opaque/pending",
    "/shared/conversations/opaque/queue",
    "/shared/conversations/opaque/models",
    "/shared/conversations/opaque/collaboration-modes",
    "/shared/conversations/opaque/message",
    "/shared/conversations/opaque/message-ack",
    "/shared/conversations/opaque/queue",
    "/shared/conversations/opaque/queue/queued-1",
    "/shared/conversations/opaque/queue/start",
    "/shared/conversations/opaque/queue/start",
    "/shared/conversations/opaque/settings",
    "/shared/conversations/opaque/interrupt",
    "/shared/conversations/opaque/respond",
    "/shared/conversations/opaque/respond",
  ]);
  assert.equal(client.eventsPath(), "/shared/conversations/opaque/events");
  await client.snooze("bound", "offer-token");
  assert.deepEqual(JSON.parse(requests.at(-1).options.body), {id: "bound", snooze: true, token: "offer-token"});
  for (const notSent of [true, false]) {
    const unavailable = createConversationClient({id: "opaque", basePath: "/shared", fetch: async () => ({
      ok: false, status: 503, json: async () => ({error: "Connection changed", code: "prompt_transport", notSent}),
    })});
    await assert.rejects(unavailable.respond("bound", {token: "offer-token", decision: "accept"}), error =>
      error.status === 503 && error.code === "prompt_transport" && error.notSent === notSent);
  }

  assert.equal(JSON.parse(requests[7].options.body).retry, true);
  assert.equal(Object.hasOwn(JSON.parse(requests[7].options.body), "delivery"), false);
  for (const delivery of ["steer", "followUp"]) {
    const pending = createConversationClient({id: "opaque", fetch: async (_, init) => {
      const input = JSON.parse(init.body);
      assert.equal(input.delivery, delivery);
      assert.equal(input.retry, true);
      return {ok: false, status: 409, json: async () => ({code: "message_pending", pending: true,
        clientUserMessageId: input.clientUserMessageId, delivery})};
    }});
    await assert.rejects(pending.message("literal", "exact-id", true, [], delivery), error =>
      error.status === 409 && error.code === "message_pending" && error.pending === true &&
      error.clientUserMessageId === "exact-id" && error.delivery === delivery && !error.notSent);
  }
  const queueChange = {action: "edit", queuedSubmissionId: "original-token",
    clientUserMessageId: "1a0e3d66-f923-4c79-bde5-c25c1edfd02b", retry: true, message: "revised"};
  const queueSignal = new AbortController().signal;
  await client.mutateQueue(queueChange, {signal: queueSignal});
  assert.equal(requests.at(-1).path, "/shared/conversations/opaque/queue/mutate");
  assert.equal(requests.at(-1).options.method, "POST");
  assert.equal(requests.at(-1).options.signal.aborted, false);
  assert.deepEqual(JSON.parse(requests.at(-1).options.body), queueChange);

  const compatibilityClient = createConversationClient({
    id: "opaque", basePath: "/shared", conversationPath: "/api/sessions/opaque",
    fetch: fetchRequest,
  });
  await compatibilityClient.thread();
  assert.equal(requests.at(-1).path, "/api/sessions/opaque/thread");
  assert.equal(compatibilityClient.eventsPath(), "/api/sessions/opaque/events");
  assert.throws(() => createConversationClient({
    id: "opaque", conversationPath: "https://untrusted.example/conversation",
  }), /conversationPath must be an absolute URL path/);
  assert.throws(() => createConversationClient({
    id: "opaque", conversationPath: "/\\untrusted.example/conversation",
  }), /conversationPath must be an absolute URL path/);
  assert.throws(() => createConversationClient({
    id: "opaque", basePath: "/\\untrusted.example",
  }), /basePath must be an absolute URL path/);
  assert.throws(() => createConversationClient({
    id: "opaque", conversationPath: "/api\\sessions/opaque",
  }), /conversationPath must be an absolute URL path/);
  assert.throws(() => createConversationClient({
    id: "opaque", conversationPath: "/api/old/../sessions/opaque",
  }), /conversationPath must be a canonical absolute URL path/);
  assert.throws(() => createConversationClient({
    id: "opaque", conversationPath: "/api/%73essions/opaque",
  }), /conversationPath must be an absolute URL path/);
  for (const conversationPath of [
    "/api/.", "/api/segment/..", "/api//", "/api///", "/api/segment/../",
  ]) {
    assert.throws(() => createConversationClient({id: "opaque", conversationPath}),
      /conversationPath must be a canonical absolute URL path/);
  }
  for (const basePath of [
    "/codex/.", "/codex/segment/..", "/codex//", "/codex///", "/codex/segment/../",
    "/café", "/api path", "/api\npath",
  ]) {
    assert.throws(() => createConversationClient({id: "opaque", basePath}), /basePath must be/);
  }
  const basePathAlphabet = new Set(pathContract.basePathAlphabet);
  for (let code = 0x20; code <= 0x7e; code += 1) {
    const character = String.fromCharCode(code);
    const basePath = `/api${character}segment`;
    let accepted = true;
    try {
      createConversationClient({id: "opaque", basePath, fetch: fetchRequest});
    } catch {
      accepted = false;
    }
    assert.equal(accepted, basePathAlphabet.has(character),
      `browser base-path acceptance differed for ASCII ${code}`);
  }
  const safeReservedClient = createConversationClient({
    id: "opaque", basePath: "/api-v1_~!$&()*+,;=:@", fetch: fetchRequest,
  });
  await safeReservedClient.thread();
  assert.equal(requests.at(-1).path, "/api-v1_~!$&()*+,;=:@/conversations/opaque/thread");
  for (const id of [".", ".."]) {
    assert.throws(() => createConversationClient({id}), /conversation id is invalid/);
  }
  for (const id of ["a".repeat(257), "ž".repeat(129), "\ud800"]) {
    assert.throws(() => createConversationClient({id}), /conversation id is invalid/);
  }
  const maximumIDClient = createConversationClient({
    id: "ž".repeat(128), basePath: "/codex", fetch: fetchRequest,
  });
  await maximumIDClient.thread();
  assert.equal(requests.at(-1).path,
    `/codex/conversations/${"%C5%BE".repeat(128)}/thread`);
  await maximumIDClient.deleteQueued("ž".repeat(128));
  assert.equal(requests.at(-1).path,
    `/codex/conversations/${"%C5%BE".repeat(128)}/queue/${"%C5%BE".repeat(128)}`);
  assert.throws(() => maximumIDClient.deleteQueued("ž".repeat(129)),
    /queued message id is invalid/);
  const requestsBeforeInvalidQueueStarts = requests.length;
  for (const id of ["", ".", "..", "queued/item", "queued\0item", "a".repeat(257),
    "ž".repeat(129), "\ud800"]) {
    assert.throws(() => maximumIDClient.startQueue(id), /queued message id is invalid/);
  }
  assert.equal(requests.length, requestsBeforeInvalidQueueStarts);
  await maximumIDClient.startQueue(" queued item ");
  assert.equal(JSON.parse(requests.at(-1).options.body).queuedSubmissionId, " queued item ");
  await maximumIDClient.startQueue("ž".repeat(128));
  assert.equal(JSON.parse(requests.at(-1).options.body).queuedSubmissionId, "ž".repeat(128));
  const fixtureClient = createConversationClient({
    id: "fixture", basePath: "/codex", fetch: fetchRequest,
  });
  for (const testCase of pathContract.opaqueIdCases) {
    const id = contractID(testCase);
    const requestCount = requests.length;
    if (!testCase.valid) {
      assert.throws(() => createConversationClient({id, fetch: fetchRequest}), TypeError,
        `conversation accepted fixture case ${testCase.name}`);
      assert.throws(() => fixtureClient.startQueue(id), TypeError,
        `queue start accepted fixture case ${testCase.name}`);
      assert.throws(() => fixtureClient.deleteQueued(id), TypeError,
        `queue deletion accepted fixture case ${testCase.name}`);
      assert.equal(requests.length, requestCount);
      continue;
    }
    const fixtureIDClient = createConversationClient({
      id, basePath: "/codex", fetch: fetchRequest,
    });
    await fixtureIDClient.thread();
    const encoded = testCase.encoded || encodeURIComponent(id);
    assert.equal(requests.at(-1).path, `/codex/conversations/${encoded}/thread`);
    await fixtureClient.startQueue(id);
    assert.equal(JSON.parse(requests.at(-1).options.body).queuedSubmissionId, id);
    await fixtureClient.deleteQueued(id);
    assert.equal(requests.at(-1).path, `/codex/conversations/fixture/queue/${encoded}`);
  }
  const literalEscapeClient = createConversationClient({
    id: "%2F%%41-%2e%2e-ž", basePath: "/codex", fetch: fetchRequest,
  });
  await literalEscapeClient.thread();
  assert.equal(requests.at(-1).path,
    "/codex/conversations/%252F%25%2541-%252e%252e-%C5%BE/thread");
  await literalEscapeClient.deleteQueued("%2F%%41-%2e%2e-ž");
  assert.equal(requests.at(-1).path,
    "/codex/conversations/%252F%25%2541-%252e%252e-%C5%BE/queue/" +
    "%252F%25%2541-%252e%252e-%C5%BE");
  assert.throws(() => literalEscapeClient.deleteQueued("."), /queued message id is invalid/);
  assert.throws(() => literalEscapeClient.deleteQueued(".."), /queued message id is invalid/);
  const literalEscapeStorage = new MemoryStorage();
  await createDurableSender({
    client: literalEscapeClient, storage: literalEscapeStorage, id: "%2F%%41-%2e%2e-ž",
    randomUUID: () => "3b0e3d66-f923-4c79-bde5-c25c1edfd02b",
  }).send("literal escape identity");
  assert.notEqual(literalEscapeStorage.getItem(
    "codex-web:send:/codex:%252F%25%2541-%252e%252e-%C5%BE",
  ), null);
  const rootClient = createConversationClient({id: "opaque", basePath: "/", fetch: fetchRequest});
  await rootClient.thread();
  assert.equal(requests.at(-1).path, "/conversations/opaque/thread");
  assert.equal(rootClient.eventsPath(), "/conversations/opaque/events");
  const rootConversationClient = createConversationClient({
    id: "opaque", conversationPath: "/", fetch: fetchRequest,
  });
  await rootConversationClient.thread();
  assert.equal(requests.at(-1).path, "/thread");
  assert.equal(rootConversationClient.eventsPath(), "/events");

  const sharedStorage = new MemoryStorage();
  const sharedStore = createDurableAttemptStore({
    storage: sharedStorage,
    prefix: "workspace-portal.send-attempt.example.thread-1.",
    decode: (id, value) => (
      value && typeof value.message === "string" && typeof value.context === "string" ?
        {id, message: value.message, context: value.context} : null
    ),
    encode: ({message, context}) => ({message, context}),
  });
  const sharedAttemptA = {
    id: "0a0e3d66-f923-4c79-bde5-c25c1edfd02b", message: "first", context: "plan:a",
  };
  const sharedAttemptB = {
    id: "0b0e3d66-f923-4c79-bde5-c25c1edfd02b", message: "second", context: "plan:b",
  };
  assert.equal(sharedStore.available(), true);
  assert.equal(sharedStore.store(sharedAttemptA), true);
  assert.equal(sharedStore.store(sharedAttemptB), true);
  assert.deepEqual(sharedStore.load(), [sharedAttemptA, sharedAttemptB]);
  assert.equal(sharedStore.remove(sharedAttemptA.id), true);
  assert.deepEqual(sharedStore.load(), [sharedAttemptB]);
  sharedStorage.setItem(
    "workspace-portal.send-attempt.example.thread-1.bad-id", JSON.stringify({message: "bad"}),
  );
  assert.equal(sharedStore.load(), null);
  assert.equal(sharedStore.clear(), true);
  assert.deepEqual(sharedStore.load(), []);

  const discardedWrites = {
    getItem: () => null, key: () => null, get length() { return 0; },
    removeItem() {}, setItem() {},
  };
  const discardedStore = createDurableAttemptStore({
    storage: discardedWrites, prefix: "attempt.",
  });
  assert.equal(discardedStore.available(), false);
  assert.equal(discardedStore.store(sharedAttemptA), false);

  const storage = new MemoryStorage();
  const attempts = [];
  let loseFirstResponse = true;
  const durableClient = {
    async message(message, id, retry) {
      attempts.push({message, id, retry});
      if (loseFirstResponse) {
        loseFirstResponse = false;
        throw new Error("response lost");
      }
      return {turnId: "turn-1", clientUserMessageId: id};
    },
    async acknowledgeMessages(items) {
      return {acknowledgedClientUserMessageIds: items.map((item) => item.clientUserMessageId)};
    },
    async queueMessage(message, id) {
      attempts.push({message, id, queue: true});
      return {id: "queued-1", text: message, clientUserMessageId: id};
    },
  };
  const first = createDurableSender({
    client: durableClient, storage, id: "opaque", basePath: "/codex",
    randomUUID: () => "2a0e3d66-f923-4c79-bde5-c25c1edfd02b",
  });
  await assert.rejects(first.send("hello"), /response lost/);
  const afterReload = createDurableSender({
    client: durableClient, storage, id: "opaque", basePath: "/codex",
    randomUUID: () => "must-not-be-used",
  });
  await afterReload.send("hello");
  assert.deepEqual(attempts, [
    {message: "hello", id: "2a0e3d66-f923-4c79-bde5-c25c1edfd02b", retry: false},
    {message: "hello", id: "2a0e3d66-f923-4c79-bde5-c25c1edfd02b", retry: true},
  ]);
  assert(afterReload.pending(), "receipt must remain until transcript acknowledgement");
  assert.equal(await afterReload.acknowledge([]), false);
  assert.equal(await afterReload.acknowledge([{
    clientUserMessageId: "2a0e3d66-f923-4c79-bde5-c25c1edfd02b",
    clientUserMessageDigest: "a".repeat(64),
  }]), true);
  assert.equal(afterReload.pending(), null);

  let loseQueueResponse = true;
  durableClient.queueMessage = async (message, id) => {
    attempts.push({message, id, queue: true});
    if (loseQueueResponse) {
      loseQueueResponse = false;
      throw new Error("queue response lost");
    }
    return {id: "queued-1", text: message, clientUserMessageId: id};
  };
  const queueAttempt = createDurableSender({
    client: durableClient, storage, id: "opaque", basePath: "/shared",
    randomUUID: () => "1a0e3d66-f923-4c79-bde5-c25c1edfd02b",
  });
  await assert.rejects(queueAttempt.queue("later"), /queue response lost/);
  assert.equal(queueAttempt.pendingQueue().id, "1a0e3d66-f923-4c79-bde5-c25c1edfd02b");
  const queueReload = createDurableSender({
    client: durableClient, storage, id: "opaque", basePath: "/shared",
    randomUUID: () => "must-not-be-used",
  });
  await queueReload.queue("later");
  assert.equal(queueReload.pendingQueue(), null);
  assert.deepEqual(attempts.slice(-2), [
    {message: "later", id: "1a0e3d66-f923-4c79-bde5-c25c1edfd02b", queue: true},
    {message: "later", id: "1a0e3d66-f923-4c79-bde5-c25c1edfd02b", queue: true},
  ]);

  durableClient.queueMessage = async (_, id) => {
    throw Object.assign(new Error("Daybreak is on"), {status:409, code:"daybreak_queue_unavailable", notQueued:true, clientUserMessageId:id});
  };
  await assert.rejects(queueAttempt.queue("draft"), /Daybreak is on/);
  assert.equal(queueAttempt.pendingQueue(), null);
  await queueAttempt.send("draft");
  assert.equal(attempts.at(-1).message, "draft");

  const requestsBeforeUnavailableStorage = attempts.length;
  assert.throws(() => createDurableSender({
    client: durableClient,
    storage: {getItem() { return null; }, setItem() { throw new Error("denied"); }, removeItem() {}},
    id: "opaque", basePath: "/codex",
  }), /Durable browser storage is unavailable/);
  assert.equal(attempts.length, requestsBeforeUnavailableStorage);

  const corrupt = new MemoryStorage();
  corrupt.setItem("codex-web:send:/codex:opaque", "not-json");
  let corruptUUIDCalls = 0;
  const corruptSender = createDurableSender({
    client: durableClient, storage: corrupt, id: "opaque", basePath: "/codex",
    randomUUID() {
      corruptUUIDCalls += 1;
      return "5a0e3d66-f923-4c79-bde5-c25c1edfd02b";
    },
  });
  await assert.rejects(
    corruptSender.send("replacement"), /Stored conversation operation is invalid/,
  );
  assert.throws(corruptSender.pending, /Stored conversation operation is invalid/);
  assert.equal(corruptUUIDCalls, 0);
  assert.equal(attempts.length, requestsBeforeUnavailableStorage);
  const corruptQueue = new MemoryStorage();
  corruptQueue.setItem("codex-web:queue:/codex:opaque", JSON.stringify({id: "bad", message: "later"}));
  const corruptQueueSender = createDurableSender({
    client: durableClient, storage: corruptQueue, id: "opaque", basePath: "/codex",
    randomUUID: () => "must-not-be-used",
  });
  await assert.rejects(
    corruptQueueSender.queue("later"), /Stored conversation operation is invalid/,
  );
  assert.throws(corruptQueueSender.pendingQueue, /Stored conversation operation is invalid/);
  assert.equal(attempts.length, requestsBeforeUnavailableStorage);

  const isolated = new MemoryStorage();
  const isolatedClient = {
    async message(_message, id) { return {turnId: "turn", clientUserMessageId: id}; },
    async acknowledgeMessages() { return {acknowledgedClientUserMessageIds: []}; },
    async queueMessage() { throw new Error("not used"); },
  };
  await createDurableSender({
    client: isolatedClient, storage: isolated, id: "opaque", basePath: "/one",
    randomUUID: () => "3a0e3d66-f923-4c79-bde5-c25c1edfd02b",
  }).send("one");
  await createDurableSender({
    client: isolatedClient, storage: isolated, id: "opaque", basePath: "/two",
    randomUUID: () => "4a0e3d66-f923-4c79-bde5-c25c1edfd02b",
  }).send("two");
  assert.deepEqual([...isolated.values.keys()].sort(), [
    "codex-web:send:/one:opaque",
    "codex-web:send:/two:opaque",
  ]);

  const endpointStorage = new MemoryStorage();
  await createDurableSender({
    client: isolatedClient, storage: endpointStorage, id: "opaque",
    conversationPath: "/api/first/opaque",
    randomUUID: () => "6a0e3d66-f923-4c79-bde5-c25c1edfd02b",
  }).send("first");
  await createDurableSender({
    client: isolatedClient, storage: endpointStorage, id: "opaque",
    conversationPath: "/api/second/opaque",
    randomUUID: () => "7a0e3d66-f923-4c79-bde5-c25c1edfd02b",
  }).send("second");
  assert.deepEqual([...endpointStorage.values.keys()].sort(), [
    "codex-web:send:path:/api/first/opaque",
    "codex-web:send:path:/api/second/opaque",
  ]);

  const coupledStorage = new MemoryStorage();
  const coupledClient = createConversationClient({
    id: "opaque", conversationPath: "/api/coupled/opaque", fetch: async () => ({
      ok: true,
      status: 200,
      json: async () => ({
        turnId: "turn", clientUserMessageId: "7b0e3d66-f923-4c79-bde5-c25c1edfd02b",
      }),
    }),
  });
  assert.equal(Object.getOwnPropertySymbols(coupledClient).length, 0);
  assert.deepEqual(Reflect.ownKeys(coupledClient).filter((key) => typeof key === "symbol"), []);
  await createDurableSender({
    client: coupledClient, storage: coupledStorage, id: "opaque",
    randomUUID: () => "7b0e3d66-f923-4c79-bde5-c25c1edfd02b",
  }).send("coupled");
  assert.deepEqual([...coupledStorage.values.keys()], [
    "codex-web:send:path:/api/coupled/opaque",
  ]);
  assert.throws(() => createDurableSender({
    client: coupledClient, storage: coupledStorage, id: "opaque",
    conversationPath: "/api/different/opaque",
  }), /durable sender target does not match the conversation client/);
  assert.throws(() => createDurableSender({
    client: coupledClient, storage: coupledStorage, id: "different",
  }), /durable sender id does not match the conversation client/);
  assert.throws(() => createDurableSender({
    client: isolatedClient, storage: coupledStorage, id: "opaque",
  }), /custom conversation client requires an explicit durable target/);
  const invalidTargetStorage = new MemoryStorage();
  let invalidTargetCalls = 0;
  const invalidTargetClient = {
    ...isolatedClient,
    async message() { invalidTargetCalls += 1; return {}; },
  };
  for (const options of [
    {basePath: ""}, {basePath: null}, {basePath: false}, {basePath: 0},
    {conversationPath: ""}, {conversationPath: null},
    {conversationPath: false}, {conversationPath: 0},
  ]) {
    assert.throws(() => createDurableSender({
      client: invalidTargetClient, storage: invalidTargetStorage, id: "opaque", ...options,
    }), /must be an absolute URL path/);
  }
  assert.equal(invalidTargetCalls, 0);
  assert.equal(invalidTargetStorage.length, 0);

  const aliasStorage = new MemoryStorage();
  const aliasClient = {
    ...isolatedClient,
    async message() { throw new Error("response lost"); },
  };
  const legacyAlias = createDurableSender({
    client: aliasClient, storage: aliasStorage, id: "opaque",
    conversationPath: "/api/sessions/opaque", durableNamespace: "conversation:opaque",
    randomUUID: () => "8a0e3d66-f923-4c79-bde5-c25c1edfd02b",
  });
  await assert.rejects(legacyAlias.send("alias message"), /response lost/);
  const canonicalAlias = createDurableSender({
    client: aliasClient, storage: aliasStorage, id: "opaque",
    conversationPath: "/codex/conversations/opaque", durableNamespace: "conversation:opaque",
    randomUUID: () => "9a0e3d66-f923-4c79-bde5-c25c1edfd02b",
  });
  assert.deepEqual(canonicalAlias.pending(), {
    id: "8a0e3d66-f923-4c79-bde5-c25c1edfd02b", message: "alias message", receipt: null,
  });
  assert.deepEqual([...aliasStorage.values.keys()], [
    "codex-web:send:namespace:conversation%3Aopaque",
  ]);

  class FakeElement {
    constructor(name) {
      this.name = name;
      this.className = "";
      this.attributes = {};
      this.children = [];
      this.listeners = new Map();
      this.textContent = "";
      this.value = "";
      this.dataset = {};
      this.ownerDocument = globalThis.document;
    }
    setAttribute(key, value) { this.attributes[key] = String(value); }
    get childNodes() { return this.children; }
    append(...children) { for (const child of children) { child.remove?.(); child.parentElement = this; this.children.push(child); } }
    insertBefore(child, before) { if (child === before) return; child.remove?.(); const at = this.children.indexOf(before); child.parentElement = this; this.children.splice(at < 0 ? this.children.length : at, 0, child); }
    remove() { if (this.parentElement) { const at = this.parentElement.children.indexOf(this); if (at >= 0) this.parentElement.children.splice(at, 1); this.parentElement = null; } }
    focus() { this.focused = true; }
    replaceChildren(...children) {
      this.children.forEach(child => { child.parentElement = null; });
      this.children = [];
      this.append(...children);
      if (this.name === "select" && children[0] && !this.value) {
        this.value = children[0].attributes.value || "";
      }
    }
    addEventListener(name, listener) { this.listeners.set(name, listener); }
    click() { if (!this.disabled) this.listeners.get("click")?.(); }
    showModal() { this.open = true; }
    close() { this.open = false; this.listeners.get("close")?.(); }
    descendants() { return [this, ...this.children.flatMap((child) => child.descendants())]; }
  }
  globalThis.Element = FakeElement;
  globalThis.document = {
    createElement: (name) => new FakeElement(name),
    createTextNode: text => Object.assign(new FakeElement("#text"), {textContent: text}),
    createElementNS: (_namespace, name) => new FakeElement(name),
  };
  // Mount the shared Goals controls on the established dialog and form.
  {
    const {mountGoalView} = await import("../conversation/assets/conversation.js");
    function createGoalControls() {
      const elements = new Map();
      const document = Object.assign(new EventTarget(), {
        hidden: false, getElementById: name => elements.get(name.slice(5)),
        createElement: name => new GoalElement(name),
      });
      class GoalElement extends FakeElement {
        constructor(name) {
          super(name);
          this.style = {};
          this.classList = {add: name => { this.className = [this.className, name].filter(Boolean).join(" "); }};
        }
        before(...nodes) { for (const node of nodes) this.parentElement.insertBefore(node, this); }
        after(node) { this.parentElement.insertBefore(node, this.parentElement.children[this.parentElement.children.indexOf(this) + 1]); }
        get firstElementChild() { return this.children[0] ?? null; }
        get nextElementSibling() {
          return this.parentElement?.children[this.parentElement.children.indexOf(this) + 1] ?? null;
        }
        contains(node) { return this.descendants().includes(node); }
        focus() { document.activeElement = this; }
        removeAttribute(name) { delete this.attributes[name]; }
        querySelector() { return this.children.find(child => child.name === "option" && child.value === "default"); }
        replaceChildren(...children) {
          super.replaceChildren(...children);
          if (this.name === "select") this.value = children[0]?.value ?? "";
        }
      }
      const root = new GoalElement("main"), actions = new GoalElement("div");
      for (const name of ["strip", "set", "dialog", "title", "details", "summary", "objective", "status", "state",
        "tokens", "budget", "time", "close", "edit-form", "draft", "budget-mode", "budget-draft", "budget-custom",
        "budget-default-hint", "edit", "save", "edit-cancel", "pause", "resume", "clear", "idle-hint"]) {
        const element = new GoalElement(name);
        elements.set(name, element);
      }
      const get = name => elements.get(name);
      root.append(get("strip"), get("set"), get("dialog"));
      for (const [name, node] of elements) {
        if (!["strip", "set", "dialog"].includes(name)) get("dialog").append(node);
      }
      const defaultBudget = Object.assign(new GoalElement("option"), {value: "default", textContent: "Default (recommended)"});
      get("budget-mode").append(defaultBudget);
      actions.append(get("edit-cancel"), get("save"), get("edit"), get("pause"), get("resume"), get("clear"), get("close"));
      get("dialog").append(actions);
      return {document, root, get};
    }
    const entries = root => root.descendants().filter(node => node.className === "codex-goal-entry");
    const entryValue = (entry, label) => entry?.descendants().find(node =>
      node.name === "dt" && node.textContent === label)?.nextElementSibling;
    function entryGet(entry, name) {
      if (name === "objective") return entry?.children[1];
      if (name === "state") return entryValue(entry, "Status");
      if (name === "details") return entryValue(entry, "Status")?.parentElement;
      return entry?.descendants().find(node => node.name === "button" && node.textContent.toLowerCase() === name);
    }
    const id = directoryRows[0].id, otherID = directoryRows[1].id;
    const writes = [], reads = [];
    let mayWrite = true, mayEdit = true, mayReadField = true;
    let pageScope = "set_one", status = "budget_limited", stale = true;
    let holdWrite = false, finishWrite, writeSignal, cleared = false, fieldValue = "Full original objective";
    let tokenBudget = "500", tokensUsed = "0", activeMs = "1000";
    const {document, root, get} = createGoalControls();
    const present = (body, status = 200) => ({ok: status === 200, status, json: async () => body});
    const rows = () => [{...directoryRows[1], locked: true}, {...directoryRows[0], locked: false, status,
      accounting: {tokenBudget, tokensUsed, activeMs}}];
    const client = createConversationClient({id: "opaque", basePath: "/shared", fetch: async (path, options) => {
      const query = new URL(path, "https://example.test").searchParams;
      assert.equal(query.get("view"), "directory");
      if (options.method === "POST") {
        assert.equal(path, "/shared/conversations/opaque/goal?view=directory");
        const change = JSON.parse(options.body);
        writes.push(change);
        assert.equal(change.scope, pageScope);
        if (holdWrite) {
          writeSignal = options.signal;
          return new Promise(resolve => {finishWrite = () => resolve(present({scope: "set_late", id}));});
        }
        if (stale) {
          stale = false;
          pageScope = "set_two";
          tokenBudget = "700";
          fieldValue = "Changed by another caller";
          return present({code: "goal_stale", error: "private diagnostic"}, 409);
        }
        pageScope += "_updated";
        if (change.action === "resume") status = "active";
        if (change.action === "pause") status = "paused";
        if (change.action === "clear") cleared = true;
        if (change.action === "create") {status = "active"; cleared = false;}
        if (change.action === "edit" && Object.hasOwn(change, "tokenBudget")) tokenBudget = change.tokenBudget;
        return present({scope: pageScope, id: change.id ?? id});
      }
      reads.push(Object.fromEntries(query));
      if (query.has("field")) return present({scope: pageScope, id, field: "objective", value: fieldValue});
      assert.equal(query.get("accounting"), "true");
      return present({scope: pageScope, goals: cleared ? [rows()[0]] : rows(), next: null});
    }});
    const view = mountGoalView({document, isCurrent: () => true, confirm: () => true,
      directory: {accounting: true, goalPage: client.goalPage, goalField: client.goalField,
        readEditObjective: client.goalField, canReadField: () => mayReadField, canEditObjective: () => mayEdit,
        canWrite: () => mayWrite, mutateGoalDirectory: client.mutateGoalDirectory}});
    const tick = () => new Promise(resolve => setImmediate(resolve));
    const submit = () => get("edit-form").listeners.get("submit")({preventDefault() {}});
    const selectGoal = value => {
      const control = root.descendants().find(node => node.name === "select" && node !== get("budget-mode"));
      control.value = value;
      control.listeners.get("change")();
    };
    document.hidden = true;
    document.dispatchEvent(new Event("visibilitychange"));
    assert.equal(get("strip").hidden, false, "backgrounding preserves the Goals button");
    get("strip").click();
    assert(!get("dialog").open);
    document.hidden = false;
    document.dispatchEvent(new Event("visibilitychange"));
    assert.equal(get("strip").hidden, false);
    assert.deepEqual(reads, []);
    get("strip").click();
    await tick();
    assert.equal(reads.length, 1, "opening Goals reads only one page");
    assert(root.descendants().some(node => node.textContent === "0 tokens used"));
    assert(root.descendants().some(node => node.textContent === "Active for 1 second"));
    assert(root.descendants().some(node => node.textContent === "Token budget unknown"));
    selectGoal(otherID);
    assert.equal(get("edit").hidden, true, "locked row cannot open the editor");
    selectGoal(id);
    get("edit").click();
    await tick();
    assert.equal(reads.length, 2, "Edit explicitly obtains the original objective once");
    assert.equal(get("draft").value, "Full original objective");
    get("draft").value = "  Keep my draft  ";
    get("draft").listeners.get("input")();
    submit();
    await tick();
    assert.equal(reads.length, 3, "conflict reloads the directory once");
    assert.equal(writes.length, 1);
    assert.deepEqual(writes[0], {scope: "set_one", action: "edit", id, objective: "Keep my draft"});
    assert.equal(get("draft").value, "  Keep my draft  ");
    assert.match(get("status").textContent, /Review the current goal and your draft/);
    assert(get("save").disabled);
    submit();
    assert.equal(writes.length, 1, "conflict cannot silently rebase a draft");
    get("edit").click();
    await tick();
    assert.equal(get("draft").value, "  Keep my draft  ");
    assert.equal(get("budget-draft").value, "700", "rebase refreshes untouched budget");
    assert.equal(get("objective").textContent, "Changed by another caller", "explicit edit shows current wording beside the dirty draft");
    submit();
    await tick();
    assert.deepEqual(writes[1], {scope: "set_two", action: "edit", id, objective: "Keep my draft"});
    assert.equal(get("draft").value, "");
    assert.equal(get("status").textContent, "Goal saved.");

    get("edit").click();
    await tick();
    get("budget-mode").value = "default";
    get("budget-mode").listeners.get("change")();
    submit();
    await tick();
    assert.deepEqual(writes[2], {scope: "set_two_updated", action: "edit", id, tokenBudget: null});
    assert(root.descendants().some(node => node.textContent === "No goal token budget"));
    get("resume").click();
    await tick();
    get("pause").click();
    await tick();
    get("clear").click();
    await tick();
    assert.deepEqual(writes.slice(3).map(change => [change.action, change.id]), [["resume", id], ["pause", id], ["clear", id]]);
    get("set").click();
    get("draft").value = "New goal";
    get("draft").listeners.get("input")();
    submit();
    await tick();
    assert.deepEqual(writes[6], {scope: "set_two_updated_updated_updated_updated_updated", action: "create", objective: "New goal"});
    assert.equal(get("status").textContent, "Goal saved.");

    holdWrite = true;
    get("edit").click();
    await tick();
    get("draft").value = "In-flight edit";
    get("draft").listeners.get("input")();
    submit();
    await tick();
    mayEdit = false;
    view.refreshAccess();
    assert(writeSignal.aborted);
    assert.equal(get("draft").value, "", "withdrawing the edit grant clears the full-wording draft");
    finishWrite();
    await tick();
    assert.equal(writes.length, 8, "authority withdrawal must not replay");
    assert.match(get("status").textContent, /Could not confirm/);
    const reloadGoals = root.descendants().find(node => node.textContent === "Reload goals");
    reloadGoals.click();
    await tick();
    get("pause").click();
    await tick();
    mayWrite = false;
    view.refreshAccess();
    assert(writeSignal.aborted);
    finishWrite();
    await tick();
    assert.equal(writes.length, 9);
    mayReadField = false;
    view.refreshAccess();
    assert.equal(get("edit").hidden, true);
    assert.equal(root.descendants().find(node => node.textContent === "Show field").hidden, true);
    assert.equal(get("details").hidden, false, "independent metadata stays visible");
    view.invalidate();
    assert.equal(get("dialog").open, false);

    const singleton = mountGoalView({document, isCurrent: () => true});
    singleton.apply({snapshot: {threadId: "thread", goal: {threadId: "thread", objective: "Ordinary goal",
      status: "paused", tokenBudget: null, tokensUsed: 0, timeUsedSeconds: 0, createdAt: 1, updatedAt: 1}}});
    assert.equal(get("objective").textContent, "Ordinary goal");
    assert.equal(get("state").textContent, "Paused");
    assert.equal(get("budget").textContent, "No goal token budget");

    // A verified directory row can be paused while its objective is unavailable.
    {
      const {document, root, get} = createGoalControls();
      const changes = [], editReads = [];
      let mayRead = true, editProof = otherID;
      let scope = "pause_scope";
      const rows = [directoryRows[0], directoryRows[1]].map(row => ({...row, status: "active", locked: false}));
      const goalField = async ({scope, id: goalID, field}) => {
        if (goalID === id) throw Object.assign(new Error(), {status: 503, code: "goal_unavailable"});
        return {scope, id: goalID, field, value: "Another objective"};
      };
      const view = mountGoalView({document, isCurrent: () => true, directory: {
        selectedDetails: true, goalPage: async () => ({scope, goals: rows, next: null}),
        goalField, canReadField: () => mayRead,
        readEditObjective: async ({scope, id, field}) => {
          editReads.push({scope, id, field});
          return {scope, id: editProof, field, value: "Full editing objective"};
        },
        canEditObjective: () => true, canWrite: () => true,
        mutateGoalDirectory: async change => {
          changes.push(change);
          scope = "pause_saved";
          rows[0] = {...rows[0], status: "paused"};
          return {scope, id: change.id};
        },
      }});
      get("strip").click();
      await tick();
      const [first, second] = entries(root);
      const control = name => entryGet(first, name);
      assert.equal(control("state").textContent, "Active");
      assert.equal(control("objective").textContent, "Couldn’t load the objective.");
      assert.equal(entryGet(second, "objective").textContent, "Another objective");
      assert.equal(entryGet(second, "objective").name, "p");
      assert(!root.descendants().some(node => [id, otherID, "Reload goals", "Saved goals"].includes(node.textContent)));
      assert.equal(control("pause").hidden, false);
      assert.equal(control("pause").disabled, false);
      control("edit").click();
      await tick();
      assert.deepEqual(editReads, [{scope, id, field: "objective"}]);
      assert.equal(get("edit-form").hidden, true, "Edit still rejects the wrong goal proof");
      editProof = id;
      control("edit").click();
      await tick();
      assert.equal(get("draft").value, "Full editing objective");
      get("edit-cancel").click();
      mayRead = false;
      view.refreshAccess();
      assert(entryGet(second, "objective").hidden);
      assert.equal(control("pause").disabled, false);
      control("pause").click();
      await tick();
      assert.deepEqual(changes, [{scope: "pause_scope", action: "pause", id}]);
      assert.equal(control("state").textContent, "Paused");
    }

    // Both rows are actionable before their literals arrive. Crossing replies
    // after a write cannot rebind the fresh, reordered page to an old cut.
    {
      const {document, root, get} = createGoalControls();
      const calls = [], writes = [];
      const objectives = ["Review the fixture output\n".repeat(35), "Verify the next fixture step\n".repeat(40)];
      const rows = [id, otherID].map(id => ({...directoryRows[0], id, status: "blocked", locked: false, parent: null, replacedBy: null}));
      let updated = false, busy = true, fieldGrant = true, pageReads = 0;
      const client = createConversationClient({id: "opaque", fetch: async (path, options) => {
        const query = new URL(path, "https://example.test").searchParams;
        if (options.method === "POST") {
          writes.push(JSON.parse(options.body));
          updated = true;
          return present({scope: "receipt", id: otherID});
        }
        const scope = updated ? "next_cut" : "first_cut";
        const field = query.get("field");
        if (!field) {
          pageReads++;
          if (!updated) {
            assert.equal(query.get("objective"), "auto");
            return present({scope, goals: rows, next: null, objective: null});
          }
          assert(!query.has("objective"));
          return present({scope, goals: [{...rows[1], status: "active"}, rows[0]], next: null});
        }
        assert.equal(query.get("scope"), scope);
        const addressed = query.get("id"), {promise, resolve} = Promise.withResolvers();
        const call = {field, addressed, scope, signal: options.signal,
          answer(value) { resolve(present({scope, id: addressed, field, value})); }};
        calls.push(call);
        return promise;
      }});
      const view = mountGoalView({document, isCurrent: () => true, directory: {
        selectedDetails: true, accounting: true, isWorking: () => busy, canWrite: () => true,
        canReadField: () => fieldGrant, goalPage: client.goalPage, goalPageWithObjective: client.goalPageWithObjective,
        goalField: client.goalField, mutateGoalDirectory: client.mutateGoalDirectory,
      }});
      get("strip").click();
      await tick();
      const [first, second] = entries(root);
      const scrollport = get("dialog").children.find(node => node.className === "codex-goal-scrollport");
      assert(scrollport?.contains(first) && scrollport.contains(second));
      assert.equal(get("close").parentElement.parentElement, get("dialog"));
      assert(!scrollport.contains(get("close")));
      assert(!scrollport.contains(get("save")));
      const resume = entryGet(second, "resume");
      assert.deepEqual(calls.map(call => [call.addressed, call.field]), [[id, "objective"], [otherID, "objective"]]);
      assert.equal(entryGet(first, "state").textContent, "Blocked");
      assert.equal(entryGet(second, "state").textContent, "Blocked");
      assert.equal(resume.hidden, false);
      assert.equal(resume.disabled, true);
      assert(second.descendants().some(node => node.textContent === "The lead is working. You can resume this goal when the turn ends."));
      resume.click();
      assert.equal(writes.length, 0);
      busy = false;
      view.refreshAccess();
      assert.equal(resume.disabled, false, "both objective reads still pending");
      assert.equal(entryGet(second, "objective").textContent, "Loading objective…");
      calls[1].answer(objectives[1]);
      await tick();
      assert.equal(entryGet(second, "objective").textContent, objectives[1]);
      assert.equal(entryGet(first, "objective").textContent, "Loading objective…");
      assert.equal(calls[2].field, "blocker");
      calls[0].answer(objectives[0]);
      await tick();
      assert.equal(entryGet(first, "objective").textContent, objectives[0]);
      assert.equal(calls[3].field, "blocker");
      calls[3].answer("Second goal’s blocker");
      await tick();
      assert.equal(entryValue(second, "Blocker").textContent, "Second goal’s blocker");
      assert.equal(calls[4].field, "wait_for");
      calls[4].answer(null);
      await tick();
      assert(entryValue(first, "Waiting for").parentElement.hidden);
      assert.equal(calls[5].field, "wait_for");
      calls[2].answer("First goal’s blocker");
      await tick();
      assert.equal(entryValue(first, "Blocker").textContent, "First goal’s blocker");
      assert.equal(entryValue(second, "Blocker").textContent, "Second goal’s blocker");
      scrollport.scrollTop = 137;
      resume.click();
      resume.click();
      await tick();
      assert.deepEqual(writes, [{scope: "first_cut", action: "resume", id: otherID}]);
      assert.equal(pageReads, 2);
      assert(calls[2].signal.aborted && calls[5].signal.aborted);
      assert.deepEqual(entries(root), [second, first]);
      assert.equal(scrollport.scrollTop, 137, "the fresh directory preserves the dialog body position");
      assert.deepEqual(second.children.slice(1, 5).map(node => node.className),
        ["goal-text", "codex-goal-entry-summary", "codex-goal-entry-details", "codex-goal-entry-accounting"]);
      assert.equal(entryGet(second, "state").textContent, "Active");
      assert.equal(entryGet(second, "objective").textContent, objectives[1]);
      assert.equal(get("status").textContent, "Goal resumed.");
      calls[5].answer("Old cut waiting reason");
      await tick();
      assert(!root.descendants().some(node => /Old cut/.test(node.textContent)));
      fieldGrant = false;
      view.refreshAccess();
      for (const call of calls.filter(call => call.scope === "next_cut")) call.answer("Withdrawn literal");
      await tick();
      assert(entryGet(second, "objective").hidden);
      assert(!root.descendants().some(node => node.textContent === "Withdrawn literal"));
      assert.deepEqual(writes, [{scope: "first_cut", action: "resume", id: otherID}]);
      view.invalidate();
    }

    // A recovered directory still needs its display fields after the exact
    // Edit base settles or is cancelled. Neither path retries the stale write.
    for (const outcome of ["settled", "cancelled", "withdrawn"]) {
      const {document, root, get} = createGoalControls();
      const rows = [id, otherID].map(id => ({...directoryRows[0], id, status: "blocked", locked: false, parent: null, replacedBy: null}));
      const displayReads = [], editReads = [], writes = [];
      const held = Promise.withResolvers();
      let pageReads = 0, fieldRight = true, working = false;
      const view = mountGoalView({document, isCurrent: () => true, directory: {
        selectedDetails: true, accounting: true, isWorking: () => working, canWrite: () => true,
        canReadField: () => fieldRight, canEditObjective: () => fieldRight,
        goalPage: async () => {
          pageReads++;
          if (pageReads === 2 || pageReads === 3) throw Object.assign(new Error(), {status: 503, code: "goal_unavailable"});
          return {scope: pageReads === 1 ? "old_edit" : "new_edit", goals: rows, next: null};
        },
        goalField: async ({scope, id, field}) => {
          displayReads.push({scope, id, field});
          return {scope, id, field, value: `${scope} ${id === otherID ? "second" : "first"} ${field}`};
        },
        readEditObjective: async request => {
          editReads.push(request);
          if (request.scope === "new_edit") return held.promise;
          return {...request, value: "Original editable objective"};
        },
        mutateGoalDirectory: async change => {
          writes.push(change);
          throw Object.assign(new Error(), {status: 409, code: "goal_stale"});
        },
      }});
      get("strip").click();
      await tick();
      const [first, second] = entries(root);
      const edit = entryGet(second, "edit");
      edit.click();
      await tick();
      get("draft").value = "Keep this dirty draft";
      get("draft").listeners.get("input")();
      get("budget-mode").value = "custom";
      get("budget-mode").listeners.get("change")();
      get("budget-draft").value = "900";
      get("budget-draft").listeners.get("input")();
      get("edit-form").listeners.get("submit")({preventDefault() {}});
      await tick();
      assert.equal(pageReads, 3, "the automatic directory recovery exhausts the existing retry");
      assert(get("save").disabled);
      assert.equal(get("draft").value, "Keep this dirty draft");
      assert.equal(get("budget-draft").value, "900");
      edit.click();
      await tick();
      assert.equal(pageReads, 4);
      const retry = editReads[1];
      assert.equal(retry.scope, "new_edit");
      assert.equal(retry.id, otherID);
      assert.equal(displayReads.filter(read => read.scope === "new_edit").length, 0, "the exact recovered Edit base goes first");
      if (outcome === "cancelled") get("edit-cancel").click();
      if (outcome === "withdrawn") { fieldRight = false; view.refreshAccess(); }
      if (outcome !== "settled") {
        assert(retry.signal.aborted);
        await tick();
        if (outcome === "cancelled") assert.equal(entryGet(first, "objective").textContent, "new_edit first objective",
          "Cancel must resume the current page queue without waiting for a late reply");
      }
      held.resolve({...retry, value: "Verified new edit base"});
      await tick();
      if (outcome === "settled") {
        assert.equal(get("draft").value, "Keep this dirty draft");
        assert.equal(get("budget-draft").value, "900");
        assert.equal(get("save").disabled, false);
        assert.equal(entryGet(first, "objective").textContent, "new_edit first objective",
          "the recovered directory must restart its display queue after the exact Edit base settles");
        working = true;
        view.refreshAccess();
        assert(get("save").disabled);
        assert(!get("idle-hint").hidden, "a disabled draft Save explains current Activity");
        assert.equal(get("idle-hint").parentElement, get("save").parentElement.parentElement);
        working = false;
        view.refreshAccess();
        assert.equal(get("save").disabled, false);
        assert(get("idle-hint").hidden);
        get("edit-cancel").click();
      }
      assert(get("dialog").open);
      assert.deepEqual(entries(root), [first, second]);
      assert.equal(get("draft").value, "");
      assert.deepEqual(writes, [{scope: "old_edit", action: "edit", id: otherID, objective: "Keep this dirty draft", tokenBudget: 900}]);
      const recovered = displayReads.filter(read => read.scope === "new_edit");
      if (outcome === "withdrawn") {
        assert.deepEqual(recovered, []);
        assert(entryGet(first, "objective").hidden && entryGet(second, "objective").hidden);
      } else {
        assert.equal(entryGet(first, "objective").textContent, "new_edit first objective");
        assert.equal(entryGet(second, "objective").textContent,
          outcome === "settled" ? "Verified new edit base" : "new_edit second objective");
        for (const [entry, label] of [[first, "first"], [second, "second"]]) {
          assert.equal(entryValue(entry, "Blocker").textContent, `new_edit ${label} blocker`);
          assert.equal(entryValue(entry, "Waiting for").textContent, `new_edit ${label} wait_for`);
        }
        assert.equal(recovered.length, outcome === "settled" ? 5 : 6);
        assert.equal(new Set(recovered.map(read => `${read.id}:${read.field}`)).size, recovered.length);
      }
      view.invalidate();
    }

    // A stale sibling reply still fences an ordinary held Edit before its old
    // exact-cut base can attach to a draft.
    {
      const {document, root, get} = createGoalControls();
      const rows = [id, otherID].map(id => ({...directoryRows[0], id, status: "blocked", locked: false, parent: null, replacedBy: null}));
      const sibling = Promise.withResolvers(), heldEdit = Promise.withResolvers();
      let pageReads = 0, editRequest;
      const view = mountGoalView({document, isCurrent: () => true, directory: {
        selectedDetails: true, canReadField: () => true, canEditObjective: () => true, canWrite: () => true,
        goalPage: async () => ({scope: ++pageReads === 1 ? "old_sibling" : "new_sibling", goals: rows, next: null}),
        goalField: async ({scope, id, field}) => {
          if (scope === "old_sibling" && id === otherID && field === "objective") return sibling.promise;
          return {scope, id, field, value: scope};
        },
        readEditObjective: async request => { editRequest = request; return heldEdit.promise; },
        mutateGoalDirectory: async () => assert.fail("stale reads must never write"),
      }});
      get("strip").click();
      await tick();
      const first = entries(root)[0];
      entryGet(first, "edit").click();
      await tick();
      assert.equal(editRequest.scope, "old_sibling");
      sibling.reject(Object.assign(new Error(), {status: 409, code: "goal_stale"}));
      await tick();
      assert(editRequest.signal.aborted);
      assert.equal(pageReads, 2);
      heldEdit.resolve({...editRequest, value: "Late edit base"});
      await tick();
      assert.equal(get("draft").value, "");
      assert(get("edit-form").hidden);
      assert.equal(entryGet(first, "objective").textContent, "new_sibling");
      assert(get("dialog").open);
      view.invalidate();
    }

    // A verified empty page explains Set goal's ordinary Activity gate.
    {
      const {document, get} = createGoalControls();
      let working = true;
      const view = mountGoalView({document, isCurrent: () => true, directory: {
        selectedDetails: true, isWorking: () => working, canWrite: () => true,
        goalPage: async () => ({scope: "empty_goals", goals: [], next: null}),
        mutateGoalDirectory: async () => assert.fail("Activity must never trigger a write"),
      }});
      get("strip").click();
      await tick();
      assert(!get("set").hidden && get("set").disabled);
      assert(!get("idle-hint").hidden, "a disabled Set goal explains current Activity on an empty page");
      assert.equal(get("idle-hint").textContent, "Wait for the current turn to finish before changing the goal.");
      assert.equal(get("idle-hint").parentElement, get("set").parentElement.parentElement);
      working = false;
      view.refreshAccess();
      assert(!get("set").disabled && get("idle-hint").hidden);
      view.invalidate();
    }

    // Both rows are actionable before any stepped field request completes.
    {
      const {document, root, get} = createGoalControls();
      const scope = "pair_scope", next = "a".repeat(64);
      const rows = [id, otherID].map(id => ({
        id, status: "blocked", revision: "1", locked: false, turns: "0", parent: null, replacedBy: null,
      }));
      const page = {scope, goals: rows, next: null};
      const fields = ["objective", "blocker", "wait_for"].flatMap(field => rows.map(({id}, index) => ({
        scope, id, field, value: field === "wait_for" && index === 1 ? null : `Literal ${field} ${index}`,
      })));
      const calls = [], writes = [];
      const resumedScope = "resumed_scope";
      const resumedPage = {scope: resumedScope, goals: [rows[0], {...rows[1], status: "active"}], next: null};
      let held, resumed = false;
      const client = createConversationClient({id: "opaque", readSteps: true, fetch: async (target, options) => {
        const query = new URL(target, "https://example.test").searchParams;
        const step = new Headers(options.headers).get("X-Workspace-Read-Step");
        if (options.method === "POST") {
          writes.push(JSON.parse(options.body));
          assert.equal(step, null);
          resumed = true;
          return Response.json({scope: resumedScope, id: otherID});
        }
        calls.push({query: query.toString(), step});
        if (query.has("objective")) return Response.json({...page, objective: null});
        if (resumed) {
          if (!query.has("field")) return Response.json(resumedPage);
          assert.equal(query.get("scope"), resumedScope);
          const literal = fields.find(item => item.id === query.get("id") && item.field === query.get("field"));
          return Response.json({...literal, scope: resumedScope, value: literal.value && "Current " + literal.value});
        }
        assert.equal(query.get("details"), "auto");
        if (step === "1") {
          return Response.json({continuation: next}, {status: 202, headers: {"Cache-Control": "no-store"}});
        }
        assert.equal(step, next);
        held = Promise.withResolvers();
        return held.promise;
      }});
      const view = mountGoalView({document, isCurrent: () => true, directory: {
        ...client, selectedDetails: true, accounting: true, canReadField: () => true, canWrite: () => true,
      }});
      const tick = () => new Promise(setImmediate);
      const progressCalls = [
        {query: "view=directory&accounting=true&objective=auto", step: null},
        {query: "view=directory&accounting=true&details=auto", step: "1"},
        {query: "view=directory&accounting=true&details=auto", step: next},
      ];
      get("strip").click();
      await tick();
      assert.deepEqual(calls, progressCalls);
      for (const card of entries(root)) {
        assert.equal(entryGet(card, "state").textContent, "Blocked");
        assert.equal(entryGet(card, "objective").textContent, "Loading objective…");
        assert(!entryGet(card, "resume").disabled && !entryGet(card, "resume").hidden);
      }
      held.resolve(Response.json({...page, fields}));
      await tick();
      for (const [index, card] of entries(root).entries()) {
        assert.equal(entryGet(card, "objective").textContent, `Literal objective ${index}`);
        assert.equal(entryValue(card, "Blocker").textContent, `Literal blocker ${index}`);
        assert.equal(entryValue(card, "Waiting for").textContent, index ? "" : "Literal wait_for 0");
      }
      assert.deepEqual(calls, progressCalls);
      get("close").click();
      get("strip").click();
      await tick();
      const late = held;
      get("close").click();
      late.resolve(Response.json({...page, fields}));
      await tick();
      assert.deepEqual(calls, [...progressCalls, ...progressCalls]);
      assert.equal(entries(root).length, 0, "a closed dialog discards the late bundle");

      get("strip").click();
      await tick();
      const refused = held;
      refused.resolve(Response.json({code: "goal_unavailable"}, {status: 503}));
      await tick();
      assert.equal(calls.length, 3 * progressCalls.length, "bundle failure does not fan out or reread accounting");
      assert.equal(entries(root).length, 2);
      assert(entries(root).every(card => !entryGet(card, "resume").disabled));
      assert.deepEqual(writes, []);

      get("close").click();
      get("strip").click();
      await tick();
      const interrupted = held;
      entryGet(entries(root)[1], "resume").click();
      await tick();
      assert.deepEqual(writes, [{scope, action: "resume", id: otherID}], "one scoped write while the bundle is pending");
      assert.equal(entryGet(entries(root)[1], "state").textContent, "Active");
      assert.equal(entryGet(entries(root)[1], "objective").textContent, "Current Literal objective 1");
      interrupted.resolve(Response.json({...page, fields}));
      await tick();
      assert.equal(entryGet(entries(root)[1], "objective").textContent, "Current Literal objective 1");
      assert.equal(writes.length, 1);
      view.invalidate();
    }

    // Deadline recovery uses the real client while the dialog owns the read.
    {
      const {mock} = require("node:test");
      mock.timers.enable({apis: ["setTimeout"]});
      try {
        const deadline = async (ms = 10_000) => { mock.timers.tick(ms); await tick(); };
        function mountCold(steps, selectedDetails = true, resumeReadback = {}) {
          const {document, root, get} = createGoalControls();
          const calls = [];
          let current = true, fieldRight = true, revised = false, advanced = false, fieldBecameStale = false;
          let fieldIDs = [id];
          let observed = 0;
          document.defaultView = Object.assign(new EventTarget(), {IntersectionObserver: class {
            constructor(callback) { this.callback = callback; }
            observe(target) {
              if (++observed <= 2) queueMicrotask(() => this.callback([{target, isIntersecting: true}]));
            }
            unobserve() {}
            disconnect() {}
          }});
          const client = createConversationClient({id: "opaque", fetch: async (path, options) => {
            const query = new URL(path, "https://example.test").searchParams;
            const method = options.method ?? "GET";
            const field = query.get("field");
            const kind = method === "POST" ? "write" : query.has("objective") ? "combined" : field ?? "page";
            if (revised && kind === "page" && resumeReadback.advance) advanced = true;
            const scope = !revised ? "original" : fieldBecameStale ? "refreshed" : advanced ? "advanced" : "resumed";
            if (field && field !== "objective") {
              assert.equal(query.get("scope"), scope);
              return present({scope, id: query.get("id"), field, value: null});
            }
            const call = {kind, path, signal: options.signal};
            calls.push(call);
            let normal;
            if (kind === "write") {
              assert.deepEqual(JSON.parse(options.body), {scope: "original", action: "resume", id});
              revised = true;
              normal = {scope: "resumed", id};
            } else if (field) {
              assert.equal(query.get("scope"), scope);
              const fieldID = query.get("id");
              assert(fieldIDs.includes(fieldID));
              normal = {scope, id: fieldID, field, value: "Verified objective"};
            } else {
              assert.equal(query.get("accounting"), "true");
              normal = {scope, next: null, goals: [{...directoryRows[0], parent: null, replacedBy: null,
                id: revised && resumeReadback.replaced ? otherID : id,
                revision: revised && resumeReadback.wordingChanged ? "2" : directoryRows[0].revision,
                status: !revised ? "blocked" : fieldBecameStale ?
                  resumeReadback.afterStaleStatus ?? resumeReadback.status ?? "active" :
                  resumeReadback.status ?? "active", locked: false}]};
              call.status = normal.goals[0].status;
            }
            const step = steps[kind]?.shift();
            if (step === "ambiguous") normal.goals.push({...normal.goals[0], id: otherID});
            if (kind === "combined") {
              assert.equal(query.get("objective"), "auto");
              normal.objective = {scope: step === "crossed" ? "crossed" : scope, id, field: "objective", value: "Verified objective"};
              if (step === "ambiguous") normal.objective = null;
              if (step === "paged") {
                normal.goals = Array.from({length: 64}, (_, i) =>
                  ({...normal.goals[0], id: (i + 1).toString(16).padStart(32, "0")}));
                normal.next = "next_cut";
                normal.objective = null;
              }
              if (step === "network") throw new TypeError("Failed to fetch");
              if (step === "truncated") return new Response("{", {headers: {"Content-Type": "application/json"}});
              if (step === "truncated-denial") return new Response("{", {status: 403});
              if (step === "deadline") return new Promise(resolve => { call.release = () => resolve(present(normal)); });
              if (step === "transient") return present({code: "goal_unavailable"}, 503);
            }
            if (normal?.goals) fieldIDs = normal.goals.map(row => row.id);
            if (step === "fetch" || step === "body") {
              const late = new Promise(resolve => { call.release = () => resolve(step === "fetch" ? present(normal) : normal); });
              return step === "fetch" ? late : {...present(normal), json: () => late};
            }
            if (step === "unavailable") return present({code: "goal_unavailable"}, 503);
            if (step === "untyped") return present({code: "other"}, 503);
            if (step === "field-denied") return present({code: "goal_field_denied"}, 403);
            if (step === "denied") return present({code: "denied"}, 403);
            if (step === "abort") throw new DOMException("Conversation request timed out", "AbortError");
            if (step === "stale") {
              fieldBecameStale = !resumeReadback.repeatScope;
              return present({code: "goal_stale"}, 409);
            }
            if (step === "conflict") return present({code: "other"}, 409);
            return present(normal);
          }});
          const view = mountGoalView({document, isCurrent: () => current, directory: {
            selectedDetails, accounting: true, goalPage: client.goalPage, goalField: client.goalField,
            goalPageWithObjective: resumeReadback.combined ? client.goalPageWithObjective : undefined,
            canReadField: () => fieldRight, canWrite: () => true, mutateGoalDirectory: client.mutateGoalDirectory,
            readEditObjective: resumeReadback.combined ? client.goalField : undefined, canEditObjective: () => true,
          }});
          get("strip").click();
          const control = name => selectedDetails && ["objective", "state", "details", "resume", "pause", "edit"].includes(name) ?
            entryGet(entries(root)[0], name) ?? get(name) : get(name);
          return {calls, get: control, root, view, loseScope() { current = false; view.refreshAccess(); },
            loseField() { fieldRight = false; view.refreshAccess(); }};
        }
        const kinds = f => f.calls.map(call => call.kind);
        const cold = mountCold({page: ["fetch"], objective: ["body"]});
        await tick();
        assert.deepEqual(kinds(cold), ["page"]);
        assert.equal(cold.get("status").textContent, "Loading goal…");
        assert(cold.get("resume").hidden);
        await deadline(9_999);
        assert.deepEqual(kinds(cold), ["page"]);
        await deadline(1);
        assert.deepEqual(kinds(cold), ["page", "page", "objective"]);
        assert.equal(cold.calls[0].path, cold.calls[1].path);
        assert(cold.calls[0].signal.aborted);
        assert.equal(cold.get("resume").disabled, false, "metadata is sufficient while wording is pending");
        assert.equal(cold.get("objective").textContent, "Loading objective…");
        await deadline();
        assert.equal(cold.get("objective").textContent, "Verified objective");
        assert.equal(cold.get("state").textContent, "Blocked");
        assert.equal(cold.get("resume").disabled, false);
        assert.equal(cold.calls[2].path, cold.calls[3].path);
        assert(cold.calls[2].signal.aborted);
        for (const call of cold.calls) call.release?.();
        await tick();
        assert.deepEqual(kinds(cold), ["page", "page", "objective", "objective"]);
        assert(!cold.root.descendants().some(node => node.textContent === "Reload goals"));
        cold.view.invalidate();

        const unavailable = mountCold({page: ["unavailable"]});
        await tick();
        assert.deepEqual(kinds(unavailable), ["page", "page", "objective"]);
        assert.equal(unavailable.get("objective").textContent, "Verified objective");
        unavailable.view.invalidate();

        for (const outcome of ["untyped", "denied", "abort", "close", "scope", "legacy"]) {
          const immediate = ["untyped", "denied", "abort"].includes(outcome);
          const f = mountCold({page: [immediate ? outcome : "fetch"]}, outcome !== "legacy");
          await tick();
          if (outcome === "close") f.get("close").click();
          if (outcome === "scope") f.loseScope();
          await deadline();
          assert.deepEqual(kinds(f), ["page"], outcome);
          if (outcome === "denied" || outcome === "close" || outcome === "scope") assert(!f.get("dialog").open);
          f.calls[0].release?.();
          await tick();
          assert.deepEqual(kinds(f), ["page"], outcome);
          f.view.invalidate();
        }

        const withdrawn = mountCold({objective: ["body"]});
        await tick();
        withdrawn.loseField();
        await deadline();
        withdrawn.calls[1].release();
        await tick();
        assert.deepEqual(kinds(withdrawn), ["page", "objective"]);
        assert(withdrawn.get("objective").hidden);
        withdrawn.view.invalidate();

        const exhausted = mountCold({page: ["fetch", "unavailable"]});
        await tick();
        await deadline();
        await deadline();
        assert.deepEqual(kinds(exhausted), ["page", "page"]);
        assert.equal(exhausted.get("status").textContent, "Couldn’t load the goal.");
        exhausted.view.invalidate();

        const staleField = mountCold({objective: ["body", "body"]});
        await tick();
        await deadline();
        await deadline();
        assert.deepEqual(kinds(staleField), ["page", "objective", "objective"]);
        assert.equal(staleField.get("objective").textContent, "Couldn’t load the objective.");
        staleField.view.invalidate();

        for (const lost of [false, true]) {
          const f = mountCold({page: [null, "fetch"], write: [lost ? "body" : null]});
          await tick();
          f.get("resume").click();
          await tick();
          if (lost) await deadline(35_000);
          assert.deepEqual(kinds(f), ["page", "objective", "write", "page"]);
          await deadline();
          assert.deepEqual(kinds(f), ["page", "objective", "write", "page", "page", "objective"]);
          assert.equal(f.get("state").textContent, "Active");
          assert.equal(f.get("objective").textContent, "Verified objective");
          assert.match(f.get("status").textContent, lost ? /^Couldn’t confirm the Resume request\.$/ : /^Goal resumed\.$/);
          for (const call of f.calls) call.release?.();
          await tick();
          assert.equal(f.calls.filter(call => call.kind === "write").length, 1);
          f.view.invalidate();
        }

        const resumeAndPaint = async f => {
          await tick();
          assert.equal(f.get("state").textContent, "Blocked");
          f.get("resume").click();
          await tick();
          assert.equal(f.calls.filter(call => call.kind === "write").length, 1);
        };
        for (const mode of ["success", "ambiguous", "paged", "transient", "deadline", "stale", "crossed", "denied", "abort", "legacy"]) {
          const scenario = mountCold({combined: [mode]}, mode !== "legacy", {combined: true});
          await tick();
          if (mode === "deadline") await deadline();
          const fallback = ["transient", "deadline", "stale"].includes(mode);
          const expanded = mode === "ambiguous" || mode === "paged";
          const expected = mode === "legacy" ? ["page"] : fallback ? ["combined", "page", "objective"] :
            expanded ? ["combined", "objective", "objective"] : ["combined"];
          assert.deepEqual(kinds(scenario), expected);
          if (mode === "success" || fallback || expanded) {
            assert.equal(scenario.get("objective").textContent, "Verified objective");
          } else {
            assert(scenario.get("objective").hidden);
          }
          for (const call of scenario.calls) call.release?.();
          await tick();
          assert.deepEqual(kinds(scenario), expected);
          scenario.view.invalidate();
        }
        const ambiguousFallback = mountCold({combined: ["transient"], page: ["ambiguous"]}, true, {combined: true});
        await tick();
        assert.deepEqual(kinds(ambiguousFallback), ["combined", "page", "objective", "objective"]);
        assert.equal(ambiguousFallback.get("objective").textContent, "Verified objective");
        ambiguousFallback.view.invalidate();

        for (const interruption of ["network", "truncated"]) {
          const opening = mountCold({combined: [interruption]}, true, {combined: true});
          await tick();
          assert.deepEqual(kinds(opening), ["combined", "page"]);
          assert.equal(opening.get("state").textContent, "Blocked");
          assert.equal(opening.get("resume").disabled, false);
          assert(opening.get("objective").hidden);
          opening.view.invalidate();
        }
        const truncatedDenial = mountCold({combined: ["truncated-denial"]}, true, {combined: true});
        await tick();
        assert.deepEqual(kinds(truncatedDenial), ["combined"]);
        assert(!truncatedDenial.get("dialog").open);
        truncatedDenial.view.invalidate();

        for (const outcome of [null, "denied", "unavailable", "stale", "close"]) {
          const fieldRefusal = mountCold({combined: ["field-denied"],
            page: [outcome === "close" ? "body" : outcome]}, true, {combined: true});
          await tick();
          assert.deepEqual(kinds(fieldRefusal), ["combined", "page"]);
          assert.equal(new URL(fieldRefusal.calls[1].path, "https://example.test").search,
            "?view=directory&accounting=true");
          assert(fieldRefusal.get("objective").hidden);
          if (outcome === null) {
            assert(fieldRefusal.get("dialog").open);
            assert.equal(fieldRefusal.get("state").textContent, "Blocked");
            assert.equal(fieldRefusal.get("resume").disabled, false);
            assert(fieldRefusal.get("edit").hidden);
          }
          if (outcome === "denied") assert(!fieldRefusal.get("dialog").open);
          if (outcome === "close") {
            fieldRefusal.get("close").click();
            fieldRefusal.calls[1].release();
            await tick();
            assert(!fieldRefusal.get("dialog").open);
            assert(fieldRefusal.get("objective").hidden);
          }
          assert.deepEqual(kinds(fieldRefusal), ["combined", "page"]);
          fieldRefusal.view.invalidate();
        }

        const earlyResume = mountCold({objective: ["body"]});
        await tick();
        assert.equal(earlyResume.get("objective").textContent, "Loading objective…");
        assert.equal(earlyResume.get("resume").hidden, false);
        assert.equal(earlyResume.get("resume").disabled, false);
        earlyResume.get("resume").click();
        await tick();
        assert.deepEqual(kinds(earlyResume), ["page", "objective", "write", "page", "objective"]);
        assert(earlyResume.calls[1].signal.aborted);
        earlyResume.calls[1].release();
        await tick();
        assert.equal(earlyResume.get("state").textContent, "Active");
        assert.equal(earlyResume.get("status").textContent, "Goal resumed.");
        earlyResume.view.invalidate();

        const heldResume = mountCold({write: ["body"], page: [null, "body"], objective: [null, "body"]},
          true, {advance: true});
        await resumeAndPaint(heldResume);
        assert.equal(heldResume.get("status").textContent, "Saving…");
        assert.equal(heldResume.get("objective").textContent, "Verified objective");
        heldResume.calls.at(-1).release();
        await tick();
        assert.equal(heldResume.get("status").textContent, "Resume accepted. Checking the goal’s status…");
        assert(heldResume.get("details").hidden);
        assert.equal(heldResume.get("objective").textContent, "Verified objective");
        assert(heldResume.get("resume").disabled);
        heldResume.calls.at(-1).release();
        await tick();
        assert.equal(heldResume.get("state").textContent, "Active");
        assert.equal(heldResume.get("status").textContent, "Goal resumed.");
        assert.equal(heldResume.get("objective").textContent, "Verified objective");
        assert.equal(heldResume.get("pause").disabled, false);
        heldResume.calls.at(-1).release();
        await tick();
        assert.deepEqual(kinds(heldResume), ["page", "objective", "write", "page", "objective"]);
        heldResume.view.invalidate();

        const heldStale = mountCold({page: [null, null, "body"], objective: [null, "stale", "body"]},
          true, {advance: true, afterStaleStatus: "blocked"});
        await resumeAndPaint(heldStale);
        assert.equal(heldStale.get("status").textContent, "Resume accepted. Checking the goal’s status…");
        assert(heldStale.get("details").hidden, "stale field withdraws the observed status during refresh");
        assert.equal(heldStale.get("objective").textContent, "Verified objective");
        heldStale.calls.at(-1).release();
        await tick();
        assert.equal(heldStale.get("state").textContent, "Blocked");
        assert.equal(heldStale.get("status").textContent, "Blocked");
        heldStale.loseField();
        heldStale.calls.at(-1).release();
        await tick();
        assert(heldStale.get("objective").hidden);
        assert.equal(heldStale.get("state").textContent, "Blocked");
        assert.equal(heldStale.get("status").textContent, "Couldn’t load the objective.");
        heldStale.view.invalidate();

        for (const abandon of [f => f.loseScope(), f => f.get("close").click()]) {
          const f = mountCold({page: [null, "body"]});
          await resumeAndPaint(f);
          assert.equal(f.get("objective").textContent, "Verified objective");
          abandon(f);
          f.calls.at(-1).release();
          await tick();
          assert.deepEqual(kinds(f), ["page", "objective", "write", "page"]);
          assert(f.get("objective").hidden);
          assert.equal(f.get("status").textContent, "");
        }

        for (const firstStale of ["page", "objective", null]) {
          const options = firstStale ? {[firstStale]: [null, "stale"]} : {};
          const f = mountCold(options, true, {advance: true});
          await resumeAndPaint(f);
          assert.deepEqual(kinds(f), ["page", "objective", "write", "page",
            ...(firstStale === "objective" ? ["objective", "page"] : firstStale === "page" ? ["page"] : []), "objective"]);
          assert.equal(new URL(f.calls.at(-1).path, "https://example.test").searchParams.get("scope"),
            firstStale ? "refreshed" : "advanced");
          assert.equal(f.get("status").textContent, "Goal resumed.");
          assert.equal(f.get("state").textContent, "Active");
          f.view.invalidate();
        }
        for (const [step, expectedCalls] of [["stale", 7], ["conflict", 5], ["denied", 5]]) {
          const f = mountCold({objective: [null, step, step]}, true, {advance: true});
          await resumeAndPaint(f);
          assert.equal(f.calls.length, expectedCalls);
          assert.notEqual(f.get("status").textContent, "Goal resumed.");
          if (step === "conflict") assert.equal(f.get("objective").textContent, "Couldn’t load the objective.");
          else assert(f.get("objective").hidden);
          f.view.invalidate();
        }
        const sameScope = mountCold({objective: [null, "stale"]}, true, {repeatScope: true});
        await resumeAndPaint(sameScope);
        assert.deepEqual(kinds(sameScope), ["page", "objective", "write", "page", "objective", "page"]);
        assert.equal(sameScope.get("status").textContent, "Resume accepted. Couldn’t verify the goal’s current status.");
        sameScope.view.invalidate();
        for (const [status, label] of [["blocked", "Blocked"], ["budget_limited", "Goal budget reached"]]) {
          const f = mountCold({objective: [null, "stale", "body"]}, true,
            {advance: true, afterStaleStatus: status});
          await resumeAndPaint(f);
          assert.deepEqual(kinds(f), ["page", "objective", "write", "page", "objective", "page", "objective"]);
          assert.deepEqual(f.calls.filter(call => call.kind === "page").map(call => call.status), ["blocked", "active", status]);
          assert.deepEqual([f.calls[4], f.calls[6]].map(call =>
            new URL(call.path, "https://example.test").searchParams.get("scope")), ["advanced", "refreshed"]);
          assert.equal(f.get("state").textContent, label);
          f.calls.at(-1).release();
          await tick();
          assert.equal(f.get("status").textContent, label);
          assert.equal(f.get("objective").textContent, "Verified objective");
          assert.equal(f.calls.length, 7);
          f.view.invalidate();
        }
        const immediatelyBlocked = mountCold({}, true, {status: "blocked"});
        await resumeAndPaint(immediatelyBlocked);
        assert.equal(immediatelyBlocked.get("status").textContent, "Blocked");
        immediatelyBlocked.view.invalidate();
        const replaced = mountCold({}, true, {replaced: true});
        await resumeAndPaint(replaced);
        assert.equal(replaced.get("status").textContent, "Couldn’t confirm that the goal resumed.");
        assert.equal(replaced.get("objective").textContent, "Verified objective");
        assert.equal(new URL(replaced.calls.at(-1).path, "https://example.test").searchParams.get("id"), otherID);
        replaced.view.invalidate();
        const legacyResume = mountCold({}, false, {status: "blocked"});
        await tick();
        legacyResume.get("resume").click();
        await tick();
        assert.equal(legacyResume.calls.filter(call => call.kind === "write").length, 1);
        assert.equal(legacyResume.get("status").textContent, "The goal could not be activated. Check its current status and budget.");
        legacyResume.view.invalidate();
        for (const wordingChanged of [false, true]) {
          const f = mountCold({objective: [null, "stale", "body"]}, true, {wordingChanged});
          await resumeAndPaint(f);
          assert.equal(f.get("objective").textContent, wordingChanged ? "Loading objective…" : "Verified objective");
          assert.equal(f.get("status").textContent, "Goal resumed.");
          f.get("close").click();
          f.calls.at(-1).release();
          await deadline();
          assert.deepEqual(kinds(f), ["page", "objective", "write", "page", "objective", "page", "objective"]);
          assert(f.get("objective").hidden);
        }
      } finally { mock.timers.reset(); }
    }

    // Mutation authority does not imply access to a goal field.
    {
      const {document, root, get} = createGoalControls();
      const changes = [];
      const page = {scope: "write_initial", goals: [], next: null};
      mountGoalView({document, isCurrent: () => true, directory: {
        goalPage: async () => page,
        canWrite: () => true,
        mutateGoalDirectory: async change => {
          changes.push(change);
          page.scope = "write_created";
          page.goals = [directoryRows[0]];
          return {scope: page.scope, id};
        },
      }});
      assert.equal(get("edit-form").hidden, true);
      assert(!root.descendants().some(node => node.textContent === "Show field"));
      get("strip").click();
      await tick();
      assert.equal(get("dialog").open, true);
      assert.equal(get("set").hidden, false);
      assert.equal(get("edit").hidden, true);
      get("set").click();
      get("draft").value = "Goal without field access";
      get("draft").listeners.get("input")();
      assert.equal(get("save").disabled, false);
      get("edit-form").listeners.get("submit")({preventDefault() {}});
      await tick();
      assert.deepEqual(changes, [{scope: "write_initial", action: "create", objective: "Goal without field access"}]);
      assert.equal(get("status").textContent, "Goal saved.");
      assert.equal(get("details").hidden, false);
    }
  }
  for (const displayText of [undefined, "", "Readable <result>", null, 7]) {
    const entry = {kind: "userMessage", summary: "Reported result", text: "Canonical input", displayText,
      details: "Complete original <evidence>", activity: {status: "passed"}};
    const body = createTranscriptActivity(entry), descendants = body.descendants();
    const shown = typeof displayText === "string" ? displayText : entry.text;
    assert.equal(descendants.some(element => element.textContent === "Canonical input"), shown === entry.text);
    if (shown) assert(descendants.some(element => element.textContent === shown));
    assert(descendants.some(element => element.textContent === "Complete original <evidence>"));
    assert(descendants.some(element => element.textContent === "Passed"));
    assert.equal(transcriptEntryCopyText(entry), "Canonical input");
    assert.equal(entry.text, "Canonical input");
    assert.equal(entry.kind, "userMessage");
  }
  assert(createTranscriptActivity({kind: "userMessage", activity: {status: "incomplete"}})
    .descendants().some(element => element.textContent === "Incomplete"));
  const typedSearch = createTranscriptActivity({
    kind: "webSearch", summary: "Web search", details: "fallback raw details",
    activity: {queries: ["literal <search>"], links: [
      {url: "https://example.test/page", title: "<script>literal title</script>"},
      {url: "javascript:alert(1)", title: "blocked"},
      {url: "https://user:secret@example.test/", title: "blocked credentials"},
      {url: "data:text/html,test", title: "blocked data"},
    ]},
  });
  const typedLinks = typedSearch.descendants().filter((element) => element.name === "a");
  assert.equal(typedLinks.length, 1);
  assert.equal(typedLinks[0].attributes.rel, "noopener noreferrer");
  assert.equal(typedLinks[0].textContent, "<script>literal title</script>");
  assert.equal(typedSearch.descendants().filter((element) => element.name === "details").length, 1);
  const typedAgent = createTranscriptActivity({kind: "subAgentActivity", summary: "Agent completed",
    activity: {agentPath: "/root/review", agents: [{threadId: "untrusted-child", status: "completed", message: "Result"}]},
  });
  assert.equal(typedAgent.descendants().filter((element) => element.name === "a").length, 0);
  assert.equal(createTranscriptActivity({kind: "unknown", details: "fallback"}), null);
  assert.equal(createTranscriptActivity({kind: "webSearch", activity: []}), null);
  const futureActivity = createTranscriptActivity({kind: "futureTypedKind", activity: {queries: ["Future query"], agents: [null]}});
  assert.ok(futureActivity.descendants().some((element) => element.textContent === "Future query"));
  const copied = [];
  const clipboard = {async writeText(text) { copied.push(text); }};
  Object.defineProperty(globalThis, "navigator", {value: {clipboard}, configurable: true});
  const streamingEntry = {kind: "agentMessage", text: "First streamed text"};
  const copyButton = createTranscriptCopyButton(streamingEntry);
  assert.equal(copyButton.name, "button");
  assert.equal(copyButton.attributes.type, "button");
  assert.equal(copyButton.attributes["aria-label"], "Copy message");
  assert.equal(copyButton.children[0].name, "svg");
  assert.equal(copyButton.children[0].attributes["aria-hidden"], "true");
  assert.equal(copyButton.children[1].textContent, "");
  const scheduledFeedback = [];
  const savedSetTimeout = globalThis.setTimeout;
  const savedClearTimeout = globalThis.clearTimeout;
  globalThis.setTimeout = (callback, delay) => {
    assert.equal(delay, 2000);
    scheduledFeedback.push(callback);
    return scheduledFeedback.length;
  };
  globalThis.clearTimeout = () => {};
  try {
    await copyButton.listeners.get("click")();
    assert.deepEqual(copied, ["First streamed text"]);
    assert.equal(copyButton.children[1].textContent, "Copied");
    assert.equal(copyButton.children[0].children[0].attributes.d, "m3 8 3 3 7-7");
    assert.equal(copyButton.attributes["data-copy-state"], "copied");
    scheduledFeedback.pop()();
    assert.equal(copyButton.children[1].textContent, "");
    assert.equal(copyButton.attributes["aria-label"], "Copy message");
    streamingEntry.text += " with the latest chunk";
    await copyButton.listeners.get("click")();
    assert.equal(copied[1], "First streamed text with the latest chunk");
    const hash = "a".repeat(40);
    const hashButton = createCopyButton({text: hash, label: "Copy commit hash"});
    await hashButton.listeners.get("click")();
    assert.equal(copied.at(-1), hash);
    assert.equal(hashButton.children[1].attributes.role, "status");
    let address = "https://example.test/first";
    const linkButton = createCopyButton({text: () => address, label: "Copy comparison link"});
    address = "https://example.test/updated#new-L42";
    await linkButton.listeners.get("click")();
    assert.equal(copied.at(-1), address);
    const getterButton = createCopyButton({text: "ignored", getText: () => "getter"});
    await getterButton.listeners.get("click")();
    assert.equal(copied.at(-1), "getter");
    clipboard.writeText = async () => { throw new Error("permission denied"); };
    await copyButton.listeners.get("click")();
    assert.equal(copyButton.children[1].textContent, "Copy failed. Try again.");
    assert.equal(copyButton.attributes["data-copy-state"], "error");
    assert.equal(copyButton.attributes.title, "Copy failed. Try again.");
    assert.equal(copyButton.disabled, false);
    delete globalThis.navigator.clipboard;
    await copyButton.listeners.get("click")();
    assert.equal(copyButton.children[1].textContent, "Copy failed. Try again.");
    scheduledFeedback.pop()();
    assert.equal(copyButton.attributes["data-copy-state"], "idle");
  } finally {
    globalThis.setTimeout = savedSetTimeout;
    globalThis.clearTimeout = savedClearTimeout;
  }
  const mountedCalls = [];
  const mountedClient = {
    async thread() {
      mountedCalls.push("thread");
      return {
        threadId: "thread-1",
        entries: [
          {kind: "userMessage", text: "First", timestamp: "2026-09-10T12:00:00Z"},
          {kind: "agentMessage", text: "Second", timestamp: "2026-09-11T12:00:00Z", timestampApproximate: true},
          {kind: "agentMessage", text: "Unknown time"},
          {kind: "commandExecution", summary: "Activity", timestamp: "2026-09-11T12:01:00Z"},
        ], status: "idle", model: "model-b", reasoningEffort: "xhigh",
        collaborationMode: "plan",
      };
    },
    async models() {
      mountedCalls.push("models");
      return [
        {model: "model-a", supportedReasoningEfforts: [{reasoningEffort: "medium"}]},
        {model: "model-b", supportedReasoningEfforts: [{reasoningEffort: "xhigh"}]},
      ];
    },
    async modes() {
      mountedCalls.push("modes");
      return [{mode: "default"}, {mode: "plan"}];
    },
    eventsPath() { return "/events"; },
  };
  const root = new FakeElement("main");
  const unmount = mountConversation(root, {
    id: "opaque",
    client: mountedClient,
    capabilities: {
      pending: false, queueRead: false, send: false, queue: false,
      interrupt: false, respond: false, eventStream: false,
    },
  });
  await new Promise((resolve) => setImmediate(resolve));
  const findControl = (label) => root.descendants().find((element) => (
    element.attributes["aria-label"] === label
  ));
  assert.equal(findControl("Model").value, "model-b");
  assert.equal(findControl("Reasoning effort").value, "xhigh");
  assert.equal(findControl("Collaboration mode").value, "plan");
  assert.deepEqual(mountedCalls.sort(), ["models", "modes", "thread"]);
  const mountedTimes = root.descendants().filter((element) => element.attributes.class === "codex-entry-time");
  assert.equal(mountedTimes.length, 4);
  assert.equal(mountedTimes[0].name, "time");
  assert.equal(mountedTimes[0].attributes.datetime, "2026-09-10T12:00:00.000Z");
  assert.match(mountedTimes[1].textContent, /^~/);
  assert.equal(mountedTimes[2].name, "span");
  assert.equal(mountedTimes[2].textContent, "Time unavailable");
  const mountedFooters = root.descendants().filter((element) => element.attributes.class === "codex-entry-footer");
  assert.equal(mountedFooters.length, 4);
  mountedFooters.forEach((footer, index) => {
    assert.equal(footer.children[0].attributes.class, "codex-copy-button codex-entry-copy");
    assert.equal(footer.children[1], mountedTimes[index]);
    const item = root.descendants().find((element) => element.children.includes(footer));
    assert.equal(item.children.at(-1), footer);
  });
  assert.equal(root.descendants().filter((element) => element.attributes.class === "codex-conversation-date").length, 2);
  unmount();

  const teamRoot = new FakeElement("main");
  const senderLabel = '<img src=x onerror="bad()">';
  const disposeTeam = mountConversation(teamRoot, {id: "team", client: {
    async thread() { return {threadId: "team-thread", status: "idle", entries: [
      {kind: "userMessage", text: "# original", displayText: "# displayed", html: "<h1>displayed</h1>"},
      {kind: "userMessage", text: "coordination", communication: {kind: "team", from: senderLabel, to: "member"}},
      {kind: "commandExecution", summary: "command"},
      {kind: "error", text: "turn failed", communication: {kind: "team"}},
    ]}; },
  }, capabilities: {pending: false, queueRead: false, send: false, queue: false,
    interrupt: false, settings: false, respond: false, eventStream: false}});
  await new Promise(resolve => setImmediate(resolve));
  const teamFilter = teamRoot.descendants().find(el => el.attributes["aria-label"] === "Transcript filter");
  const transcriptList = teamRoot.descendants().find(el => el.name === "ol");
  const teamEntry = transcriptList.children.find(el => el.attributes.class === "codex-entry codex-entry-team");
  assert.equal(teamEntry.children[0].children[0].textContent, `${senderLabel} → member`);
  assert.equal(teamEntry.children[0].children[0].innerHTML, undefined, "labels must never become HTML");
  assert.equal(transcriptList.children[0].children[1].innerHTML, "<h1>displayed</h1>");
  transcriptList.scrollTop = 45;
  for (const [value, count] of [["messages", 2], ["team", 2], ["activity", 2], ["all", 4]]) {
    teamFilter.value = value; teamFilter.listeners.get("change")();
    assert.equal(transcriptList.children.length, count);
    assert(transcriptList.children.some(el => el.attributes.class === "codex-entry codex-entry-error"));
  }
  assert.equal(transcriptList.scrollTop, 45);
  assert(transcriptList.children.includes(teamEntry), "filter changes preserve message nodes");
  assert.equal(teamRoot.descendants().find(el => el.attributes.class === "codex-history-controls").hidden, true,
    "successful legacy fallback is silent");
  disposeTeam();

  // Response-shaped neutral rows share the existing renderer and filters.
  const diagnosticText = 'aborted: <script>"猫" & diagnostic</script>';
  const neutralRows = [
    {kind: "userMessage", itemId: "user-1", turnId: "user-1", text: "<b>input</b>", html: "&lt;b&gt;input&lt;/b&gt;"},
    {kind: "agentMessage", itemId: "assistant-1", turnId: "user-1", text: "answer", html: "answer"},
    {kind: "toolResult", itemId: "tool-1", turnId: "user-1", text: "tool output"},
    {kind: "agentMessage", itemId: "pi-stream", turnId: "user-1", turnStatus: "inProgress", text: "stream", html: "stream"},
    {kind: "error", itemId: "failed-1", turnId: "user-1", text: diagnosticText,
      html: "aborted: &lt;script&gt;&#34;猫&#34; &amp; diagnostic&lt;/script&gt;"},
  ];
  const neutralRoot = new FakeElement("main");
  const disposeNeutral = mountConversation(neutralRoot, {id: "neutral-projection", client: {
    async thread() { return {threadId: "opaque-native", status: "active", entries: neutralRows}; },
  }, capabilities: {pending: false, queueRead: false, send: false, queue: false,
    interrupt: false, settings: false, respond: false, eventStream: false}});
  await new Promise(resolve => setImmediate(resolve));
  const neutralFilter = neutralRoot.descendants().find(el => el.attributes["aria-label"] === "Transcript filter");
  const neutralList = neutralRoot.descendants().find(el => el.name === "ol");
  for (const [value, count] of [["messages", 4], ["activity", 2], ["all", 5]]) {
    neutralFilter.value = value; neutralFilter.listeners.get("change")();
    assert.equal(neutralList.children.length, count);
  }
  assert.equal(transcriptEntryVisible(neutralRows[2], "activity"), true);
  assert.equal(transcriptEntryCopyText(neutralRows[4]), diagnosticText);
  const diagnosticNode = neutralList.children.find(el => el.attributes.class === "codex-entry codex-entry-error");
  assert.equal(diagnosticNode.children[1].name, "pre");
  assert.equal(diagnosticNode.children[1].textContent, diagnosticText);
  assert.equal(diagnosticNode.children[1].innerHTML, undefined);
  assert.equal(diagnosticNode.descendants().filter(el => el.name === "a" || el.name === "script").length, 0);
  assert.equal(neutralList.children[0].children[1].innerHTML, neutralRows[0].html);
  assert.equal(neutralRows[3].turnStatus, "inProgress");
  disposeNeutral();

  const citationToken = "\ue200cite\ue202fixture\ue201", citationPrefix = "Příliš 🐈 ";
  const citationStart = Buffer.byteLength(citationPrefix);
  const citationEntry = {kind: "agentMessage", turnStatus: "completed", text: citationPrefix + citationToken + " done",
    citations: [{start: citationStart, end: citationStart + Buffer.byteLength(citationToken),
      sources: [{url: "https://example.com/source", title: 'Source "title"', number: 1}]}]};
  const citationOriginal = JSON.stringify(citationEntry);
  const citationRoot = new FakeElement("main");
  const disposeCitations = mountConversation(citationRoot, {id: "citations", client: {
    async thread() { return {threadId: "citation-thread", status: "idle", entries: [
      citationEntry,
      {...citationEntry, html: '<p>Host <a href="https://example.com/source">[1]</a></p>'},
      {...citationEntry, kind: "userMessage", displayText: "decorated user", html: "<p>decorated user</p>"},
      {...citationEntry, kind: "mcpToolCall", summary: "Typed activity", activity: {status: "completed"}, html: "<p>unused</p>"},
    ]}; },
  }, capabilities: {pending: false, queueRead: false, send: false, queue: false,
    interrupt: false, settings: false, respond: false, eventStream: false}});
  await new Promise(resolve => setImmediate(resolve));
  const citationRows = citationRoot.descendants().find(el => el.name === "ol").children;
  const fallback = citationRows[0].children[1];
  assert.equal(fallback.name, "pre");
  assert.equal(fallback.children.find(el => el.name === "a").attributes.href, "https://example.com/source");
  assert.equal(fallback.children.find(el => el.name === "a").attributes.title, 'Source "title"');
  assert.equal(citationRows[1].children[1].innerHTML, '<p>Host <a href="https://example.com/source">[1]</a></p>');
  assert.equal(citationRows[2].children[1].innerHTML, "<p>decorated user</p>");
  assert.equal(citationRows[3].children[1].attributes.class, "codex-typed-activity");
  for (const kind of ["agentMessage", "reasoning", "plan"]) {
    assert.equal(transcriptEntryCopyText({...citationEntry, kind}),
      'Příliš 🐈 [\\[1\\]](<https://example.com/source> "Source \\"title\\"") done');
  }
  assert.equal(transcriptEntryCopyText({...citationEntry, kind: "userMessage"}), citationEntry.text);
  assert.equal(JSON.stringify(citationEntry), citationOriginal, "render and copy preserve raw text and UTF-8 spans");
  disposeCitations();

  // Completed citation rows still resolve after leaving the newest page, even
  // while a filter excludes them. Filtering cannot gate history observations.
  let citationEvents, citationNewestReads = 0, citationRepairs = 0;
  class CitationEvents {
    constructor() { citationEvents = this; }
    addEventListener() {}
    close() {}
  }
  const pendingCitation = {...citationEntry, turnId: "citation-turn", itemId: "pending", citationsPending: true,
    citations: [{...citationEntry.citations[0], sources: [], unavailable: true}]};
  const overlap = {kind: "agentMessage", turnId: "overlap", itemId: "overlap", turnStatus: "completed", text: "overlap"};
  const repairRootCitations = new FakeElement("main");
  const disposeRepairCitations = mountConversation(repairRootCitations, {id: "pending-citations", EventSource: CitationEvents,
    refreshPolicy: {eventDebounceMs: 0, retryInitialMs: 30, historyRepairMs: 0, historyPageMs: 1},
    client: {
      eventsPath: () => "/citation-events",
      async threadPage({cursor} = {}) {
        if (cursor) {
          citationRepairs++;
          return {threadId: "pending-citations", status: "idle", hasOlder: false, olderCursor: null,
            entries: [{...citationEntry, turnId: "citation-turn", itemId: "pending", citationsPending: false}]};
        }
        citationNewestReads++;
        return {threadId: "pending-citations", status: "idle", hasOlder: true, olderCursor: "find-citation",
          entries: citationNewestReads === 1 ? [pendingCitation, overlap] : [overlap,
            {kind: "agentMessage", turnId: "latest", itemId: "latest", text: "newest"}]};
      },
    }, capabilities: {pending: false, queueRead: false, send: false, queue: false,
      interrupt: false, settings: false, respond: false, eventStream: true}});
  await new Promise(resolve => setImmediate(resolve));
  const citationFilter = repairRootCitations.descendants().find(el => el.attributes["aria-label"] === "Transcript filter");
  citationFilter.value = "team"; citationFilter.listeners.get("change")();
  const citationList = repairRootCitations.descendants().find(el => el.name === "ol");
  assert.equal(citationList.children.length, 0);
  citationEvents.onmessage();
  for (let index = 0; index < 100 && !citationRepairs; index++) await new Promise(resolve => setTimeout(resolve, 5));
  assert.equal(citationRepairs, 1);
  assert.equal(citationList.children.length, 0, "repair does not change active filter");
  assert.equal(repairRootCitations.descendants().find(el => el.attributes.class === "codex-history-controls").children[1].textContent, "",
    "background citation repair stays quiet");
  citationFilter.value = "all"; citationFilter.listeners.get("change")();
  const repairedLink = citationList.descendants().find(el => el.name === "a");
  assert.equal(repairedLink.attributes.href, "https://example.com/source");
  assert.equal(citationList.children.length, 3);
  disposeRepairCitations();

  // A failed HTTP response must retain the exact durable attempt, but must not
  // downgrade a message already observed and acknowledged through the transcript.
  for (const observedBeforeFailure of [false, true]) {
    const lossStorage = new MemoryStorage();
    let lossEvents, rejectSend, sent, accepted = false, backendTurns = 0;
    const ids = new Set(), lossCalls = [];
    class LossEvents {
      constructor() { lossEvents = this; }
      addEventListener() {}
      close() {}
    }
    const lossClient = {
      eventsPath: () => "/loss-events",
      async thread() { return {threadId: "loss-thread", status: "idle", entries: accepted ? [{
        kind: "userMessage", text: "retained input", clientUserMessageId: sent,
        clientUserMessageDigest: "b".repeat(64),
      }] : []}; },
      async message(message, id, retry, attachmentIds) {
        lossCalls.push({message, id, retry, attachmentIds}); sent = id;
        if (!ids.has(id)) { ids.add(id); backendTurns++; }
        if (lossCalls.length === 1) return new Promise((_, reject) => { rejectSend = reject; });
        return {turnId: "accepted-turn", clientUserMessageId: id};
      },
      async acknowledgeMessages(entries) { return {acknowledgedClientUserMessageIds: entries.map(entry => entry.clientUserMessageId)}; },
    };
    const lossRoot = new FakeElement("main");
    const disposeLoss = mountConversation(lossRoot, {id: "loss", basePath: "/codex", client: lossClient,
      EventSource: LossEvents, refreshPolicy: {eventDebounceMs: 0}, storage: lossStorage,
      randomUUID: () => "aa0e3d66-f923-4c79-bde5-c25c1edfd02b",
      capabilities: {pending: false, queueRead: false, queue: false, interrupt: false, settings: false, respond: false}});
    await new Promise(resolve => setImmediate(resolve));
    const lossTextarea = lossRoot.descendants().find(el => el.name === "textarea");
    const lossForm = lossRoot.descendants().find(el => el.name === "form");
    const notice = lossRoot.descendants().find(el => el.attributes.class === "codex-submission-status");
    lossTextarea.value = "retained input";
    const sending = lossForm.listeners.get("submit")({preventDefault() {}});
    await new Promise(resolve => setImmediate(resolve));
    if (observedBeforeFailure) {
      accepted = true; lossEvents.onmessage();
      for (let index = 0; index < 50 && lossTextarea.value; index++) await new Promise(resolve => setTimeout(resolve, 5));
      assert.equal(lossTextarea.value, "");
    }
    rejectSend(Object.assign(new Error("Request failed (502)"), {status: 502}));
    await sending;
    if (observedBeforeFailure) assert.equal(notice.hidden, true);
    else {
      assert.equal(lossTextarea.value, "retained input");
      assert.equal(notice.hidden, false); assert.match(notice.textContent, /Delivery could not be confirmed/);
      const retained = createDurableSender({client: lossClient, storage: lossStorage, id: "loss", basePath: "/codex",
        randomUUID: () => { throw Error("must reuse identity"); }});
      assert.equal(retained.pending().id, sent);
      await retained.send("retained input");
      assert.deepEqual(lossCalls.map(call => [call.id, call.retry]), [[sent, false], [sent, true]]);
      const receipt = retained.pending().receipt;
      submissionFailurePresentation({status: 502});
      assert.deepEqual(retained.pending().receipt, receipt);
      assert.equal(await retained.acknowledge([]), false);
      assert(retained.pending(), "unseen receipts stay retained");
    }
    assert.equal(backendTurns, 1);
    disposeLoss();
  }

  // Recovery order is independent of rendering. Exercise the mounted composer
  // and real upload selection, including unrelated confirmations and edits.
  class UploadElement extends FakeElement {
    constructor(name) {
      super(name);
      this.classList = {add() {}, remove() {}};
    }
    append(...nodes) { for (const node of nodes) { node.remove?.(); node.parent = this; this.children.push(node); } }
    prepend(...nodes) { for (const node of [...nodes].reverse()) { node.remove?.(); node.parent = this; this.children.unshift(node); } }
    insertBefore(node, reference) {
      if (node === reference) return;
      node.remove?.(); node.parent = this;
      const index = this.children.indexOf(reference);
      this.children.splice(index < 0 ? this.children.length : index, 0, node);
    }
    replaceChildren(...nodes) { this.children.forEach(node => { node.parent = null; }); this.children = []; this.append(...nodes); }
    remove() { if (this.parent) this.parent.children = this.parent.children.filter(node => node !== this); this.parent = null; }
    removeEventListener(name) { this.listeners.delete(name); }
    matches() { return false; }
    focus() {}
  }
  const recoveryGlobals = {document: globalThis.document, fetch: globalThis.fetch,
    add: globalThis.addEventListener, remove: globalThis.removeEventListener};
  try {
    globalThis.document = {...recoveryGlobals.document,
      createElement: name => new UploadElement(name),
      createElementNS: (_namespace, name) => new UploadElement(name)};
    globalThis.addEventListener = globalThis.removeEventListener = () => {};
    for (const action of ["send", "queue"]) for (const confirmation of ["retry", "observe", "unrelated", "thread", "draft", "attachments"]) {
      const recoveryStorage = new MemoryStorage();
      const files = [
        {id: "ca0e3d66-f923-4c79-bde5-c25c1edfd02b", clientId: "ca0e3d66-f923-4c79-bde5-c25c1edfd02b", name: "first.txt", size: 1, state: "ready"},
        {id: "cb0e3d66-f923-4c79-bde5-c25c1edfd02b", clientId: "cb0e3d66-f923-4c79-bde5-c25c1edfd02b", name: "second.txt", size: 1, state: "ready"},
      ];
      recoveryStorage.setItem("codex-web:uploads:/recovery-uploads", JSON.stringify(files));
      globalThis.fetch = async (_path, options = {}) => ({ok: true, json: async () => options.method === "DELETE" ? {} : {
        limits: {chunkBytes: 4, fileBytes: 100, promptBytes: 100, files: 10}, files,
      }});
      let recoveryEvents, recoveryThread = "original-thread", observedID = "", recoveryReads = 0;
      const recoveryCalls = [];
      class RecoveryEvents {
        constructor() { recoveryEvents = this; }
        addEventListener() {}
        close() {}
      }
      const dispatchRecovery = async (message, id, attachmentIds) => {
        recoveryCalls.push({message, id, attachmentIds});
        if (recoveryCalls.length === 1) throw Object.assign(new Error("Request failed (502)"), {status: 502});
        return action === "send" ? {turnId: "accepted", clientUserMessageId: id} : {id: "queued", clientUserMessageId: id};
      };
      const recoveryClient = {
        eventsPath: () => "/recovery-events",
        async thread() {
          recoveryReads++;
          return {threadId: recoveryThread, status: "active", entries: observedID ? [{kind: "userMessage", text: "original",
            clientUserMessageId: observedID, clientUserMessageDigest: "c".repeat(64)}] : []};
        },
        message: (message, id, _retry, attachmentIds) => dispatchRecovery(message, id, attachmentIds),
        queueMessage: dispatchRecovery,
        async acknowledgeMessages(entries) { return {acknowledgedClientUserMessageIds: entries.map(entry => entry.clientUserMessageId)}; },
      };
      const recoveryRoot = new UploadElement("main");
      const disposeRecovery = mountConversation(recoveryRoot, {id: "recovery", basePath: "/codex", client: recoveryClient,
        EventSource: RecoveryEvents, storage: recoveryStorage, uploadBasePath: "/recovery-uploads",
        randomUUID: () => "cc0e3d66-f923-4c79-bde5-c25c1edfd02b", refreshPolicy: {eventDebounceMs: 0},
        capabilities: {pending: false, queueRead: false, interrupt: false, settings: false, respond: false}});
      await new Promise(resolve => setImmediate(resolve));
      const recoveryTextarea = recoveryRoot.descendants().find(el => el.name === "textarea");
      const recoveryForm = recoveryRoot.descendants().find(el => el.name === "form");
      const recoveryQueue = recoveryRoot.descendants().find(el => el.textContent === "Queue");
      const recoveryNotice = recoveryRoot.descendants().find(el => el.attributes.class === "codex-submission-status");
      const submitRecovery = () => action === "send" ? recoveryForm.listeners.get("submit")({preventDefault() {}}) : recoveryQueue.listeners.get("click")();
      const retainedRecovery = createDurableSender({client: recoveryClient, id: "recovery", basePath: "/codex", storage: recoveryStorage});
      const pendingRecovery = () => action === "send" ? retainedRecovery.pending() : retainedRecovery.pendingQueue();
      const refreshRecovery = async () => {
        const reads = recoveryReads; recoveryEvents.onmessage();
        for (let index = 0; index < 50 && recoveryReads === reads; index++) await new Promise(resolve => setTimeout(resolve, 5));
        assert(recoveryReads > reads);
        await new Promise(resolve => setImmediate(resolve));
      };
      recoveryTextarea.value = "original";
      await submitRecovery();
      assert.equal(recoveryNotice.hidden, false, `${action}/${confirmation}: initial uncertainty`);
      const originalAttempt = pendingRecovery();
      assert.deepEqual(originalAttempt.attachmentIds, files.map(file => file.id));
      if (confirmation === "retry") {
        await submitRecovery();
        assert.equal(recoveryNotice.hidden, true, `${action}: matching acceptance clears notice`);
        assert.deepEqual(recoveryCalls.map(call => call.id), [originalAttempt.id, originalAttempt.id]);
        if (action === "send") assert(pendingRecovery().receipt, "accepted send receipt stays until observation");
        else assert.equal(pendingRecovery(), null);
      } else if (confirmation === "unrelated" || confirmation === "thread") {
        observedID = "unrelated-attempt";
        if (confirmation === "thread") recoveryThread = "other-thread";
        await refreshRecovery();
        if (confirmation === "thread") {
          assert.equal(recoveryNotice.hidden, true, "notice stays scoped to original thread");
          recoveryThread = "original-thread"; observedID = ""; await refreshRecovery();
        }
        assert.equal(recoveryNotice.hidden, false, "unrelated confirmation cannot retire original warning");
        assert.deepEqual(pendingRecovery(), originalAttempt);
        assert.equal(recoveryTextarea.value, "original");
      } else {
        if (confirmation === "draft") recoveryTextarea.value = "new draft";
        if (confirmation === "attachments") {
          await recoveryRoot.descendants().find(el => el.attributes["aria-label"] === "Remove first.txt").listeners.get("click")();
        }
        observedID = originalAttempt.id; await refreshRecovery();
        assert.equal(recoveryNotice.hidden, true, `${action}/${confirmation}: matching observation clears notice`);
        if (confirmation === "draft") assert.equal(recoveryTextarea.value, "new draft");
        if (confirmation === "attachments") {
          assert.equal(recoveryTextarea.value, "original", "changed attachments preserve current draft");
          assert.deepEqual(JSON.parse(recoveryStorage.getItem("codex-web:uploads:/recovery-uploads")).map(file => file.id), [files[1].id]);
        }
        if (action === "queue") assert.deepEqual(pendingRecovery(), originalAttempt, "visual observation never clears durable queue uncertainty");
        else assert.equal(pendingRecovery(), null);
      }
      disposeRecovery();
    }
    // A transient attachment-free attempt must never borrow uploads from a
    // newer draft when the mounted scheduler retries it after reload.
    const retryStorage = new MemoryStorage(), retryCalls = [];
    const newDraftFile = {id: "da0e3d66-f923-4c79-bde5-c25c1edfd02b", clientId: "da0e3d66-f923-4c79-bde5-c25c1edfd02b", name: "new-draft.txt", size: 1, state: "ready"};
    retryStorage.setItem("codex-web:uploads:/draft-uploads", JSON.stringify([newDraftFile]));
    globalThis.fetch = async () => ({ok: true, json: async () => ({
      limits: {chunkBytes: 4, fileBytes: 100, promptBytes: 100, files: 10}, files: [newDraftFile],
    })});
    const retryClient = {
      eventsPath: () => "/draft-events",
      async thread() { return {threadId: "draft-thread", status: "active", entries: []}; },
      async message(message, id, retry, attachmentIds) {
        retryCalls.push({message, id, retry, attachmentIds});
        if (retryCalls.length === 1) throw Object.assign(new Error("not sent"), {code: "message_not_sent", notSent: true, retryable: true});
        return {turnId: "accepted", clientUserMessageId: id};
      },
    };
    const retained = createDurableSender({client: retryClient, id: "draft", basePath: "/codex", storage: retryStorage,
      randomUUID: () => "dc0e3d66-f923-4c79-bde5-c25c1edfd02b"});
    await assert.rejects(retained.send("original without attachments"));
    const retryRoot = new UploadElement("main");
    const disposeDraftRetry = mountConversation(retryRoot, {id: "draft", basePath: "/codex", client: retryClient,
      EventSource: class {addEventListener() {} close() {}}, storage: retryStorage, uploadBasePath: "/draft-uploads",
      capabilities: {pending: false, queueRead: false, queue: false, interrupt: false, settings: false, respond: false}});
    try {
      await new Promise(resolve => setImmediate(resolve));
      const draft = retryRoot.descendants().find(el => el.name === "textarea");
      draft.value = "new draft with an upload";
      for (let i = 0; i < 100 && retryCalls.length < 2; i++) await new Promise(resolve => setTimeout(resolve, 10));
      assert.equal(retryCalls.length, 2, "mounted retry must reach the client");
      assert.equal(retryCalls[1].id, retryCalls[0].id);
      assert.equal(retryCalls[1].message, retryCalls[0].message);
      assert.equal(retryCalls[1].retry, true);
      assert.deepEqual(retryCalls[1].attachmentIds, []);
      assert.equal(draft.value, "new draft with an upload");
      assert.deepEqual(JSON.parse(retryStorage.getItem("codex-web:uploads:/draft-uploads")).map(file => file.id), [newDraftFile.id]);
    } finally { disposeDraftRetry(); }
  } finally {
    globalThis.document = recoveryGlobals.document;
    globalThis.fetch = recoveryGlobals.fetch;
    globalThis.addEventListener = recoveryGlobals.add;
    globalThis.removeEventListener = recoveryGlobals.remove;
  }

  // A late catalog must initialize an already-open editor, and stale reads
  // must not overwrite a settings acknowledgement.
  let releaseCatalog, releaseSnapshot, releaseSave, settingsWrites = 0, snapshots = 0;
  const settingsRoot = new FakeElement("main");
  const settingsClient = {
    eventsPath() {return "/settings-events";},
    async thread() {
      snapshots++;
      const pair = {threadId: "thread-settings", status: "idle", entries: [], model: "model-a", reasoningEffort: "medium"};
      if (snapshots > 1) return new Promise(resolve => {releaseSnapshot = () => resolve(pair);});
      return pair;
    },
    models() { return new Promise(resolve => {releaseCatalog = () => resolve([
      {model: "model-a", supportedReasoningEfforts: [{reasoningEffort: "medium"}]},
      {model: "model-b", supportedReasoningEfforts: [{reasoningEffort: "xhigh"}]},
    ]);}); },
    async modes() { return [{mode: "default"}]; },
    settings(model, reasoningEffort) {
      settingsWrites++;
      return new Promise(resolve => {releaseSave = () => resolve({model, reasoningEffort});});
    },
  };
  let settingsEvents;
  class SettingsEvents {
    constructor() { settingsEvents = this; }
    addEventListener() {}
    close() {}
  }
  const disposeSettings = mountConversation(settingsRoot, {EventSource: SettingsEvents, refreshPolicy: {eventDebounceMs: 0}, id: "settings", client: settingsClient,
    capabilities: {pending: false, queueRead: false, send: false, queue: false,
      interrupt: false, respond: false, eventStream: true}});
  await new Promise(resolve => setImmediate(resolve));
  const settingsControl = label => settingsRoot.descendants().find(el => el.attributes["aria-label"] === label);
  const editor = settingsControl("Codex settings");
  const edit = settingsRoot.descendants().find(el => el.textContent === "Edit");
  const settingsForm = editor.children[0];
  edit.listeners.get("click")();
  releaseCatalog(); await new Promise(resolve => setImmediate(resolve));
  assert.equal(settingsControl("Model").value, "model-a");
  assert.equal(settingsControl("Reasoning effort").value, "medium");
  settingsControl("Model").value = "model-b"; settingsControl("Model").listeners.get("change")();
  settingsControl("Reasoning effort").value = "xhigh";
  editor.close(); edit.listeners.get("click")();
  assert.equal(settingsControl("Model").value, "model-a"); assert.equal(settingsWrites, 0);
  settingsControl("Model").value = "model-b"; settingsControl("Model").listeners.get("change")();
  settingsControl("Reasoning effort").value = "xhigh";
  settingsEvents.onmessage(); await new Promise(resolve => setTimeout(resolve, 5));
  const saving = settingsForm.listeners.get("submit")({preventDefault() {}});
  let escapeCanceled = false;
  editor.listeners.get("cancel")({preventDefault() {escapeCanceled = true;}});
  assert.equal(escapeCanceled, true);
  releaseSave(); await new Promise(resolve => setImmediate(resolve));
  releaseSnapshot(); await saving;
  const settingsSummary = settingsRoot.descendants().find(el => el.textContent === "model-b · xhigh");
  assert(settingsSummary, "a stale snapshot must retain the acknowledged model pair");
  assert.equal(editor.open, false); assert.equal(settingsWrites, 1);
  disposeSettings();

  let releaseQueue, releasePending;
  const pageCalls = [];
  const pagedClient = {
    async thread() { throw new Error("unexpected legacy read"); },
    async threadPage({cursor} = {}) {
      pageCalls.push(cursor || "newest");
      return {threadId: "paged-thread", status: "idle", hasOlder: !cursor,
        olderCursor: cursor ? null : "older-1", entries: cursor ? [
          {turnId: "turn-1", itemId: "item-1", kind: "agentMessage", text: "Older"},
        ] : [
          {turnId: "turn-1", itemId: "item-2", kind: "agentMessage", text: "Recent"},
        ]};
    },
    pending: () => new Promise(resolve => { releasePending = resolve; }),
    queue: () => new Promise(resolve => { releaseQueue = resolve; }),
  };
  const pagedRoot = new FakeElement("main");
  const unmountPaged = mountConversation(pagedRoot, {
    id: "paged", client: pagedClient,
    capabilities: {send: false, queue: false, interrupt: false, settings: false,
      respond: false, eventStream: false},
  });
  await new Promise(resolve => setImmediate(resolve));
  const pagedEntries = () => pagedRoot.descendants().filter(element =>
    element.attributes.class?.startsWith("codex-entry "));
  assert.equal(pagedEntries().length, 1, "pending and queue reads cannot block the recent page");
  const recentNode = pagedEntries()[0];
  const olderButton = pagedRoot.descendants().find(element => element.textContent === "Load older");
  assert.equal(olderButton.hidden, false);
  olderButton.listeners.get("click")();
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(pageCalls, ["newest", "older-1"]);
  assert.equal(pagedEntries().length, 2);
  assert.equal(pagedEntries()[1], recentNode, "unchanged entries keep their DOM nodes");
  releasePending([]); releaseQueue([]);
  await new Promise(resolve => setImmediate(resolve));
  unmountPaged();

  // Retired control reads may settle after resume and after its replacement.
  const originalLaneDocument = globalThis.document;
  for (const outcome of ["resolve", "reject"]) {
    globalThis.document = Object.assign(new EventTarget(), originalLaneDocument, {hidden:false});
    const laneRoot = new FakeElement("main"), pendingCalls = [], queueCalls = [];
    const deferred = calls => ({signal} = {}) => new Promise((resolve, reject) => calls.push({resolve, reject, signal}));
    const disposeLane = mountConversation(laneRoot, {id:"lanes", client:{
      thread: async () => ({threadId:"lanes-thread",status:"idle",entries:[]}),
      pending:deferred(pendingCalls), queue:deferred(queueCalls),
    }, capabilities:{send:false,queue:false,interrupt:false,settings:false,respond:false,eventStream:false},
    refreshPolicy:{warningMs:0, eventDebounceMs:0}});
    await new Promise(resolve => setImmediate(resolve));
    globalThis.document.hidden = true; globalThis.document.dispatchEvent(new Event("visibilitychange"));
    assert(pendingCalls[0].signal.aborted && queueCalls[0].signal.aborted);
    globalThis.document.hidden = false; globalThis.document.dispatchEvent(new Event("visibilitychange"));
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(pendingCalls.length,2); assert.equal(queueCalls.length,2);
    const freshPending = {id:"fresh",params:{message:"fresh request"}};
    pendingCalls[1].resolve([freshPending]); queueCalls[1].resolve([{id:"fresh",text:"fresh queue"}]);
    await new Promise(resolve => setImmediate(resolve));
    // Reconnection may invalidate a read begun before its current snapshot.
    // Complete that one coalesced successor, never the retired pre-hide read.
    for (let index=2; index<pendingCalls.length; index++) pendingCalls[index].resolve([freshPending]);
    for (let index=2; index<queueCalls.length; index++) queueCalls[index].resolve([{id:"fresh",text:"fresh queue"}]);
    await new Promise(resolve => setImmediate(resolve));
    if (outcome === "resolve") {
      pendingCalls[0].resolve([{id:"old",params:{message:"old request"}}]); queueCalls[0].resolve([{id:"old",text:"old queue"}]);
    } else {
      pendingCalls[0].reject(Error("retired failure")); queueCalls[0].reject(Error("retired failure"));
    }
    await new Promise(resolve => setImmediate(resolve));
    const texts = laneRoot.descendants().map(element => element.textContent).join(" ");
    assert.match(texts,/fresh request/); assert.match(texts,/fresh queue/);
    assert.doesNotMatch(texts,/old request|old queue|could not be refreshed|retired failure/);
    disposeLane();
  }
  globalThis.document = originalLaneDocument;

  // Typed invalidations bypass the success floor; output alone does not.
  let controlEvents, controlPending = 0, controlSnapshots = 0, holdControl = false;
  const controlReads = [];
  class ControlEvents {
    listeners = new Map();
    constructor() {controlEvents = this;}
    addEventListener(name, callback) {this.listeners.set(name,callback);}
    close() {}
  }
  const controlRoot = new FakeElement("main");
  const disposeControl = mountConversation(controlRoot,{id:"control-hints",client:{
    eventsPath:()=>"/control-events",
    thread:async()=>{controlSnapshots++;return {threadId:"control-thread",status:"idle",entries:[]};},
    pending:async()=>{controlPending++;return holdControl ? new Promise(resolve=>controlReads.push(resolve)) : [];},
  },EventSource:ControlEvents,capabilities:{send:false,queueRead:false,queue:false,interrupt:false,settings:false,respond:false},
  refreshPolicy:{eventDebounceMs:0}});
  controlEvents.onopen(); controlEvents.listeners.get("ready")({data:'{"heartbeatIntervalMs":20000,"pendingInvalidation":true}'});
  await new Promise(resolve=>setTimeout(resolve,5));
  const beforeOutput = controlPending, wallNow = Date.now;
  try {
    for(let index=0;index<200;index++) {
      Date.now = () => wallNow() + index * 500;
      controlEvents.onmessage(); await new Promise(resolve=>setTimeout(resolve,1));
    }
  } finally { Date.now = wallNow; }
  assert(controlSnapshots>1);
  assert.equal(controlPending,beforeOutput+6,"two hundred output hints over 100 seconds respect the 15-second success floor");
  controlEvents.listeners.get("pending")(); await new Promise(resolve=>setImmediate(resolve));
  assert.equal(controlPending,beforeOutput+7,"real control invalidation must bypass the floor");
  holdControl = true;
  controlEvents.listeners.get("pending")(); await new Promise(resolve=>setImmediate(resolve));
  for(let index=0;index<3;index++) controlEvents.listeners.get("pending")();
  assert.equal(controlReads.length,1,"invalidation cannot overlap a current control read");
  controlReads[0]([{id:"obsolete",params:{text:"obsolete control"}}]);
  await new Promise(resolve=>setImmediate(resolve));
  assert.equal(controlReads.length,2,"invalidations coalesce into one successor");
  controlReads[1]([{id:"current",params:{text:"current control"}}]);
  await new Promise(resolve=>setImmediate(resolve));
  const controlText = controlRoot.descendants().map(element=>element.textContent).join(" ");
  assert.match(controlText,/current control/); assert.doesNotMatch(controlText,/obsolete control/);
  disposeControl();

  // A forced failure retires successful freshness; the actual retry timer
  // must read again after two seconds, then restore the success floor.
  const pendingClockDocument = globalThis.document, pendingClockNow = Date.now;
  const pendingClockLater = globalThis.setTimeout, pendingClockClear = globalThis.clearTimeout;
  let pendingAt = 100_000, pendingTimerID = 0, retryEvents, failPending = false, pendingAttempts = 0;
  const pendingTimers = new Map(), retryRoot = new FakeElement("main");
  const settlePending = () => new Promise(resolve => setImmediate(resolve));
  const advancePending = async ms => {
    const end = pendingAt + ms;
    for (;;) {
      const next = [...pendingTimers].sort((a,b) => a[1].at - b[1].at)[0];
      if (!next || next[1].at > end) break;
      pendingAt = Math.max(pendingAt, next[1].at);
      pendingTimers.delete(next[0]); next[1].callback(); await settlePending();
    }
    pendingAt = end; await settlePending();
  };
  let disposeRetry;
  try {
    globalThis.document = Object.assign(new EventTarget(), pendingClockDocument, {hidden:false});
    Date.now = () => pendingAt;
    globalThis.setTimeout = (callback, ms) => {
      const id = ++pendingTimerID; pendingTimers.set(id, {callback, at: pendingAt + ms}); return id;
    };
    globalThis.clearTimeout = id => pendingTimers.delete(id);
    class RetryEvents {
      listeners = new Map();
      constructor() { retryEvents = this; }
      addEventListener(name, callback) { this.listeners.set(name, callback); }
      close() {}
    }
    disposeRetry = mountConversation(retryRoot, {id:"pending-retry", client:{
      eventsPath:()=>"/pending-retry-events",
      thread:async()=>({threadId:"pending-retry-thread",status:"idle",entries:[]}),
      pending:async()=>{
        pendingAttempts++;
        if (failPending) { failPending = false; throw Object.assign(Error("unavailable"), {status:503}); }
        return [{id:"retained-pending",params:{message:"retained prompt"}}];
      },
    }, EventSource:RetryEvents,
    capabilities:{send:false,queueRead:false,queue:false,interrupt:false,settings:false,respond:false},
    refreshPolicy:{eventDebounceMs:0}});
    retryEvents.onopen();
    retryEvents.listeners.get("ready")({data:'{"heartbeatIntervalMs":20000,"pendingInvalidation":true}'});
    await advancePending(0);
    const successfulReads = pendingAttempts;
    assert(successfulReads > 0);
    await advancePending(100);
    failPending = true; retryEvents.listeners.get("pending")(); await settlePending();
    assert.equal(pendingAttempts, successfulReads + 1);
    assert.match(retryRoot.descendants().map(el=>el.textContent).join(" "), /retained prompt/);
    await advancePending(1999);
    assert.equal(pendingAttempts, successfulReads + 1, "failure backoff cannot dispatch early");
    await advancePending(1);
    assert.equal(pendingAttempts, successfulReads + 2, "the real two-second retry must bypass old successful freshness");
    assert.equal(pendingAt, 102_100);
    retryEvents.onmessage(); await advancePending(0);
    await advancePending(14_999);
    assert.equal(pendingAttempts, successfulReads + 2, "retry success restores the full success freshness floor");
    await advancePending(1);
    assert.equal(pendingAttempts, successfulReads + 3, "the due timer reads when successful freshness expires");
  } finally {
    disposeRetry?.();
    globalThis.document = pendingClockDocument; Date.now = pendingClockNow;
    globalThis.setTimeout = pendingClockLater; globalThis.clearTimeout = pendingClockClear;
  }

  // The pending JSON editor uses the same action for Enter and button clicks.
  const keyboardRoot = new FakeElement("main"), keyboardResponses = [];
  let releaseKeyboard;
  const disposeKeyboard = mountConversation(keyboardRoot,{id:"answer-keys",client:{
    thread:async()=>({threadId:"answer-thread",status:"active",entries:[]}),
    pending:async()=>[{id:"request",kind:"userInput",token:"exact-offer",questions:[{id:"required"},{id:"optional"}]}],
    respond:(id,value)=>{keyboardResponses.push({id,value});return new Promise(resolve=>{releaseKeyboard=resolve;});},
  },capabilities:{send:false,queueRead:false,queue:false,interrupt:false,settings:false,respond:true,eventStream:false}});
  await new Promise(resolve=>setImmediate(resolve));
  const answerJSON=keyboardRoot.descendants().find(node=>node.attributes["aria-label"]==="Answers as JSON");
  const answerButton=keyboardRoot.descendants().find(node=>node.textContent==="Submit answers");
  const answerKey=extra=>{let prevented=false;answerJSON.listeners.get("keydown")({key:"Enter",...extra,preventDefault(){prevented=true;}});return prevented;};
  answerJSON.value="invalid json";assert.equal(answerKey(),true);assert.equal(keyboardResponses.length,0,"JSON validation still owns submission");
  const completeAnswers={required:{answers:["Answer"]},optional:{answers:[]}};answerJSON.value=JSON.stringify(completeAnswers);
  assert.equal(answerKey({shiftKey:true}),false);assert.equal(answerKey({repeat:true}),true);assert.equal(keyboardResponses.length,0);
  answerKey();assert.deepEqual(keyboardResponses,[{id:"request",value:{token:"exact-offer",answers:completeAnswers}}]);
  answerKey({repeat:true});assert.equal(keyboardResponses.length,1);releaseKeyboard();await new Promise(resolve=>setImmediate(resolve));
  answerButton.click();assert.equal(keyboardResponses.length,2,"button path is unchanged");releaseKeyboard();await new Promise(resolve=>setImmediate(resolve));disposeKeyboard();

  const timeoutRoot = new FakeElement("main");
  const disposeTimeout = mountConversation(timeoutRoot,{id:"timeouts",client:{
    thread:async()=>({threadId:"timeout-thread",status:"idle",entries:[]}),
    pending:()=>new Promise(()=>{}),queue:()=>new Promise(()=>{}),
  },capabilities:{send:false,queue:false,interrupt:false,settings:false,respond:false,eventStream:false},
  refreshPolicy:{pendingDeadlineMs:5,queueDeadlineMs:5,warningMs:0,retryInitialMs:1000,eventDebounceMs:0}});
  await new Promise(resolve=>setTimeout(resolve,40));
  const timeoutText = timeoutRoot.descendants().map(element=>element.textContent).join(" ");
  assert.match(timeoutText,/Requests could not be refreshed/); assert.match(timeoutText,/Queued messages could not be refreshed/);
  disposeTimeout();

  // A failed automatic repair must restart after hiding during its backoff.
  const plainDocument = globalThis.document;
  globalThis.document = Object.assign(new EventTarget(), plainDocument, {hidden:false});
  let repairEvents, newestReads = 0, repairReads = 0;
  class RepairEvents {
    constructor() {repairEvents = this;}
    addEventListener() {}
    close() {}
  }
  const repairEntry = index => ({turnId:"repair-turn", itemId:`item-${index}`, kind:"agentMessage", text:`Entry ${index}`});
  const repairClient = {
    eventsPath:() => "/repair-events",
    async threadPage({cursor} = {}) {
      if (cursor) {
        repairReads++;
        if (repairReads === 1) throw Error("Temporary history failure");
        return {threadId:"repair-thread", status:"idle", entries:[repairEntry(1), repairEntry(2)], hasOlder:false};
      }
      newestReads++;
      return {threadId:"repair-thread", status:"idle", entries:[repairEntry(newestReads === 1 ? 1 : 3)],
        hasOlder:true, olderCursor:"repair-cursor"};
    },
  };
  const repairRoot = new FakeElement("main");
  const disposeRepair = mountConversation(repairRoot, {id:"repair", client:repairClient, EventSource:RepairEvents,
    refreshPolicy:{eventDebounceMs:0, historyPageMs:1, retryInitialMs:40, retryMaxMs:80},
    capabilities:{pending:false, queueRead:false, settings:false, send:false, queue:false, interrupt:false, respond:false, eventStream:true}});
  const until = async check => {
    for (let count=0; count<100 && !check(); count++) await new Promise(resolve => setTimeout(resolve,5));
    assert(check());
  };
  await until(() => newestReads === 1);
  repairEvents.onmessage(); await until(() => repairReads === 1);
  globalThis.document.hidden = true; globalThis.document.dispatchEvent(new Event("visibilitychange"));
  await new Promise(resolve => setTimeout(resolve,100)); assert.equal(repairReads,1);
  globalThis.document.hidden = false; globalThis.document.dispatchEvent(new Event("visibilitychange"));
  await until(() => repairReads === 2);
  assert.equal(repairRoot.descendants().filter(el => el.attributes.class?.startsWith("codex-entry ")).length,3);
  disposeRepair(); globalThis.document = plainDocument;

  // A retired history transport may settle after a resumed repair has started.
  // Neither settlement may replace rows, invalidate cursors or clear that repair.
  for (const oldFailure of [false, true]) {
    globalThis.document = Object.assign(new EventTarget(), plainDocument, {hidden:false});
    let historyEvents, newestHistoryReads = 0;
    const heldHistory = [];
    class HistoryEvents {
      constructor() {historyEvents = this;}
      addEventListener() {}
      close() {}
    }
    const historyRoot = new FakeElement("main");
    const disposeHistory = mountConversation(historyRoot, {id:`late-history-${oldFailure}`, EventSource:HistoryEvents,
      client:{eventsPath:()=>"/history-events", threadPage:({cursor, signal} = {}) => {
        if (cursor) return new Promise((resolve,reject) => heldHistory.push({cursor,signal,resolve,reject}));
        newestHistoryReads++;
        return Promise.resolve({threadId:"repair-thread",status:"idle",entries:[repairEntry(newestHistoryReads === 1 ? 1 : 3)],
          hasOlder:true,olderCursor:"repair-cursor"});
      }},refreshPolicy:{eventDebounceMs:0,historyPageMs:1,retryInitialMs:40,warningMs:0},
      storage:new MemoryStorage(),conversationPath:`/history/${oldFailure}`,
      capabilities:{pending:false,queueRead:false,settings:false,send:true,queue:false,interrupt:false,respond:false,eventStream:true}});
    await until(()=>newestHistoryReads === 1);
    const historyDraft = historyRoot.descendants().find(el=>el.name === "textarea");
    historyDraft.value = "Retained draft";
    historyEvents.onmessage(); await until(()=>heldHistory.length === 1);
    const historyList = historyRoot.descendants().find(el=>el.name === "ol");
    const retainedRows = [...historyList.children];
    globalThis.document.hidden = true; globalThis.document.dispatchEvent(new Event("visibilitychange"));
    assert.equal(heldHistory[0].signal.aborted,true);
    globalThis.document.hidden = false; globalThis.document.dispatchEvent(new Event("visibilitychange"));
    await until(()=>heldHistory.length === 2);
    if (oldFailure) heldHistory[0].reject(Object.assign(Error("Old cursor expired"),{code:"transcript_cursor_expired"}));
    else heldHistory[0].resolve({threadId:"repair-thread",status:"idle",entries:[repairEntry(99)],hasOlder:false});
    await new Promise(resolve=>setImmediate(resolve));
    assert.deepEqual(historyList.children,retainedRows,"retired history cannot replace retained row nodes");
    assert.equal(historyDraft.value,"Retained draft");
    assert.equal(historyRoot.descendants().find(el=>el.attributes.class === "codex-history-controls").children[1].textContent,"");
    assert.equal(heldHistory.length,2,"old completion cannot schedule another repair or clear its successor");
    assert.equal(heldHistory[1].signal.aborted,false);
    assert.equal(heldHistory[1].cursor,"repair-cursor","resume preserves paging authority");
    heldHistory[1].resolve({threadId:"repair-thread",status:"idle",entries:[repairEntry(1),repairEntry(2)],hasOlder:false});
    await until(()=>historyList.children.length === 3);
    assert.doesNotMatch(historyList.descendants().map(el=>el.textContent).join(" "),/Entry 99/);
    assert.equal(historyDraft.value,"Retained draft");
    disposeHistory(); globalThis.document = plainDocument;
  }

  const promptRoot = new FakeElement("main");
  const promptActions = [];
  const promptClient = {
    async respond(id, payload) { promptActions.push({id, ...payload}); },
    async snooze(id, token) { promptActions.push({id, token, snooze: true}); },
    async thread() { return {threadId: "thread-1", entries: [], status: "idle"}; },
    async pending() {
      return [
        {id: "untimed", token: "offer-untimed", kind: "userInput", item: {}},
        {id: "timed", token: "offer-timed", kind: "userInput", item: {}, autoResolutionAtMs: Date.now() + 1000},
        {id: "approval", token: "offer-approval", kind: "command", item: {}, availableDecisions: ["accept"]},
      ];
    },
  };
  const unmountPrompts = mountConversation(promptRoot, {
    id: "opaque", client: promptClient,
    capabilities: {
      pending: true, queueRead: false, send: false, queue: false,
      interrupt: false, settings: false, respond: true, eventStream: false,
    },
  });
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(promptRoot.descendants().filter((element) => element.textContent === "Snooze").length, 1);
  const findPromptControl = text => promptRoot.descendants().find(element => element.textContent === text);
  promptRoot.descendants().find(element => element.name === "textarea").value = '{"choice":{"answers":["First"]}}';
  findPromptControl("Submit answers").listeners.get("click")();
  findPromptControl("Snooze").listeners.get("click")();
  findPromptControl("accept").listeners.get("click")();
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(promptActions, [
    {id: "untimed", token: "offer-untimed", answers: {choice: {answers: ["First"]}}},
    {id: "timed", token: "offer-timed", snooze: true},
    {id: "approval", token: "offer-approval", decision: "accept"},
  ]);
  unmountPrompts();

  const mountedCoupledStorage = new MemoryStorage();
  const mountedCoupledClient = createConversationClient({
    id: "opaque", conversationPath: "/api/mounted/opaque", fetch: async (path) => ({
      ok: !path.endsWith("/thread/page"),
      status: path.endsWith("/thread/page") ? 501 : 200,
      json: async () => path.endsWith("/thread/page") ? {code: "transcript_paging_unavailable"} :
        path.endsWith("/thread") ? {threadId: "thread-1", entries: [], status: "idle"} : {},
    }),
  });
  await createDurableSender({
    client: mountedCoupledClient,
    storage: mountedCoupledStorage,
    randomUUID: () => "8b0e3d66-f923-4c79-bde5-c25c1edfd02b",
  }).send("mounted pending");
  const mountedCoupledRoot = new FakeElement("main");
  const unmountCoupled = mountConversation(mountedCoupledRoot, {
    id: "opaque", client: mountedCoupledClient, storage: mountedCoupledStorage,
    capabilities: {
      pending: false, queueRead: false, queue: false, interrupt: false,
      settings: false, respond: false, eventStream: false,
    },
  });
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(mountedCoupledRoot.descendants().find((element) => (
    element.name === "textarea"
  )).value, "mounted pending");
  unmountCoupled();

  // Sending during an older refresh requires the dirty follow-up to clear
  // acknowledged text, while edits made during acknowledgement must survive.
  for (const editDuringAcknowledgement of [false, true]) {
    let firstRead, acknowledgeEntered, releaseAcknowledgement;
    const acknowledgementStarted = new Promise(resolve => { acknowledgeEntered = resolve; });
    let sentID, readCount = 0;
    const raceClient = {
      thread() {
        if (++readCount === 1) return new Promise(resolve => { firstRead = resolve; });
        return Promise.resolve({threadId: "thread-1", status: "idle", entries: [{kind: "userMessage", text: "race message",
          clientUserMessageId: sentID, clientUserMessageDigest: "a".repeat(64)}]});
      },
      async message(message, id) { sentID = id; return {clientUserMessageId: id}; },
      async acknowledgeMessages() {
        acknowledgeEntered();
        await new Promise(resolve => { releaseAcknowledgement = resolve; });
        return {acknowledgedClientUserMessageIds: [sentID]};
      },
    };
    const raceRoot = new FakeElement("main");
    const dispose = mountConversation(raceRoot, {
      id: "race", basePath: "/codex", client: raceClient, storage: new MemoryStorage(),
      randomUUID: () => "8b0e3d66-f923-4c79-bde5-c25c1edfd02b",
      capabilities: {pending: false, queueRead: false, queue: false,
        interrupt: false, settings: false, respond: false, eventStream: false},
    });
    await new Promise(resolve => setImmediate(resolve));
    const textarea = raceRoot.descendants().find(element => element.name === "textarea");
    const form = raceRoot.descendants().find(element => element.attributes.class === "codex-conversation-form");
    textarea.value = "race message";
    const submitted = form.listeners.get("submit")({preventDefault() {}});
    await new Promise(resolve => setImmediate(resolve));
    firstRead({threadId: "thread-1", status: "idle", entries: []});
    await submitted;
    assert.equal(textarea.value, "race message");
    await acknowledgementStarted;
    if (editDuringAcknowledgement) textarea.value = "race message ";
    releaseAcknowledgement();
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(textarea.value, editDuringAcknowledgement ? "race message " : "");
    dispose();
  }

  // Exercise the actual shared mount: durable statuses are not legacy receipts,
  // unsupported modes do not fall back, and edits during admission survive.
  for (const [deliveryState, action, modes] of [["sent","send",["steer","followUp"]], ["queued","error",["steer","followUp"]], ["queued","destroy",["steer","followUp"]], ["queued","send",["steer","followUp"]], ["not_sent","send",["steer","followUp"]], ["unknown","send",["steer","followUp"]], ["queued","followUp",["steer","followUp"]], ["queued","refuse",["followUp"]], ["queued","legacy",["steer","followUp"]], ["queued","changed",["steer","followUp"]], ["queued","mode",["steer","followUp"]], ["queued","scope",["steer","followUp"]], ["queued","poll",["steer","followUp"]]]) {
    const storage = new MemoryStorage(), root = new FakeElement("main");
    const requests = [], selection = "a".repeat(64);
    let release, entered;
    const legacyCalls=[]; let metadataReads = 0, admitted = null;
    const started = new Promise(resolve => { entered = resolve; });
    const client = {...mountedClient, async thread() { return {threadId:"durable",status:"idle",model:"model-b",reasoningEffort:"xhigh",...(action === "mode" ? {collaborationMode:"plan"} : {}),entries:[]}; },
      async deliveries() { metadataReads++; return {version:1,scope: action === "scope" && metadataReads > 1 ? "other-scope" : "durable-scope",canEnqueue:true,selection: ["changed","poll"].includes(action) && metadataReads > 1 ? "b".repeat(64) : selection,deliveryModes:modes,settings:{model:"model-b",reasoningEffort:"xhigh",...(action === "mode" ? {collaborationMode:metadataReads > 1 ? "default" : "plan"} : {})},entries:action === "poll" ? [{version:1,scope:"durable-scope",selection,clientUserMessageId:"33333333-3333-4333-8333-333333333333",state:"unknown",message:"older",delivery:"steer",sequence:1,createdAtMs:1,updatedAtMs:1}] : admitted ? [admitted] : []}; },
      async message(message,id,retry) {legacyCalls.push({message,id,retry});return {clientUserMessageId:id,turnId:"legacy-turn",steered:false};},
      async acknowledgeMessages() {return {acknowledgedClientUserMessageIds:[]};},
      async admitDelivery(input) { requests.push(input); entered(); await new Promise(resolve => { release = resolve; });
        return admitted = {...input,scope:"durable-scope",sequence:1,state:deliveryState,createdAtMs:1,updatedAtMs:1,...(deliveryState==="sent"?{receipt:{turnId:"synthetic-turn",clientUserMessageId:input.clientUserMessageId}}:{})}; },
    };
    if (action === "legacy") {
      const {createDurableSender} = await import("../conversation/assets/conversation.js");
      const oldClient = {...client,message:async()=>{throw new Error("lost legacy reply");}};
      const oldSender=createDurableSender({id:"durable",basePath:"/codex",client:oldClient,storage,randomUUID:()=>"22222222-2222-4222-8222-222222222222"});
      await assert.rejects(oldSender.send("saved input"),/lost legacy reply/);
    }
    const dispose = mountConversation(root,{id:"durable",basePath:"/codex",client,storage,EventSource:null,
      randomUUID:()=>"11111111-1111-4111-8111-111111111111",
      capabilities:{pending:false,queueRead:false,send:true,queue:true,settings:false,interrupt:false,respond:false,eventStream:false,durableDelivery:true}});
    await new Promise(resolve=>setImmediate(resolve));
    const textarea = root.descendants().find(node=>node.attributes["aria-label"]==="Message");
    const form = root.descendants().find(node=>node.attributes.class==="codex-conversation-form");
    textarea.value="saved input";
    if (action === "poll") { await root.descendants().find(node=>node.name==="button" && node.textContent==="Check delivery").listeners.get("click")(); await new Promise(resolve=>setImmediate(resolve)); }
    const submitted = action === "followUp" ? root.descendants().find(node=>node.name==="button" && node.textContent==="Queue").listeners.get("click")() : form.listeners.get("submit")({preventDefault(){}});
    if (action === "legacy" || action === "refuse" || ["changed","mode","scope","poll"].includes(action)) {
      await submitted;
      assert.equal(requests.length,0);
      if (action === "legacy") { assert.equal(legacyCalls.length,1); assert.equal(legacyCalls[0].retry,true); assert.equal(legacyCalls[0].id,"22222222-2222-4222-8222-222222222222"); }
      else if (action === "refuse") assert.equal(root.descendants().some(node=>node.textContent.includes("selected delivery mode is unavailable")),true);
      else { assert.equal(textarea.value,"saved input"); assert.equal(root.descendants().some(node=>node.textContent.includes("Refresh the selected settings")),true); }
      dispose(); continue;
    }
    await started;
    const noticeDuringSend=root.descendants().find(node=>node.attributes.class==="codex-submission-status");
    if(action==="error"){noticeDuringSend.hidden=false;noticeDuringSend.textContent="Newer unrelated failure";}
    if(action==="destroy")dispose();
    textarea.value="edited draft"; textarea.listeners.get("input")(); release(); await submitted;
    if(action==="destroy"){assert.equal(root.descendants().some(node=>node.className==="codex-delivery-row"),false);continue;}
    assert.equal(textarea.value,"edited draft");
    assert.equal(requests[0].delivery,action === "followUp" ? "followUp" : "steer");
    const notice=root.descendants().find(node=>node.attributes.class==="codex-submission-status");
    assert.equal(notice.hidden,action!=="error");
    assert.equal(notice.textContent,action==="error"?"Newer unrelated failure":"");
    const receiptRow = root.descendants().find(node => node.className === "codex-delivery-row");
    if(deliveryState==="sent")assert.equal(receiptRow,undefined);
    else{assert.equal(receiptRow.children[0].textContent,"saved input");
    assert.equal(receiptRow.children[1].textContent,{queued:"Queued",not_sent:"Not sent",unknown:"Unconfirmed"}[deliveryState]);}
    dispose();
  }

  // Drive the actual mount's independent collection/transcript and POST paths.
  for (const order of ["collection-first", "transcript-first", "post-first", "post-last"]) {
    const root=new FakeElement("main"), storage=new MemoryStorage(), id="44444444-4444-4444-8444-444444444444";
    const selection="a".repeat(64), scope="observed-scope", user={kind:"userMessage",itemId:"native-user",turnId:"native-user",clientUserMessageId:id,text:"observed input"};
    let rows=order.startsWith("post")?[]:[{version:1,scope,selection,clientUserMessageId:id,state:"sent",receipt:{clientUserMessageId:id,turnId:"native-user"},message:user.text,delivery:"steer",sequence:1,createdAtMs:1,updatedAtMs:1}];
    let page={threadId:"observed-native",status:"idle",model:"model-b",reasoningEffort:"xhigh",entries:order.startsWith("post")?[]:[user]};
    let releaseTranscript, releaseCollection, releasePost, events, calls=0, reads=0;
    class ObservedEvents {constructor(){events=this;}addEventListener(){}close(){}}
    const snapshot=()=>({...page,entries:[...page.entries]});
    const metadata=()=>({version:1,scope,selection,canEnqueue:true,deliveryModes:["steer"],settings:{model:"model-b",reasoningEffort:"xhigh"},entries:rows});
    const client={...mountedClient,
      async thread(){reads++;if(order==="collection-first"&&reads===1)return new Promise(resolve=>{releaseTranscript=()=>resolve(snapshot())});return snapshot()},
      async deliveries(){if(order==="transcript-first"&&!releaseCollection)return new Promise(resolve=>{releaseCollection=()=>resolve(metadata())});return metadata()},
      async admitDelivery(input){calls++;if(order==="post-last")await new Promise(resolve=>{releasePost=resolve});return rows=[{...input,scope,state:"sent",receipt:{clientUserMessageId:id,turnId:"native-user"},sequence:1,createdAtMs:1,updatedAtMs:1}],rows[0]},
      async acknowledgeMessages(){return {acknowledgedClientUserMessageIds:[]}},
    };
    const dispose=mountConversation(root,{id:"observed",basePath:"/codex",client,storage,EventSource:ObservedEvents,randomUUID:()=>id,refreshPolicy:{eventDebounceMs:0},
      capabilities:{pending:false,queueRead:false,send:true,queue:false,settings:false,interrupt:false,respond:false,eventStream:true,durableDelivery:true}});
    const settle=()=>new Promise(resolve=>setTimeout(resolve,5)),cards=()=>root.descendants().filter(node=>node.className==="codex-delivery-row");
    try{
      await settle();
      if(order==="collection-first"){assert.equal(cards().length,0);releaseTranscript();}
      if(order==="transcript-first"){assert.equal(cards().length,0);releaseCollection();}
      if(order.startsWith("post")){
        const textarea=root.descendants().find(node=>node.attributes["aria-label"]==="Message");textarea.value=user.text;
        const form=root.descendants().find(node=>node.attributes.class==="codex-conversation-form");
        const sending=form.listeners.get("submit")({preventDefault(){}});await settle();
        if(order==="post-last"){page={...page,entries:[user]};events.onmessage();await settle();releasePost();}
        await sending;
        if(order==="post-first"){assert.equal(cards().length,0);page={...page,entries:[user]};events.onmessage();}
      }
      await settle();assert.equal(cards().length,0,order);assert.equal(rows.length,1,"collection retains sent row");assert.equal(calls,order.startsWith("post")?1:0);
      events.onmessage();await settle();assert.equal(cards().length,0,"same successful status stays retired");
      page={...page,threadId:"replacement-native"};events.onmessage();await settle();assert.equal(cards().length,0,"successful statuses do not depend on transcript binding");
    }finally{dispose()}
  }

  // A fresh real consumer must not fetch older history to hide successful rows.
  for(const server of ["current","older"]){
    const scope="history-scope",selection="a".repeat(64),rows=[1,2].map(n=>({version:1,scope,selection,clientUserMessageId:n.toString(16).padStart(32,"0"),sequence:n,state:"sent",message:"same text",delivery:"steer",createdAtMs:1,updatedAtMs:1,receipt:{clientUserMessageId:n.toString(16).padStart(32,"0"),turnId:"old-"+n}}));
    const storage=new MemoryStorage();let posts=0,olderReads=0;
    for(let mount=0;mount<2;mount++){
      const root=new FakeElement("main");
      const dispose=mountConversation(root,{id:"old-success",basePath:"/codex",storage,EventSource:null,client:{...mountedClient,
        async threadPage({cursor}={}){if(cursor)olderReads++;return {threadId:"history-thread",status:"idle",hasOlder:!cursor,olderCursor:cursor?null:"old-page",entries:cursor?rows.map(row=>({kind:"userMessage",itemId:row.receipt.turnId,turnId:row.receipt.turnId,clientUserMessageId:row.clientUserMessageId,text:row.message})):[{kind:"agentMessage",itemId:"new",turnId:"new",text:"recent"}]}},
        async deliveries(){return {version:1,scope,selection,canEnqueue:true,deliveryModes:["steer"],entries:server==="older"?rows:[]}},
        async admitDelivery(){posts++;throw Error("unexpected POST")},
      },capabilities:{pending:false,queueRead:false,send:true,queue:false,settings:false,interrupt:false,respond:false,eventStream:false,durableDelivery:true}});
      try{
        await new Promise(resolve=>setImmediate(resolve));
        const cards=()=>root.descendants().filter(node=>node.className==="codex-delivery-row");
        assert.equal(cards().length,0,server+" fresh mount");assert.equal(olderReads,mount,"no automatic older read");
        root.descendants().find(node=>node.textContent==="Load older").listeners.get("click")();await new Promise(resolve=>setImmediate(resolve));
        assert.equal(olderReads,mount+1);assert.equal(cards().length,0);assert.equal(posts,0);assert.equal(storage.length,0);
      }finally{dispose()}
    }
  }

  assert.throws(() => mountConversation(new FakeElement("main"), {
    id: "opaque", client: mountedClient, basePath: "/codex", EventSource: null,
  }), /Durable browser storage is unavailable/);
})().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
