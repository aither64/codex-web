const assert = require("node:assert/strict");
const {test} = require("node:test");
const {getEventListeners} = require("node:events");
const moduleReady = import("../conversation/assets/sync.js");
const settle = () => new Promise(resolve => setImmediate(resolve));

class Clock {
  time = 100_000;
  next = 0;
  timers = new Map();
  now = () => this.time;
  setTimeout = (fn, delay) => { const id = ++this.next; this.timers.set(id, {fn, at: this.time + delay}); return id; };
  clearTimeout = id => this.timers.delete(id);
  async advance(ms) {
    const end = this.time + ms;
    for (;;) {
      const entry = [...this.timers].sort((a, b) => a[1].at - b[1].at)[0];
      if (!entry || entry[1].at > end) break;
      this.time = Math.max(this.time, entry[1].at);
      this.timers.delete(entry[0]); entry[1].fn(); await settle();
    }
    this.time = end; await settle();
  }
}
class Browser extends EventTarget { hidden = false; navigator = {onLine: true}; }
class Source {
  listeners = new Map();
  closed = false;
  constructor(path) { this.path = path; }
  addEventListener(name, fn) { this.listeners.set(name, fn); }
  close() { this.closed = true; }
  event(name, data = "") { (this["on" + name] || this.listeners.get(name))?.({data}); }
}
async function fixture(t, options = {}) {
  const {createConversationSync} = await moduleReady;
  const clock = new Clock(), browser = new Browser(), sources = [], states = [], applied = [], reads = [];
  let value = "initial";
  const sync = createConversationSync({
    window: browser, document: browser, now: clock.now,
    setTimeout: clock.setTimeout, clearTimeout: clock.clearTimeout, random: () => 1,
    eventsPath: "/events",
    EventSource: class extends Source { constructor(path) { super(path); sources.push(this); } },
    read: signal => { reads.push(signal); return options.read ? options.read(signal, reads.length) : value; },
    apply: async (result, context) => { if (options.apply) await options.apply(result, context); else applied.push(result); },
    onStateChange: state => states.push(state),
    ...options.controller,
  });
  t.after(() => sync.destroy());
  const open = (heartbeat = true) => {
    sources.at(-1).event("open");
    if (heartbeat) sources.at(-1).event("ready", '{"heartbeatIntervalMs":20000}');
  };
  const emit = name => browser.dispatchEvent(new Event(name));
  return {clock, browser, sources, states, applied, reads, sync, open, emit,
    value: next => { value = next; }, state: () => states.at(-1)};
}

test("a stalled read expires, frees the gate, and cannot overwrite recovery", async t => {
  let oldResolve;
  const f = await fixture(t, {read: (_, count) => count === 1 ? new Promise(resolve => { oldResolve = resolve; }) : "latest reply"});
  f.open(); await f.clock.advance(0);
  f.sources[0].event("message");
  await f.clock.advance(35_000);
  assert.equal(f.reads[0].aborted, true);
  assert.equal(f.state().status, "reconnecting");
  assert.match(f.state().error, /timed out/);
  await f.clock.advance(1000);
  assert.deepEqual(f.applied, ["latest reply"]);
  oldResolve("stale reply"); await settle();
  assert.deepEqual(f.applied, ["latest reply"]);
  assert.equal(f.state().status, "connected");
});

test("validated advances and visible focus keep one owning sync cycle through 90 seconds", async t => {
  const {readConversationSteps} = await import("../conversation/assets/conversation.js");
  const requests = [];
  let owner, successors = 0;
  const f = await fixture(t, {controller: {
    eventStream: false,
    read(signal, context = {}) {
      if (owner) { successors++; return "focus refresh"; }
      owner = signal;
      return readConversationSteps((step, signal) => {
        const {promise, resolve} = Promise.withResolvers();
        requests.push({step, signal, resolve});
        return promise;
      }, reply => reply.json(), {signal, timeoutMs: 35_000, onAdvance: context.renewDeadline});
    },
  }});
  const first = "a".repeat(64), second = "b".repeat(64);
  const progress = continuation => Response.json({continuation}, {
    status: 202, headers: {"Cache-Control": "no-store"},
  });
  await f.clock.advance(30_000);
  requests[0].resolve(progress(first));
  await settle();
  await f.clock.advance(16_000);
  f.emit("focus");
  f.emit("focus");
  assert(!owner.aborted, "ordinary focus after the stale stream clock must retain the active snapshot");
  assert.equal(successors, 0);
  await f.clock.advance(14_000);
  requests[1].resolve(progress(second));
  await settle();
  await f.clock.advance(20_000);
  f.emit("focus");
  assert(!owner.aborted);
  await f.clock.advance(10_000);
  assert(!owner.aborted);
  assert.equal(successors, 0);
  assert.deepEqual(requests.map(({step}) => step), ["1", first, second]);
  assert(requests.every(({signal}) => !signal.aborted));
  requests[2].resolve(Response.json("fresh page"));
  await settle();
  assert.deepEqual(f.applied, ["fresh page"]);
  await f.clock.advance(1000);
  assert.equal(successors, 1, "ordinary focus queues one successor");
  assert.deepEqual(f.applied, ["fresh page", "focus refresh"]);
});

test("explicit recovery, hiding and offline still cancel a progressing read", async t => {
  for (const action of ["retry", "hide", "offline"]) {
    await t.test(action, async t => {
      let owner, renewDeadline;
      const f = await fixture(t, {controller: {
        eventStream: false,
        read(signal, context) {
          owner = signal;
          renewDeadline = context.renewDeadline;
          return new Promise(() => {});
        },
      }});
      await f.clock.advance(30_000);
      renewDeadline();
      await f.clock.advance(16_000);
      assert(!owner.aborted);
      if (action === "retry") f.sync.retry();
      else if (action === "hide") {
        f.browser.hidden = true;
        f.emit("visibilitychange");
      } else f.emit("offline");
      assert(owner.aborted);
    });
  }
});

test("a retired read cannot renew the current cycle or rearm its own timer", async t => {
  const reads = [];
  const f = await fixture(t, {controller: {
    eventStream: false,
    read(signal, {renewDeadline} = {}) {
      const {promise, resolve} = Promise.withResolvers();
      reads.push({signal, renewDeadline, resolve});
      return promise;
    },
  }});
  await f.clock.advance(0);
  const retired = reads[0];
  f.browser.hidden = true; f.emit("visibilitychange");
  assert(retired.signal.aborted);
  f.browser.hidden = false; f.emit("visibilitychange");
  await f.clock.advance(0);
  const current = reads[1];
  await f.clock.advance(30_000);
  const timersBefore = f.clock.timers.size;
  retired.renewDeadline();
  assert.equal(f.clock.timers.size, timersBefore);
  retired.resolve("retired reply");
  await f.clock.advance(5_000);
  assert(current.signal.aborted);
  assert.match(current.signal.reason.message, /refresh timed out/);
  const timersAfter = f.clock.timers.size;
  current.renewDeadline();
  assert.equal(f.clock.timers.size, timersAfter);
  assert.deepEqual(f.applied, []);
});

test("a settled read cannot renew the deadline during apply", async t => {
  let renewDeadline, signal;
  const applying = Promise.withResolvers();
  const f = await fixture(t, {
    apply: () => applying.promise,
    controller: {
      eventStream: false,
      read(readSignal, context = {}) {
        signal = readSignal;
        renewDeadline = context.renewDeadline;
        return "page";
      },
    },
  });
  await f.clock.advance(30_000);
  renewDeadline();
  await f.clock.advance(5_000);
  assert(signal.aborted);
  assert.match(signal.reason.message, /refresh timed out/);
});

test("a failed read retries even when the stream produces no more events", async t => {
  const f = await fixture(t, {read: (_, count) => { if (count === 1) throw new Error("network failed"); return "recovered"; }});
  f.open(); await f.clock.advance(0);
  assert.equal(f.state().status, "reconnecting");
  await f.clock.advance(1000);
  assert.deepEqual(f.applied, ["recovered"]);
  assert.equal(f.state().status, "connected");
});

test("heartbeats detect a silent stream and reconnection retrieves missed output", async t => {
  const f = await fixture(t); f.open(); await f.clock.advance(0);
  f.value("reply during outage");
  await f.clock.advance(50_000);
  assert.equal(f.sources[0].closed, true);
  assert.equal(f.state().status, "reconnecting");
  await f.clock.advance(1000);
  assert.equal(f.sources.length, 2);
  f.open(); await f.clock.advance(0);
  assert.equal(f.applied.at(-1), "reply during outage");
  assert.equal(f.state().status, "connected");
});

test("native permanent closure retries and a fresh read cannot hide the stream failure", async t => {
  const f = await fixture(t); f.open(); await f.clock.advance(0);
  f.sources[0].event("error"); await f.clock.advance(0);
  assert.equal(f.sources[0].closed, true);
  assert.equal(f.state().status, "reconnecting");
  await f.clock.advance(1000);
  f.open(); await f.clock.advance(0);
  assert.equal(f.state().status, "connected");
});

test("stream opening cannot clear an HTTP failure before a new snapshot succeeds", async t => {
  let denied = true;
  const f = await fixture(t, {read: () => { if (denied) throw Object.assign(new Error("Access denied"), {status: 401}); return "current"; }});
  f.open(); await f.clock.advance(0);
  f.sources[0].event("error"); await f.clock.advance(1000);
  f.open();
  assert.equal(f.state().httpStatus, 401);
  denied = false; await f.clock.advance(0);
  assert.equal(f.state().status, "connected");
});

test("wake signals coalesce, abort a pre-sleep read, and keep later responses out", async t => {
  let oldResolve;
  const f = await fixture(t, {read: (_, n) => n === 1 ? new Promise(resolve => { oldResolve = resolve; }) : "awake"});
  f.open(); await f.clock.advance(0);
  f.browser.hidden = true; f.emit("visibilitychange");
  f.clock.time += 120_000;
  f.browser.hidden = false;
  for (const event of ["visibilitychange", "focus", "online"]) f.emit(event);
  assert.equal(f.sources.length, 2);
  assert.equal(f.reads[0].aborted, true);
  f.open(); await f.clock.advance(0);
  oldResolve("asleep"); await settle();
  assert.deepEqual(f.applied, ["awake"]);
});

test("a timer gap recovers sleep even without a browser lifecycle event", async t => {
  const f = await fixture(t); f.open(); await f.clock.advance(0);
  f.clock.time += 120_000; await f.clock.advance(0);
  assert.equal(f.sources.length, 2);
  assert.equal(f.sources[0].closed, true);
});

test("legacy servers use snapshot polling without endless idle reconnections", async t => {
  const f = await fixture(t); f.open(false); await f.clock.advance(0);
  f.value("missed legacy update"); await f.clock.advance(60_000);
  assert.equal(f.sources.length, 1);
  assert.equal(f.applied.at(-1), "missed legacy update");
  assert.equal(f.state().status, "connected");
});

test("hidden pages pause reads and bfcache restores a new stream", async t => {
  const f = await fixture(t); f.open(); await f.clock.advance(0);
  const count = f.reads.length;
  f.browser.hidden = true; f.emit("visibilitychange");
  await f.clock.advance(120_000); assert.equal(f.reads.length, count);
  f.emit("pagehide"); assert.equal(f.clock.timers.size, 0);
  f.browser.hidden = false; f.emit("pageshow"); f.open(); await f.clock.advance(0);
  assert.equal(f.sources.length, 2);
  assert.equal(f.state().status, "connected");
  f.sync.destroy();
  assert.equal(f.clock.timers.size, 0);
  f.emit("focus"); f.emit("pageshow"); await f.clock.advance(1000);
  assert.equal(f.sources.length, 2);
  assert.equal(f.clock.timers.size, 0);
});

test("partial asynchronous apply cannot publish healthy after supersession", async t => {
  let release;
  const applied = [];
  const f = await fixture(t, {apply: async (result, {isCurrent}) => {
    if (result === "initial") await new Promise(resolve => { release = resolve; });
    if (isCurrent()) applied.push(result);
  }});
  f.open(); await f.clock.advance(0);
  f.value("new"); f.emit("online"); f.open(); await f.clock.advance(0);
  release(); await settle();
  assert.deepEqual(applied, ["new"]);
});

test("connection messages distinguish access errors and connectivity", async () => {
  const {connectionMessage} = await moduleReady;
  assert.equal(connectionMessage({status: "connected"}), "");
  assert.match(connectionMessage({status: "reconnecting", httpStatus: 403}), /Check your access/);
  assert.match(connectionMessage({status: "offline"}), /Network/);
  assert.match(connectionMessage({status: "reconnecting", error: "Service unavailable"}), /Service unavailable/);
});

test("a stream event burst cannot bypass failed-read backoff", async t => {
  const f = await fixture(t, {read: () => { throw new Error("unavailable"); }});
  f.open(); await f.clock.advance(0);
  for (let i = 0; i < 10; i++) {
    f.sources[0].event("message"); await f.clock.advance(50);
  }
  assert.equal(f.reads.length, 1);
  await f.clock.advance(500);
  assert.equal(f.reads.length, 2);
  await f.clock.advance(1999);
  assert.equal(f.reads.length, 2);
  await f.clock.advance(1);
  assert.equal(f.reads.length, 3);
});

test("HTTP reads forward cancellation through response body parsing", async () => {
  const {createConversationClient} = await import("../conversation/assets/conversation.js");
  const abort = new AbortController();
  const client = createConversationClient({id: "example", fetch: async (_, {signal}) => ({
    ok: true,
    json: () => new Promise((_, reject) => signal.addEventListener("abort", () => reject(signal.reason), {once: true})),
  })});
  const read = client.thread({signal: abort.signal});
  await settle(); abort.abort(new Error("superseded"));
  await assert.rejects(read, /superseded/);
});

test("read deadlines abort hung fetches without changing mutation deadlines", async t => {
  const {createConversationClient} = await import("../conversation/assets/conversation.js");
  t.mock.timers.enable({apis: ["setTimeout"]});
  const client = createConversationClient({id: "example", fetch: (_, {signal}) => new Promise((_, reject) => {
    signal.addEventListener("abort", () => reject(signal.reason), {once: true});
  })});
  const read = client.thread();
  const rejected = assert.rejects(read, /timed out/);
  t.mock.timers.tick(35_000);
  await rejected;
  let mutationSignal;
  const sender = createConversationClient({id: "example", fetch: async (_, init) => {
    mutationSignal = init.signal;
    return {ok: true, json: async () => ({accepted: true})};
  }});
  await sender.message("explicit send", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa");
  assert.equal(mutationSignal, undefined);
});

for (const stalled of ["fetch", "body"]) test(`optional goal deadline settles an abort-ignoring ${stalled}`, async t => {
  const {createConversationClient} = await import("../conversation/assets/conversation.js");
  const {refreshPolicy} = await import("../conversation/assets/refresh.js");
  t.mock.timers.enable({apis: ["setTimeout"]});
  let release, signal, calls = 0, rejected = false, resolved = false;
  const hung = new Promise(resolve => { release = resolve; });
  const client = createConversationClient({id: "example", fetch: (_, init) => {
    calls++; signal = init.signal;
    return stalled === "fetch" ? hung : Promise.resolve({ok: true, json: () => hung});
  }});
  const read = client.goal();
  read.then(() => { resolved = true; }, () => { rejected = true; });
  const failure = assert.rejects(read, /timed out/);
  await settle();
  assert.equal(getEventListeners(signal, "abort").length, 1);
  const deadline = Math.min(refreshPolicy.readDeadlineMs, refreshPolicy.transcriptDeadlineMs / 2);
  assert.equal(deadline, 10_000);
  t.mock.timers.tick(deadline - 1); await settle();
  assert.equal(rejected, false); assert.equal(signal.aborted, false);
  t.mock.timers.tick(1); await failure;
  assert.equal(signal.aborted, true);
  assert.equal(getEventListeners(signal, "abort").length, 0);
  release(stalled === "fetch" ? {ok: true, json: async () => ({late: true})} : {late: true});
  await settle();
  assert.equal(resolved, false); assert.equal(calls, 1);
});

for (const parent of ["client", "request"]) test(`optional goal read settles on ${parent} cancellation and clears resources`, async t => {
  const {createConversationClient} = await import("../conversation/assets/conversation.js");
  t.mock.timers.enable({apis: ["setTimeout"]});
  const aborts = t.mock.method(AbortController.prototype, "abort");
  const controller = new AbortController();
  let signal, release, calls = 0;
  const client = createConversationClient({id: "example", ...(parent === "client" ? {signal: controller.signal} : {}),
    fetch: (_, init) => { calls++; signal = init.signal; return new Promise(resolve => { release = resolve; }); },
  });
  const read = client.goal(parent === "request" ? {signal: controller.signal} : undefined);
  const failure = assert.rejects(read, /superseded/);
  await settle();
  controller.abort(new Error("superseded")); await failure;
  assert.equal(getEventListeners(signal, "abort").length, 0);
  const count = aborts.mock.callCount();
  t.mock.timers.tick(35_000); await settle();
  assert.equal(aborts.mock.callCount(), count, "parent cancellation clears the deadline timer");
  release({ok: true, json: async () => ({late: true})}); await settle();
  assert.equal(calls, 1);
  await assert.rejects(client.goal({signal: controller.signal}), /superseded/);
  assert.equal(calls, 1, "an already canceled read does not call transport");
});

test("successful optional goal reads clear their deadline and abort listener", async t => {
  const {createConversationClient} = await import("../conversation/assets/conversation.js");
  t.mock.timers.enable({apis: ["setTimeout"]});
  const aborts = t.mock.method(AbortController.prototype, "abort");
  let signal;
  const client = createConversationClient({id: "example", fetch: async (_, init) => {
    signal = init.signal; return {ok: true, json: async () => ({goal: null})};
  }});
  assert.deepEqual(await client.goal(), {goal: null});
  assert.equal(getEventListeners(signal, "abort").length, 0);
  t.mock.timers.tick(35_000); await settle();
  assert.equal(aborts.mock.callCount(), 0);
});

test("optional goal directory pages use the goal deadline", async t => {
  const {createConversationClient} = await import("../conversation/assets/conversation.js");
  const {refreshPolicy} = await import("../conversation/assets/refresh.js");
  t.mock.timers.enable({apis: ["setTimeout"]});
  let signal;
  const client = createConversationClient({id: "example", fetch: (_, init) => {
    signal = init.signal;
    return new Promise(() => {});
  }});
  const read = client.goalPage();
  const failure = assert.rejects(read, /timed out/);
  await settle();
  t.mock.timers.tick(Math.min(refreshPolicy.readDeadlineMs, refreshPolicy.transcriptDeadlineMs / 2));
  await failure;
  assert.equal(signal.aborted, true);
  assert.equal(getEventListeners(signal, "abort").length, 0);
});

test("optional goal fields settle on request cancellation", async () => {
  const {createConversationClient} = await import("../conversation/assets/conversation.js");
  const controller = new AbortController();
  let calls = 0, signal;
  const client = createConversationClient({id: "example", fetch: (_, init) => {
    calls++; signal = init.signal;
    return new Promise(() => {});
  }});
  const read = client.goalField({
    scope: "scope_one", id: "00000000000000000000000000000001", field: "blocker",
    signal: controller.signal,
  });
  const failure = assert.rejects(read, /superseded/);
  await settle();
  controller.abort(new Error("superseded"));
  await failure;
  assert.equal(calls, 1);
  assert.equal(signal.aborted, true);
  assert.equal(getEventListeners(signal, "abort").length, 0);
});


test("an early failed snapshot cancels its hung reconciliation sibling", async t => {
  let siblingAborts = 0;
  const f = await fixture(t, {read: signal => Promise.all([
    Promise.reject(new Error("thread unavailable")),
    new Promise((_, reject) => signal.addEventListener("abort", () => {
      siblingAborts++; reject(signal.reason);
    }, {once: true})),
  ])});
  f.open(); await f.clock.advance(0);
  assert.equal(siblingAborts, 1);
  assert.equal(f.reads[0].aborted, true);
  await f.clock.advance(1000);
  assert.equal(siblingAborts, 2);
});

test("the advertised heartbeat interval determines the stream deadline", async t => {
  const f = await fixture(t); f.open(false);
  f.sources[0].event("ready", '{"heartbeatIntervalMs":40000}');
  await f.clock.advance(50_000);
  assert.equal(f.sources[0].closed, false);
  f.sources[0].event("heartbeat");
  await f.clock.advance(85_000);
  assert.equal(f.sources[0].closed, false);
  await f.clock.advance(5000);
  assert.equal(f.sources[0].closed, true);
});


test("brief hiding closes the stream and resumes one quiet replacement", async t => {
  const f = await fixture(t); f.open(); await f.clock.advance(0);
  f.browser.hidden = true; f.emit("visibilitychange"); await f.clock.advance(1000);
  f.browser.hidden = false; f.emit("visibilitychange"); f.emit("focus");
  assert.equal(f.sources.length, 2);
  assert.equal(f.sources[0].closed, true);
  f.open();
  assert.equal(f.state().showWarning, false);
  await f.clock.advance(0);
  assert.equal(f.state().status, "connected");
});

test("recovery gets thirty visible seconds regardless of hidden time or repeated focus", async t => {
  const f = await fixture(t, {read: (_, n) => n === 1 ? "initial" : new Promise(() => {})});
  f.open(); await f.clock.advance(0);
  f.browser.hidden = true; f.emit("visibilitychange"); await f.clock.advance(120_000);
  f.browser.hidden = false; f.emit("visibilitychange"); f.open(); await f.clock.advance(0);
  assert.equal(f.state().showWarning, false);
  await f.clock.advance(5000); f.emit("focus");
  await f.clock.advance(24999); assert.equal(f.state().showWarning, false);
  await f.clock.advance(1); assert.equal(f.state().showWarning, true);
});

test("access errors bypass the recovery grace", async t => {
  const f = await fixture(t, {read: () => { throw Object.assign(new Error("denied"), {status: 403}); }});
  f.open(); await f.clock.advance(0);
  assert.equal(f.state().showWarning, true);
  const {connectionMessage} = await moduleReady;
  assert.match(connectionMessage(f.state()), /access denied/i);
});

test("fifty loaded documents release hidden streams, reads and all timers", async t => {
  const documents = [];
  for (let i = 0; i < 50; i++) {
    const f = await fixture(t); f.open(); await f.clock.advance(0); documents.push(f);
    f.browser.hidden = true; f.emit("visibilitychange");
    assert.equal(f.sources[0].closed, true);
    assert.equal(f.clock.timers.size, 0);
    f.sources[0].event("message"); f.sources[0].event("error");
    await f.clock.advance(120_000);
    assert.equal(f.reads.length, 1);
    assert.equal(f.sources.length, 1);
  }
  const foreground = documents[0];
  foreground.browser.hidden = false;
  for (const event of ["visibilitychange", "pageshow", "focus", "online"]) foreground.emit(event);
  assert.equal(foreground.sources.length, 2);
  foreground.open(); await foreground.clock.advance(0);
  assert.equal(foreground.reads.length, 2);
  assert.equal(foreground.state().status, "connected");
});

test("initially hidden and restored documents create only current resources", async t => {
  const page = new Browser(); page.hidden = true;
  const f = await fixture(t, {controller: {document: page}});
  assert.equal(f.sources.length, 0); assert.equal(f.clock.timers.size, 0);
  page.hidden = false; page.dispatchEvent(new Event("visibilitychange"));
  f.open(); await f.clock.advance(0);
  assert.equal(f.sources.length, 1); assert.equal(f.reads.length, 1);
});

test("pending invalidations require current advertised stream capability", async t => {
  let hints = 0;
  const f = await fixture(t, {controller: {onPendingInvalidation: () => hints++}});
  f.open();
  f.sources[0].event("pending"); assert.equal(hints, 0);
  f.sources[0].event("ready", '{"heartbeatIntervalMs":20000,"pendingInvalidation":true}');
  assert.equal(f.sync.pendingInvalidationSupported, true);
  f.sources[0].event("pending"); assert.equal(hints, 1);
  f.browser.hidden = true; f.emit("visibilitychange");
  assert.equal(f.sync.pendingInvalidationSupported, false);
  f.sources[0].event("pending"); assert.equal(hints, 1);
  f.browser.hidden = false; f.emit("visibilitychange");
  f.open(); assert.equal(f.sync.pendingInvalidationSupported, false);
});
