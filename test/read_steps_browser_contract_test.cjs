"use strict";

const assert = require("node:assert/strict");
const {test} = require("node:test");

const sdk = import("../conversation/assets/conversation.js");
const first = "a".repeat(64), second = "b".repeat(64);
const progress = (token, extra = {}) => response(JSON.stringify({continuation: token}), extra);
const response = (body, extra = {}) => new Response(body, {
  status: 202, headers: {"Content-Type": "application/json", "Cache-Control": "no-store", ...extra},
});
const finish = reply => reply.json();
const tick = () => new Promise(setImmediate);

test("only an exact rotating read step renews and leaves the terminal payload to its owner", async t => {
  const {readConversationSteps} = await sdk;
  t.mock.timers.enable({apis: ["setTimeout"]});
  const requests = [];
  let release, advances = 0;
  const pending = readConversationSteps((step, signal) => {
    requests.push({step, signal});
    return new Promise(resolve => { release = resolve; });
  }, finish, {timeoutMs: 100, onAdvance: () => { advances++; }});
  await tick();
  t.mock.timers.tick(75);
  release(progress(first));
  await tick();
  t.mock.timers.tick(75);
  release(progress(second));
  await tick();
  t.mock.timers.tick(75);
  release(new Response('{"entries":[]}'));
  assert.deepEqual(await pending, {entries: []});
  assert.deepEqual(requests.map(({step}) => step), ["1", first, second]);
  assert(requests.every(({signal}) => !signal.aborted));
  assert.equal(advances, 2);
});

test("malformed or unqualified progress ends the read without sending a second request", async () => {
  const {readConversationSteps} = await sdk;
  const invalid = [
    () => progress("A".repeat(64)),
    () => response(`{"continuation":"${first}","continuation":"${second}"}`),
    () => response(`{"continuation":"${first}","rows":[]}`),
    () => progress(first, {"Cache-Control": "private"}),
    () => progress(first, {"Content-Type": "text/plain"}),
    () => progress(first, {"X-Workspace-Send-Frontier": "fixture"}),
    () => response(" ".repeat(600) + JSON.stringify({continuation: first})),
    () => new Response("{}", {status: 201}),
  ];
  for (const make of invalid) {
    let calls = 0;
    await assert.rejects(readConversationSteps(() => { calls++; return make(); },
      () => assert.fail("nonterminal success was presented"),
      {timeoutMs: 1000, onAdvance: () => assert.fail("invalid progress renewed")}), /Invalid conversation read progress/);
    assert.equal(calls, 1);
  }
  let calls = 0, advances = 0;
  await assert.rejects(readConversationSteps(() => { calls++; return progress(first); },
    () => assert.fail("reused progress was presented"), {timeoutMs: 1000, onAdvance: () => { advances++; }}),
  /Invalid conversation read progress/);
  assert.equal(calls, 2);
  assert.equal(advances, 1);
});

test("nonadjacent reuse cannot renew or issue another request in a logical page", async () => {
  const {readConversationSteps} = await sdk;
  const sends = [];
  let advances = 0;
  const replies = [progress(first), progress(second), progress(first), Response.json({entries: []})];
  await assert.rejects(readConversationSteps(marker => {
    sends.push(marker);
    return replies.shift();
  }, finish, {timeoutMs: 1000, onAdvance: () => { advances++; }}), /Invalid conversation read progress/);
  assert.deepEqual(sends, ["1", first, second]);
  assert.equal(advances, 2);

  const fresh = [progress(first), Response.json({entries: []})];
  assert.deepEqual(await readConversationSteps(() => fresh.shift(), finish, {timeoutMs: 1000}), {entries: []});
});

test("SDK stepped fetches reject redirects before following on the first or next request", async () => {
  const {createConversationClient} = await sdk;
  for (const redirectOn of ["1", first]) {
    const calls = [];
    let followed = 0, advances = 0;
    const client = createConversationClient({
      id: "fixture", readSteps: true,
      fetch: async (target, options) => {
        const marker = new Headers(options.headers).get("X-Workspace-Read-Step");
        calls.push({target, marker, redirect: options.redirect});
        if (marker !== redirectOn) return progress(first);
        if (options.redirect === "error") throw new TypeError("fetch refused redirect");
        followed++;
        return Response.json({entries: []});
      },
    });
    await assert.rejects(client.threadPage({onAdvance: () => { advances++; }}), /fetch refused redirect/);
    const markers = redirectOn === "1" ? ["1"] : ["1", first];
    assert.deepEqual(calls.map(({marker, redirect}) => [marker, redirect]), markers.map(marker => [marker, "error"]));
    assert.equal(new Set(calls.map(({target}) => target)).size, 1);
    assert.equal(followed, 0);
    assert.equal(advances, markers.length - 1);
  }
});

test("terminal refusal preserves its status and never renews", async () => {
  const {readConversationSteps} = await sdk;
  let calls = 0;
  const terminal = await readConversationSteps(() => {
    calls++;
    return new Response('{"code":"goal_stale"}', {status: 409});
  }, async reply => [reply.status, await reply.json()], {timeoutMs: 1000, onAdvance: () => assert.fail("refusal renewed")});
  assert.equal(calls, 1);
  assert.deepEqual(terminal, [409, {code: "goal_stale"}]);
});

test("a step expiry cancels an incomplete body and owner retirement fences late fetch", async t => {
  const {readConversationSteps} = await sdk;
  t.mock.timers.enable({apis: ["setTimeout"]});
  const cancellation = new AbortController();
  const reason = new Error("owner retired"), timeout = new Error("step expired");

  for (const stop of ["deadline", "owner"]) {
    let fetches = 0, advance = 0, bodyCanceled = false, release;
    const pending = readConversationSteps(() => {
      fetches++;
      if (stop === "owner") return new Promise(resolve => { release = resolve; });
      return new Response(new ReadableStream({cancel() { bodyCanceled = true; }}), {
        status: 202, headers: {"Cache-Control": "no-store", "Content-Type": "application/json"},
      });
    }, () => assert.fail("canceled body was presented"), {
      signal: cancellation.signal, timeoutMs: 100, deadlineError: () => timeout,
      onAdvance: () => { advance++; },
    });
    const check = assert.rejects(pending, error => error === (stop === "deadline" ? timeout : reason));
    await tick();
    if (stop === "deadline") t.mock.timers.tick(100);
    else cancellation.abort(reason);
    await check;
    if (stop === "deadline") assert(bodyCanceled);
    else release(progress(first));
    await tick();
    assert.equal(fetches, 1);
    assert.equal(advance, 0);
  }
});

test("the qualified Goals client validates one closed bundle across slow steps and leaves the opening summary one-shot", async t => {
  const {createConversationClient} = await sdk;
  t.mock.timers.enable({apis: ["setTimeout"]});
  const rows = ["1".repeat(32), "2".repeat(32)].map(id => ({
    id, status: "blocked", revision: "1", locked: false, turns: "0", parent: null, replacedBy: null,
  }));
  const scope = "fixture_scope";
  const page = {scope, goals: rows, next: null};
  const fields = ["objective", "blocker", "wait_for"].flatMap(field => rows.map(({id}, index) => ({
    scope, id, field, value: index === 1 && field === "wait_for" ? null : "fixture literal",
  })));
  const calls = [];
  let firstHop = Promise.withResolvers(), lastHop = Promise.withResolvers();
  let result = {...page, fields}, direct = false;
  const client = createConversationClient({id: "fixture", readSteps: true, fetch: async (target, options) => {
    const query = new URL(target, "https://example.test").searchParams;
    const step = new Headers(options.headers).get("X-Workspace-Read-Step");
    calls.push({query: query.toString(), step});
    if (query.has("objective")) return Response.json({...page, objective: null});
    if (query.has("details")) {
      if (step === "1") {
        await firstHop?.promise;
        return direct ? Response.json(result) : progress(first);
      }
      await lastHop?.promise;
      return Response.json(result);
    }
    assert.fail("unexpected request");
  }});
  assert.equal((await client.goalPageWithObjective()).objective, null);
  const owner = new AbortController();
  const bundle = client.goalPageWithDetails({signal: owner.signal});
  // Observe rejection immediately so the old deadline fails this test directly.
  void bundle.catch(() => {});
  await tick();
  t.mock.timers.tick(10_001);
  firstHop.resolve();
  await tick();
  t.mock.timers.tick(10_001);
  lastHop.resolve();
  assert.deepEqual(await bundle, {...page, fields});
  firstHop = lastHop = null;
  assert.deepEqual(calls, [
    {query: "view=directory&accounting=true&objective=auto", step: null},
    {query: "view=directory&accounting=true&details=auto", step: "1"},
    {query: "view=directory&accounting=true&details=auto", step: first},
  ]);
  direct = true;
  firstHop = Promise.withResolvers();
  const firstReply = client.goalPageWithDetails({signal: owner.signal});
  void firstReply.catch(() => {});
  await tick();
  t.mock.timers.tick(10_001);
  firstHop.resolve();
  assert.deepEqual(await firstReply, {...page, fields});
  assert.equal(calls.length, 4);
  assert.equal(calls.at(-1).step, "1");
  firstHop = null;
  direct = false;
  for (const bad of [fields.slice(0, 5), [{...fields[0], scope: "crossed"}, ...fields.slice(1)],
    [fields[1], fields[0], ...fields.slice(2)], [{...fields[0], value: null}, ...fields.slice(1)]]) {
    result = {...page, fields: bad};
    await assert.rejects(client.goalPageWithDetails(), /Invalid goal field response/);
  }
  const old = createConversationClient({id: "fixture", fetch: async (_, options) => {
    assert.equal(new Headers(options.headers).get("X-Workspace-Read-Step"), null);
    return progress(first);
  }});
  assert.equal(old.goalPageWithDetails, undefined);
  await assert.rejects(old.goalField({scope, id: rows[0].id, field: "objective"}), /Invalid conversation read progress/);
});

test("owner cancellation still stops a qualified Goal bundle before headers or during either body", async t => {
  const {createConversationClient} = await sdk;
  t.mock.timers.enable({apis: ["setTimeout"]});
  for (const stage of ["headers", "progress body", "terminal body"]) {
    const owner = new AbortController();
    const reason = new Error("Goal view retired"), held = Promise.withResolvers();
    let requestSignal, calls = 0, bodyCanceled = false, parsing = false;
    const client = createConversationClient({id: "fixture", readSteps: true, fetch: async (_, {headers, signal}) => {
      calls++;
      assert.equal(headers["X-Workspace-Read-Step"], "1");
      requestSignal = signal;
      if (stage === "headers") return held.promise;
      if (stage === "progress body") return response(new ReadableStream({cancel() { bodyCanceled = true; }}));
      const reply = Response.json({});
      reply.json = () => { parsing = true; return held.promise; };
      return reply;
    }});
    const pending = client.goalPageWithDetails({signal: owner.signal});
    const check = assert.rejects(pending, error => error === reason);
    await tick();
    if (stage === "terminal body") assert(parsing);
    owner.abort(reason);
    assert(requestSignal.aborted);
    await check;
    if (stage === "headers") held.resolve(progress(first));
    if (stage === "progress body") assert(bodyCanceled);
    if (stage === "terminal body") held.resolve({});
    await tick();
    assert.equal(calls, 1);
  }
});

test("either signal can cancel a qualified Goal bundle with a per-call owner", async t => {
  const {createConversationClient} = await sdk;
  t.mock.timers.enable({apis: ["setTimeout"]});
  for (const source of ["client", "dialog"]) {
    const clientLifetime = new AbortController();
    const dialogLifetime = new AbortController();
    const held = Promise.withResolvers();
    let requestSignal, calls = 0;
    const client = createConversationClient({
      id: "fixture", readSteps: true, signal: clientLifetime.signal,
      fetch: async (_, {headers, signal}) => {
        calls++;
        assert.equal(headers["X-Workspace-Read-Step"], "1");
        requestSignal = signal;
        return held.promise;
      },
    });
    const reason = new Error(`${source} closed`);
    const pending = client.goalPageWithDetails({signal: dialogLifetime.signal});
    const check = assert.rejects(pending, error => error === reason);
    await tick();
    t.mock.timers.tick(10_001);
    assert(!requestSignal.aborted);
    const [canceled, remaining] = source === "client" ? [clientLifetime, dialogLifetime] : [dialogLifetime, clientLifetime];
    canceled.abort(reason);
    assert.equal(requestSignal.reason, reason);
    assert(!remaining.signal.aborted);
    await check;
    held.resolve(progress(first));
    await tick();
    assert.equal(calls, 1);
  }
});

test("the owner-bound bundle surfaces a resource refusal without issuing another read", async () => {
  const {createConversationClient} = await sdk;
  const owner = new AbortController(), seen = [];
  const client = createConversationClient({id: "fixture", readSteps: true, fetch: async (_, {headers}) => {
    const step = headers["X-Workspace-Read-Step"];
    seen.push(step);
    return step === "1" ? progress(first) : Response.json({code: "goal_unavailable"}, {status: 503});
  }});
  await assert.rejects(client.goalPageWithDetails({signal: owner.signal}), {status: 503, code: "goal_unavailable"});
  assert.deepEqual(seen, ["1", first]);
});

test("the owner-bound bundle does not renew invalid progress", async () => {
  const {createConversationClient} = await sdk;
  const owner = new AbortController();
  let calls = 0;
  const client = createConversationClient({id: "fixture", readSteps: true, fetch: async () => {
    calls++;
    return progress(first, {"Cache-Control": "private"});
  }});
  await assert.rejects(client.goalPageWithDetails({signal: owner.signal}), /Invalid conversation read progress/);
  assert.equal(calls, 1);
});

test("other operations and a qualified bundle without an owner keep their deadlines", async t => {
  const {createConversationClient} = await sdk;
  t.mock.timers.enable({apis: ["setTimeout"]});
  const {signal} = new AbortController();
  const scope = "fixture_scope", id = "1".repeat(32);
  let requestSignal;
  const fetch = (_, options) => {
    ({signal: requestSignal} = options);
    return new Promise(() => {});
  };
  const client = createConversationClient({id: "fixture", readSteps: true, fetch});
  const clientWithSignal = createConversationClient({id: "fixture", readSteps: true, fetch, signal});
  const legacy = createConversationClient({id: "fixture", fetch});
  for (const [start, deadline] of [
    [() => client.goalPageWithDetails(), 10_000],
    [() => clientWithSignal.goalPageWithDetails(), 10_000],
    [() => client.goalPageWithObjective({signal}), 10_000],
    [() => client.goalField({scope, id, field: "objective", signal}), 10_000],
    [() => client.threadPage({signal}), 35_000],
    [() => client.mutateGoalDirectory({scope, id, action: "resume"}, {signal}), 35_000],
    [() => legacy.goal({signal}), 10_000],
  ]) {
    const expired = assert.rejects(start(), /timed out/);
    await tick();
    t.mock.timers.tick(deadline - 1);
    assert(!requestSignal.aborted);
    t.mock.timers.tick(1);
    assert(requestSignal.aborted);
    assert(!signal.aborted);
    await expired;
  }
});

test("qualified read opt-in preserves writes and delivers exact field refs on the same GET", async () => {
  const {createConversationClient} = await sdk;
  const calls = [];
  const scope = "fixture_scope", id = "1".repeat(32);
  const client = createConversationClient({id: "fixture", readSteps: true, fetch: async (target, options) => {
    const step = new Headers(options.headers).get("X-Workspace-Read-Step");
    calls.push({target, method: options.method ?? "GET", step});
    if (options.method === "POST") return Response.json({scope, id});
    return step === "1" ? progress(first) : Response.json({scope, id, field: "wait_for", value: null});
  }});
  await client.mutateGoalDirectory({scope, id, action: "resume"});
  assert.equal((await client.goalField({scope, id, field: "wait_for"})).value, null);
  assert.equal(calls.length, 3);
  assert.deepEqual(calls.map(({method, step}) => [method, step]), [["POST", null], ["GET", "1"], ["GET", first]]);
  assert.equal(calls[1].target, calls[2].target);
});
