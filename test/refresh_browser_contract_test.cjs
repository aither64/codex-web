const assert = require('node:assert/strict');
const {test} = require('node:test');
const fs = require('node:fs');
const vm = require('node:vm');
const ready = import('../conversation/assets/refresh.js');

async function previewFixture(syncOptions) {
  const {createConversationSync, createTranscriptHistory, readTranscriptPage, transcriptEntryKey} =
    await import('../conversation/assets/conversation.js');
  const source = fs.readFileSync(require.resolve('../conversation/assets/conversation.js'), 'utf8');
  const section = (start, end) => source.slice(source.indexOf(start), source.indexOf(end, source.indexOf(start)));
  const requests = [];
  const history = createTranscriptHistory();
  let newest, sync, rendered;
  const context = {
    history, readTranscriptPage, transcriptEntryKey,
    client: {
      threadPage: ({cursor}) => new Promise((resolve, reject) => requests.push({cursor, resolve, reject})),
      thread: () => new Promise((resolve, reject) => requests.push({legacy: true, resolve, reject})),
    },
    createConversationSync(options) {
      newest = options;
      sync = syncOptions ? createConversationSync({...options, ...syncOptions}) : {scheduleRefresh() {}};
      return sync;
    },
    patchEntries() { rendered = history.displayRows.map(row => row.entry.text); },
    setTimeout() { return 1; }, clearTimeout() {},
  };
  vm.runInNewContext(`
    let sync, generation = 0, settingsGeneration = 0, entryNodes = new Map(), currentThread, legacy = false;
    let historyRead = null, historyError = "", historyFailureKind = null, submissionFailure = null;
    let lastSyncStatus = "", lastThreadStatus = "", destroyed = false, paused = false;
    let historyRetryTimer = null, metadataRetryTimer = null, historyRetryDelay, metadataRetryDelay;
    const policy = {}, capabilities = {}, labels = {}, status = {}, connectionStatus = {};
    const EventSourceClass = undefined, questions = {update() {}};
    const historyNotice = {begin() {}, success() {}, cancel() {}, failure() {}};
    const renderHistoryControls = () => {}, applyThreadSettings = () => {};
    const renderSubmissionFailure = () => {}, acknowledgeRetained = () => {}, renderConnectionStatus = () => {};
    const refreshPending = () => {}, refreshQueue = () => {};
    const laneRead = () => ({signal: {aborted: false}, run: call => call(), finish() {}});
    ${section('  const clearAssistantPreview = () => {\n    if (history.', '  const acknowledgeRetained')}
    ${section('  const renderThread = ', '  const schedulePending')}
    ${section('  const runHistoryRead = ', '  loadOlder.addEventListener')}
    ${section('  sync = createConversationSync({', '  const refresh = () => sync.refresh()')}
    globalThis.readHistory = kind => runHistoryRead(kind);
  `, context);

  const durable = {itemId: 'earlier/0', kind: 'agentMessage', text: 'durable'};
  const partial = {itemId: 'response/0', text: 'partial'};
  const terminal = {itemId: partial.itemId, kind: 'agentMessage', text: 'terminal'};
  const page = (entries, assistantPreview) => ({
    threadId: 'thread', status: 'active', entries, hasOlder: true, olderCursor: 'history-1',
    ...(assistantPreview ? {assistantPreview} : {}),
  });
  const preview = (generation, revision, items = [partial]) => ({generation, revision, items});
  const begin = () => newest.read(new AbortController().signal);
  const apply = value => newest.apply(value, {isCurrent: () => true});
  async function publish(value) {
    const read = begin();
    requests.at(-1).resolve(value);
    apply(await read);
  }
  return {history, newest, sync, durable, partial, terminal, page, preview, begin, apply, publish,
    text: () => rendered, request: () => requests.at(-1), readHistory: context.readHistory};
}

test('newest preview reads respect authority fences and delayed Older keeps the terminal row', async () => {
  const {history, newest, durable, partial, terminal, page, preview, begin, apply, publish, text, request, readHistory} = await previewFixture();

  await publish(page([durable], preview('first', 1)));
  assert.deepEqual(text(), ['durable', 'partial']);
  const preLoss = begin(), preLossRequest = request();
  newest.onStateChange({status: 'reconnecting', httpStatus: 403});
  assert.deepEqual(text(), ['durable']);
  preLossRequest.resolve(page([durable], preview('first', 2)));
  apply(await preLoss);
  assert.deepEqual(text(), ['durable'], 'late newest from before denial stays fenced');

  await publish(page([durable], preview('next', 1)));
  const preOmission = begin(), preOmissionRequest = request();
  await publish(page([durable]));
  preOmissionRequest.resolve(page([durable], preview('next', 2)));
  apply(await preOmission);
  assert.deepEqual(text(), ['durable'], 'late newest from before capability loss stays fenced');

  await publish(page([durable], preview('restored', 1)));
  const preReset = begin(), preResetRequest = request();
  const reset = readHistory('older');
  request().reject(Object.assign(new Error('history changed'), {status: 409, code: 'transcript_reset_required'}));
  await reset;
  assert.deepEqual(text(), ['durable']);
  preResetRequest.resolve(page([durable], preview('restored', 2)));
  apply(await preReset);
  assert.deepEqual(text(), ['durable'], 'late newest from before reset stays fenced');

  await publish(page([durable], preview('replacement', 1)));
  const older = readHistory('older'), olderRequest = request();
  assert.equal(olderRequest.cursor, 'history-1');
  await publish(page([durable, terminal], preview('replacement', 2, [])));
  olderRequest.resolve({
    ...page([{...terminal, text: 'stale terminal'}, durable], preview('replacement', 9)),
    hasOlder: false, olderCursor: null,
  });
  await older;
  assert.equal(history.displayRows.filter(row => row.entry.itemId === partial.itemId).length, 1);
  assert.ok(text().includes('terminal'));
  assert.ok(!text().includes('partial') && !text().includes('stale terminal'));
});

test('same-thread cursor denial retracts a reaffirmed preview and fences the next in-flight snapshot', async t => {
  for (const [kind, status] of [['older', 403], ['repair', 401], ['older', 404]]) {
    await t.test(`${kind} ${status}`, async () => {
      const {durable, page, preview, begin, apply, publish, text, request, readHistory} = await previewFixture();
      const current = page([durable], preview('owner', 1));
      if (kind === 'repair') {
        await publish(page([{...durable, itemId: 'earliest/0', text: 'earliest'}]));
      }
      await publish(current);
      const older = readHistory(kind), olderRequest = request();
      assert.equal(olderRequest.cursor, 'history-1');
      await publish(current);
      assert.ok(text().includes('partial'));
      if (status === 404) {
        await publish({...current, hasOlder: false, olderCursor: null});
      }
      const preDenial = begin(), preDenialRequest = request();
      olderRequest.reject(Object.assign(new Error('conversation unavailable'), {status}));
      await older;
      assert.ok(!text().includes('partial'), 'the denial clears before another newest response');
      preDenialRequest.resolve(page([durable], preview('owner', 2)));
      apply(await preDenial);
      assert.ok(!text().includes('partial'), 'the in-flight newest cannot restore the cleared preview');
    });
  }
});

test('a same-source reset retracts a reaffirmed preview and fences the in-flight newest', async t => {
  for (const kind of ['older', 'repair']) {
    await t.test(kind, async () => {
      const {history, durable, page, preview, begin, apply, publish, text, request, readHistory} = await previewFixture();
      const current = page([durable], preview('owner', 1));
      if (kind === 'repair') {
        await publish(page([{...durable, itemId: 'earliest/0', text: 'earliest'}]));
      }
      await publish(current);
      const source = history.previewSourceVersion, freshness = history.previewVersion, repair = history.repairVersion;
      const old = readHistory(kind), oldRequest = request();
      assert.equal(oldRequest.cursor, 'history-1');
      await publish(current);
      assert.notEqual(history.previewVersion, freshness);
      if (kind === 'repair') {
        await publish({...current, hasOlder: false, olderCursor: null});
        assert.notEqual(history.repairVersion, repair);
      }
      assert.equal(history.previewSourceVersion, source);
      assert.ok(text().includes('partial'));
      const preReset = begin(), preResetRequest = request();
      oldRequest.reject(Object.assign(new Error('history changed'), {status: 409, code: 'transcript_reset_required'}));
      await old;
      assert.deepEqual(text(), ['durable']);
      preResetRequest.resolve(page([durable], preview('owner', 2)));
      apply(await preReset);
      assert.deepEqual(text(), ['durable'], 'late newest from before the applicable reset stays fenced');
    });
  }
});

test('a reset from a replaced preview generation leaves the current source admitted', async () => {
  const {history, durable, partial, page, preview, begin, apply, publish, text, request, readHistory} = await previewFixture();
  await publish(page([durable], preview('original', 9)));
  const source = history.previewSourceVersion;
  const older = readHistory('older'), oldRequest = request();
  await publish(page([durable], preview('replacement', 1, [{...partial, text: 'replacement preview'}])));
  assert.notEqual(history.previewSourceVersion, source);
  const current = begin(), currentRequest = request();
  oldRequest.reject(Object.assign(new Error('previous source changed'), {status: 409, code: 'transcript_reset_required'}));
  await older;
  assert.deepEqual(text(), ['durable', 'replacement preview']);
  currentRequest.resolve(page([durable], preview('replacement', 2, [{...partial, text: 'fresh replacement preview'}])));
  apply(await current);
  assert.deepEqual(text(), ['durable', 'fresh replacement preview']);
});

test('a same-generation reconnect keeps a pending Older reset applicable', async t => {
  const streams = [];
  const {sync, durable, page, preview, text, request, readHistory} = await previewFixture({
    eventsPath: '/events',
    EventSource: class {
      constructor() { streams.push(this); }
      addEventListener() {}
      close() {}
    },
    setTimeout: () => ({}), clearTimeout() {},
  });
  t.after(() => sync.destroy());
  const current = page([durable], preview('owner', 1));
  async function reaffirm() {
    const newest = sync.refresh();
    await Promise.resolve();
    assert.equal(request().cursor, undefined);
    request().resolve(current);
    assert.equal(await newest, true);
    assert.deepEqual(text(), ['durable', 'partial']);
  }
  streams[0].onopen();
  await reaffirm();
  const older = readHistory('older'), oldRequest = request();
  assert.equal(oldRequest.cursor, 'history-1');

  streams[0].onerror();
  assert.deepEqual(text(), ['durable'], 'an SSE error clears the display');
  sync.retry();
  assert.equal(streams.length, 2);
  streams[1].onopen();
  await reaffirm();

  const lateNewest = sync.refresh();
  await Promise.resolve();
  const lateRequest = request();
  assert.equal(lateRequest.cursor, undefined);
  oldRequest.reject(Object.assign(new Error('history changed'), {status: 409, code: 'transcript_reset_required'}));
  await older;
  assert.deepEqual(text(), ['durable'], 'the pending Older still owns the same source');
  lateRequest.resolve(page([durable], preview('owner', 2)));
  await lateNewest;
  assert.deepEqual(text(), ['durable'], 'the pre-reset newest response cannot restore the preview');
});

test('cursor expiry only retires the cursor', async () => {
  const {history, durable, page, preview, publish, text, request, readHistory} = await previewFixture();
  await publish(page([durable], preview('owner', 1)));
  const older = readHistory('older');
  request().reject(Object.assign(new Error('older cursor expired'), {status: 409, code: 'transcript_cursor_expired'}));
  await older;
  assert.equal(history.hasOlder, false);
  assert.deepEqual(text(), ['durable', 'partial']);
});

test('a late denial for a replaced thread leaves the new thread preview intact', async () => {
  const {durable, page, preview, publish, text, request, readHistory} = await previewFixture();
  await publish(page([durable], preview('first', 1)));
  const older = readHistory('older'), oldRequest = request();
  await publish({...page([durable], preview('second', 1)), threadId: 'replacement'});
  oldRequest.reject(Object.assign(new Error('previous thread denied'), {status: 403}));
  await older;
  assert.deepEqual(text(), ['durable', 'partial']);
});

test('newest 404 retracts the preview before the legacy read completes', async () => {
  const {durable, page, preview, begin, apply, publish, text, request} = await previewFixture();
  await publish(page([durable], preview('owner', 1)));
  assert.deepEqual(text(), ['durable', 'partial']);
  const stale = begin(), staleRequest = request();
  const fallback = begin();
  request().reject(Object.assign(new Error('page unavailable'), {status: 404}));
  await new Promise(resolve => setImmediate(resolve));
  const legacyRequest = request();
  assert.ok(legacyRequest.legacy);
  assert.deepEqual(text(), ['durable'], 'partial text is removed while legacy authorization is pending');
  staleRequest.resolve(page([durable], preview('owner', 2)));
  apply(await stale);
  assert.deepEqual(text(), ['durable']);
  legacyRequest.resolve(page([{...durable, text: 'legacy result'}]));
  apply(await fallback);
  assert.deepEqual(text(), ['legacy result']);
});

async function fixture(t) {
  const {createRefreshNotice} = await ready;
  let at = 100_000, sequence = 0, latest;
  const timers = new Map(), page = new EventTarget(), browser = new EventTarget(); page.hidden = false;
  const notice = createRefreshNotice({document: page, window: browser, now: () => at,
    setTimeout: (fn, ms) => {const id = ++sequence; timers.set(id, {fn, at: at + ms}); return id;},
    clearTimeout: id => timers.delete(id), render: state => {latest = state;}});
  t.after(() => notice.destroy());
  return {notice, state: () => latest,
    pageEvent(name) {browser.dispatchEvent(new Event(name));},
    visible(value) {page.hidden = !value; page.dispatchEvent(new Event('visibilitychange'));},
    advance(ms) {
      const end = at + ms;
      for (;;) {
        const next = [...timers].sort((a,b) => a[1].at-b[1].at)[0];
        if (!next || next[1].at > end) break;
        at = next[1].at; timers.delete(next[0]); next[1].fn();
      }
      at = end;
    },
  };
}

test('initial loading is delayed and subsequent background refreshes keep values quiet', async t => {
  const f = await fixture(t); f.notice.begin(); f.advance(749);
  assert.equal(f.state().loading, false); f.advance(1); assert.equal(f.state().loading, true);
  f.notice.success(); f.notice.begin(); f.advance(60_000);
  assert.equal(f.state().loading, false); assert.equal(f.state().hasValue, true);
  f.notice.cancel();
});

test('persistent failures share one visible grace across retries and recover cleanly', async t => {
  const f = await fixture(t); f.notice.success(); f.notice.begin(); f.notice.failure(Error('offline'));
  f.advance(15_000); f.notice.begin(); f.notice.failure(Error('still offline'));
  f.advance(14_999); assert.equal(f.state().warning, false);
  f.advance(1); assert.equal(f.state().warning, true);
  f.notice.success(); assert.equal(f.state().warning, false);
});

test('hidden time does not count and returning to a tab starts a fresh warning grace', async t => {
  const f = await fixture(t); f.notice.failure(Error('offline')); f.advance(10_000);
  f.visible(false); f.advance(120_000); assert.equal(f.state().warning, false);
  f.visible(true); f.advance(29_999); assert.equal(f.state().warning, false);
  f.advance(1); assert.equal(f.state().warning, true);
});

test('manual loads use a short delay and manual/access failures appear immediately', async t => {
  const f = await fixture(t); f.notice.success(); f.notice.begin({manual:true});
  f.advance(249); assert.equal(f.state().loading, false); f.advance(1); assert.equal(f.state().loading, true);
  f.notice.failure(Error('manual failure')); assert.equal(f.state().warning, true);
  f.notice.success(); f.notice.begin(); f.notice.failure(Object.assign(Error('denied'), {status:403}));
  assert.equal(f.state().warning, true);
});

test('page restoration starts a fresh grace and destroyed notices stop publishing', async t => {
  const f = await fixture(t); f.notice.failure(Error('offline')); f.advance(20_000);
  f.pageEvent('pagehide'); f.advance(120_000); assert.equal(f.state().warning, false);
  f.pageEvent('pageshow'); f.advance(29_999); assert.equal(f.state().warning, false);
  f.advance(1); assert.equal(f.state().warning, true);
  const previous = f.state(); f.notice.destroy(); f.pageEvent('pageshow'); f.advance(60_000);
  assert.equal(f.state(), previous);
});

test('a retired mounted pending failure cannot retire successor success freshness', async () => {
  const source = fs.readFileSync(require.resolve('../conversation/assets/conversation.js'), 'utf8');
  const start = source.indexOf('  const schedulePending = () => {');
  const end = source.indexOf('  const scheduleQueue = () => {', start);
  assert(start >= 0 && end > start);
  let at = 100_000, failures = 0;
  const calls = [], timers = new Map();
  const context = {
    document:{hidden:false}, Date:{now:()=>at},
    setTimeout:(fn,ms)=>{const id = {}; timers.set(id,{fn,at:at+ms}); return id;},
    clearTimeout:id=>timers.delete(id),
    client:{pending:()=>new Promise((resolve,reject)=>calls.push({resolve,reject}))},
    pendingNotice:{begin(){},success(){},failure(){failures++;}},
    renderPrompts(){}, pendingStatusLabel:{},
  };
  // The real lane abort race normally settles catch before a resumed success.
  // Hold that settlement here to exercise the shipped catch's ownership guard.
  vm.runInNewContext(`
    const capabilities = {pending:true}, policy = {pendingMs:15000,pendingDeadlineMs:10000,retryInitialMs:2000,retryMaxMs:30000};
    const sync = {pendingInvalidationSupported:true}, currentThread = {threadId:"thread"};
    let destroyed = false, paused = false, pendingRead = null, pendingScope = null;
    let pendingRetryTimer = null, pendingDueTimer = null, pendingRerun = false;
    let pendingGeneration = 0, pendingLastRead = -Infinity, pendingRetryDelay = 2000;
    const laneRead = () => ({signal:{aborted:false},run:operation=>Promise.resolve().then(operation),finish(){}});
    ${source.slice(start,end)}
    globalThis.controls = {refreshPending,
      retire(){++pendingGeneration; pendingScope = null; pendingRead = null;},
      lastRead:()=>pendingLastRead};
  `, context);
  const settle = () => new Promise(resolve=>setImmediate(resolve));
  const initial = context.controls.refreshPending(); await settle();
  calls[0].resolve([]); await initial;
  assert.equal(context.controls.lastRead(), 100_000);
  at = 100_100;
  const retired = context.controls.refreshPending(true); await settle();
  context.controls.retire();
  at = 100_200;
  const successor = context.controls.refreshPending(true); await settle();
  calls[2].resolve([]); await successor;
  calls[1].reject(Object.assign(Error('retired unavailable'),{status:503})); await retired;
  assert.equal(context.controls.lastRead(), 100_200, 'retired catch must preserve successor successful freshness');
  assert.equal(failures, 0, 'retired catch cannot publish a failure notice');
  at = 102_100;
  void context.controls.refreshPending(); await settle();
  assert.equal(calls.length, 3, 'ordinary output still respects successor successful freshness');
  assert.deepEqual([...timers.values()].map(timer=>timer.at), [115_200]);
});
