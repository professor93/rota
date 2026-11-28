// The list follows the server's events: GET /v1/events read as it comes,
// a session's or a viewer's event refreshing the list at most once in
// 500 ms, a dropped stream opened again after 1, 2, 4, 8 and then 15 s, a
// server without the stream never asked again, and signing out ending it.
const kit = require(process.env.T + '/term/kit.js');
const { assert } = kit;

const TOKEN = 'tok-secret-0123456789';
const enc = new TextEncoder();

(async () => {
  const page = await kit.load({ signedIn: false });
  const { tp, fetches } = page;
  const settle = async () => { for (let i = 0; i < 4; i++) await page.settle(); };

  // The stream: each GET /v1/events is a body of its own, fed by the test.
  // answer says what the next one is answered with.
  const streams = [];
  let answer = { status: 200, type: 'text/event-stream; charset=utf-8' };
  const kitFetch = globalThis.fetch;
  globalThis.fetch = async (path, init = {}) => {
    if (!String(path).startsWith('/v1/events')) return kitFetch(path, init);
    fetches.push({ method: init.method || 'GET', path, body: undefined });
    const s = { path, init, queue: [], waiting: null, ended: false, failed: null, reads: 0 };
    streams.push(s);
    const deliver = () => {
      if (!s.waiting) return;
      const w = s.waiting;
      if (s.failed) { s.waiting = null; w.reject(s.failed); }
      else if (s.queue.length) { s.waiting = null; w.resolve({ done: false, value: s.queue.shift() }); }
      else if (s.ended) { s.waiting = null; w.resolve({ done: true, value: undefined }); }
    };
    s.push = chunk => { s.queue.push(typeof chunk === 'string' ? enc.encode(chunk) : chunk); deliver(); };
    s.end = () => { s.ended = true; deliver(); };
    s.fail = err => { s.failed = err; deliver(); };
    if (init.signal) init.signal.addEventListener('abort', () => s.fail(Object.assign(new Error('aborted'), { name: 'AbortError' })));
    if (answer.throws) throw new TypeError('Failed to fetch');
    const { status, type } = answer;
    return {
      ok: status >= 200 && status < 300, status,
      headers: { get: k => (String(k).toLowerCase() === 'content-type' ? type : null) },
      body: { getReader: () => ({
        read: () => { s.reads++; return new Promise((resolve, reject) => { s.waiting = { resolve, reject }; deliver(); }); },
        cancel: async () => {}, releaseLock() {},
      }) },
      text: async () => '',
    };
  };

  // fire runs the timers set for ms, and only those: the poll's ten seconds
  // are left alone, so a refresh counted here is the events' own.
  const fire = ms => {
    const due = [];
    for (let i = page.timers.length - 1; i >= 0; i--) if (page.timers[i].ms === ms) due.unshift(...page.timers.splice(i, 1));
    for (const t of due) t.fn();
    return due.length;
  };
  const due = ms => page.timers.filter(t => t.ms === ms).length;
  const lists = () => fetches.filter(f => f.method === 'GET' && f.path === '/v1/terminals').length;
  const open = () => streams.filter(s => !(s.init.signal && s.init.signal.aborted) && !s.ended);
  const last = () => streams[streams.length - 1];
  const frame = (type, extra = {}) => 'id: 7\nevent: ' + type + '\ndata: ' + JSON.stringify(Object.assign({ id: 7, type }, extra)) + '\n\n';
  // The page being hidden and shown. dom.js listens for nothing on the
  // document, so this does, before the page first asks to.
  const docListeners = {};
  document.addEventListener = (type, fn) => { (docListeners[type] = docListeners[type] || []).push(fn); };
  const show = async hidden => {
    document.hidden = hidden;
    for (const fn of docListeners.visibilitychange || []) fn();
    await settle();
  };
  const timers = () => JSON.stringify(page.timers.map(t => t.ms));

  // A token goes in a header, and never in the URL.
  page.nodes['#token'].value = TOKEN;
  await tp.connect();
  await settle();
  assert(streams.length === 1, 'signing in opens one stream: ' + streams.length);
  let s = last();
  assert(s.path === '/v1/events', 'it is GET /v1/events and nothing else: ' + s.path);
  assert(s.init.headers && s.init.headers.authorization === 'Bearer ' + TOKEN, 'the token is in the authorization header');
  assert(s.init.credentials === 'same-origin' && s.init.signal, 'with the cookie, and a signal to abort it by');
  assert(!fetches.some(f => String(f.path).includes(TOKEN)), 'no URL the page asked for carries the token');
  assert(s.reads === 1, 'and it is being read');

  // Never two streams: the page coming back, or asking again, opens none.
  tp.termEvents();
  await tp.load();
  await settle();
  assert(streams.length === 1 && open().length === 1, 'asking again opens no second stream: ' + streams.length);

  // Two session.started events within 500 ms make one refresh, 500 ms on.
  let before = lists();
  s.push(frame('session.started', { session: 'a' }));
  s.push(frame('session.started', { session: 'b' }));
  await settle();
  assert(lists() === before, 'an event asks for nothing at once');
  assert(due(500) === 1, 'two events make one refresh, due in 500 ms: ' + due(500));
  fire(500);
  await settle();
  assert(lists() === before + 1, 'which asks for the list once: ' + (lists() - before));
  // The next one is a refresh of its own; a viewer's too; an account's none.
  s.push(frame('account.threshold', { reason: 'up' }));
  s.push(': ping\n\n');
  s.push('retry: 3000\n\n');
  await settle();
  assert(due(500) === 0, 'an account event, a heartbeat or a retry line refreshes nothing');
  s.push(frame('viewer.joined', { viewer: 'alice' }));
  await settle();
  assert(due(500) === 1, 'a viewer event refreshes the list');
  fire(500);
  await settle();
  assert(lists() === before + 2, 'once more: ' + (lists() - before));
  for (const t of ['session.ended', 'session.attention', 'session.quiet', 'viewer.left']) {
    s.push(frame(t));
    await settle();
    assert(due(500) === 1, t + ' refreshes the list');
    fire(500);
  }
  // Something that is not an event is not one.
  s.push('data: {not json\n\n');
  s.push('data: "session.started"\n\n');
  s.push('event: session.started\n\n');
  await settle();
  assert(due(500) === 0, 'a frame that is no event object refreshes nothing');

  // An event split across chunks, in the middle of its JSON, of a
  // character, of its CRLF and of its blank line, is read once: the LF
  // after a CR that ended a chunk is no line of its own.
  const heard = [];
  const realEvent = tp.termEvEvent;
  tp.termEvEvent = (e, run) => { heard.push(e); return realEvent(e, run); };
  const whole = enc.encode('id: 8\r\nevent: session.ended\r\ndata: {"id":8,"type":"session.ended","name":"café","exit":0}\r\n\r\n');
  const at = whole.indexOf(0xc3); // the first byte of é
  const cuts = [0, 20, whole.indexOf(0x3a, 40) + 3, at + 1, whole.length - 3, whole.length - 1, whole.length];
  for (let i = 1; i < cuts.length; i++) {
    s.push(whole.slice(cuts[i - 1], cuts[i]));
    await settle();
    if (i < cuts.length - 2) assert(heard.length === 0, 'half an event is not one yet (after chunk ' + i + ')');
    if (i === cuts.length - 2) assert(heard.length === 1, 'the CR of its blank line ends it, before the LF comes: ' + heard.length);
  }
  assert(heard.length === 1, 'the event is read once: ' + heard.length);
  assert(heard[0].name === 'café' && heard[0].type === 'session.ended' && heard[0].exit === 0,
    'and whole, its character too: ' + JSON.stringify(heard[0]));
  assert(due(500) === 1, 'and refreshes the list');
  fire(500);
  // A chunk that ends a long event and carries two short ones whole is
  // three events, each read once.
  heard.length = 0;
  s.push('data: {"type":"account.reset","name":"' + 'z'.repeat(300));
  await settle();
  s.push('"}\n\n' + frame('viewer.left') + frame('session.quiet'));
  await settle();
  assert(JSON.stringify(heard.map(e => e.type)) === '["account.reset","viewer.left","session.quiet"]',
    'one chunk after a long one is every event in it, once: ' + JSON.stringify(heard.map(e => e.type)));
  fire(500);
  // A line ended by a lone CR, the CR at the end of one chunk and the next
  // line's CR at the start of another, is a line end each.
  heard.length = 0;
  s.push('data: {"type":"session.ended"}\r');
  await settle();
  s.push('\rdata: {"type":"viewer.joined"}\r\r');
  await settle();
  assert(JSON.stringify(heard.map(e => e.type)) === '["session.ended","viewer.joined"]',
    'lone CRs split across chunks end their lines: ' + JSON.stringify(heard.map(e => e.type)));
  fire(500);
  // A CRLF between two data lines of one event, split after its CR, with an
  // empty chunk between, is one line end: one event, its data joined.
  heard.length = 0;
  s.push('data: {"type":\r');
  await settle();
  s.push(new Uint8Array(0));
  await settle();
  s.push('\ndata: "session.started"}\r\n\r\n');
  await settle();
  assert(JSON.stringify(heard.map(e => e.type)) === '["session.started"]',
    'a CRLF split after its CR is one line end: ' + JSON.stringify(heard.map(e => e.type)));
  fire(500);
  tp.termEvEvent = realEvent;

  // A drop retries after 1 s, then 2, 4, 8 and then 15; a stream that
  // says anything starts it again from 1.
  s.end();
  await settle();
  assert(open().length === 0 && due(1000) === 1, 'a dropped stream is opened again in 1 s: ' + JSON.stringify(page.timers.map(t => t.ms)));
  assert(streams.length === 1, 'and not before');
  before = lists();
  fire(1000);
  await settle();
  assert(streams.length === 2 && open().length === 1, 'after 1 s it is open again: ' + streams.length);
  assert(last().init.headers.authorization === 'Bearer ' + TOKEN, 'with the token in its header');
  assert(due(500) === 1, 'and what it missed is asked for once');
  fire(500);
  await settle();
  assert(lists() === before + 1, 'by one refresh');
  for (const wait of [2000, 4000, 8000, 15000, 15000]) {
    const n = streams.length;
    if (wait === 4000) last().fail(new TypeError('network error')); else last().end();
    await settle();
    assert(due(wait) === 1 && open().length === 0, 'the next drop waits ' + wait + ' ms: ' + JSON.stringify(page.timers.map(t => t.ms)));
    fire(wait);
    fire(500);
    await settle();
    assert(streams.length === n + 1 && open().length === 1, 'then opens one stream');
  }
  // A fetch that fails outright is a drop too; then a heartbeat resets it.
  answer = { throws: true };
  last().end();
  await settle();
  assert(due(15000) === 1, 'a drop at the longest wait waits 15 s');
  fire(15000);
  await settle();
  answer = { status: 200, type: 'text/event-stream' };
  assert(due(15000) === 1 && open().length === 0, 'a fetch that fails is a drop: ' + JSON.stringify(page.timers.map(t => t.ms)));
  fire(15000);
  fire(500);
  await settle();
  last().push(': ping\n\n');
  await settle();
  last().end();
  await settle();
  assert(due(1000) === 1, 'a stream that said something waits 1 s after it drops: ' + JSON.stringify(page.timers.map(t => t.ms)));
  // A refusal that is not 404 or 405 is retried.
  answer = { status: 503, type: 'application/json' };
  fire(1000);
  await settle();
  assert(due(2000) === 1 && open().length === 0, 'a 503 is retried: ' + JSON.stringify(page.timers.map(t => t.ms)));
  answer = { status: 200, type: 'text/event-stream' };
  fire(2000);
  fire(500);
  await settle();
  assert(open().length === 1, 'and opens');
  // A stream opened while a retry waits is the only one: the retry, when
  // it comes, opens none.
  last().push(': ping\n\n');
  last().end();
  await settle();
  assert(due(1000) === 1 && open().length === 0, 'a drop waits 1 s');
  tp.termEvents();
  await settle();
  assert(open().length === 1, 'asked for before then, the stream opens at once');
  const opened = streams.length;
  fire(1000);
  fire(500);
  await settle();
  assert(streams.length === opened && open().length === 1, 'and the retry opens no second one: ' + (streams.length - opened));

  // Signing out aborts it, and nothing waiting does anything after.
  s = last();
  s.push(frame('session.started'));
  await settle();
  assert(due(500) === 1, 'a refresh is due');
  before = lists();
  const n = streams.length;
  await tp.signOut();
  await settle();
  assert(s.init.signal.aborted, 'signing out aborts the stream');
  assert(open().length === 0 && due(1000) === 0, 'and it is not opened again: ' + JSON.stringify(page.timers.map(t => t.ms)));
  fire(500);
  page.fire();
  await settle();
  assert(lists() === before && streams.length === n, 'nor is the list asked for');

  // Signed in again by a cookie: a stream with no authorization header.
  await tp.signIn('driver', 'right', () => {});
  await settle();
  s = last();
  assert(streams.length === n + 1 && open().length === 1, 'signing in again opens one stream');
  assert(!s.init.headers.authorization && s.init.credentials === 'same-origin', 'a cookie sign-in sends no header: ' + JSON.stringify(s.init.headers));
  // A refresh left waiting by the last sign-in is not this one's: when it
  // comes it does nothing, and leaves this one's refresh due.
  s.push(frame('session.started'));
  await settle();
  await tp.signOut();
  await tp.signIn('driver', 'right', () => {});
  await settle();
  s = last();
  s.push(frame('session.started'));
  await settle();
  assert(due(500) === 2, 'the old refresh is waiting, and the new sign-in has its own: ' + JSON.stringify(page.timers.map(t => t.ms)));
  const stale = page.timers.findIndex(t => t.ms === 500);
  const oldRefresh = page.timers.splice(stale, 1)[0];
  before = lists();
  oldRefresh.fn();
  await settle();
  assert(lists() === before, 'the old one, firing, asks for nothing');
  s.push(frame('session.ended'));
  await settle();
  assert(due(500) === 1 && lists() === before, 'and the new one is still the one due: ' + JSON.stringify(page.timers.map(t => t.ms)));
  fire(500);
  await settle();
  assert(lists() === before + 1, 'which asks for the list once');

  // A token on a page signed in by a cookie is a new credential, and a new
  // stream: the old one is aborted first.
  page.nodes['#token'].value = TOKEN;
  await tp.connect();
  await settle();
  assert(s.init.signal.aborted && open().length === 1 && last().init.headers.authorization === 'Bearer ' + TOKEN,
    'a new credential replaces the stream, never adds one');

  // More than 64 KiB with no blank line is no event: the stream is dropped
  // and opened again, and one that only ever says that is not reset.
  s = last();
  s.push(': ping\n\n');
  s.push('data: {"type":"session.started","name":"');
  for (let i = 0; i < 5; i++) s.push('x'.repeat(16 << 10));
  await settle();
  assert(s.init.signal.aborted && open().length === 0 && due(1000) === 1, 'more than 64 KiB before a blank line drops the stream: ' + timers());
  fire(1000);
  await settle();
  fire(500);
  await settle();
  s = last();
  assert(open().length === 1 && s.reads >= 1, 'which opens again in 1 s');
  s.push('data: ' + 'y'.repeat(70 << 10));
  await settle();
  assert(s.init.signal.aborted && due(2000) === 1, 'and dropped again, waits 2 s: ' + timers());
  fire(2000);
  await settle();
  fire(500);
  await settle();
  assert(open().length === 1 && due(500) === 0, 'and opens: ' + timers());

  // The stream is held only while the page is shown. Hidden, it is closed,
  // a retry waiting does nothing, and the list is asked for every 30 s.
  assert((docListeners.visibilitychange || []).length === 1, 'visibilitychange is listened for once, over every sign-in');
  last().push(': ping\n\n');
  last().end();
  await settle();
  assert(due(1000) === 1, 'a retry waits');
  let hiddenAt = streams.length;
  await show(true);
  fire(1000);
  await settle();
  assert(streams.length === hiddenAt && open().length === 0, 'hidden, the retry opens nothing: ' + (streams.length - hiddenAt));
  assert(due(30000) === 1, 'and the list is polled every 30 s: ' + timers());
  before = lists();
  fire(30000);
  await settle();
  assert(lists() === before + 1 && due(30000) === 1, 'once each 30 s: ' + (lists() - before) + ' ' + timers());
  await tp.load();
  tp.termEvents();
  await settle();
  assert(streams.length === hiddenAt && due(30000) === 1, 'asking again while hidden opens nothing, nor polls twice over: ' + timers());
  // Shown, the stream opens and the list is asked for once.
  before = lists();
  await show(false);
  assert(streams.length === hiddenAt + 1 && open().length === 1, 'shown, one stream opens: ' + (streams.length - hiddenAt));
  assert(due(500) === 1, 'and one refresh is due: ' + timers());
  fire(500);
  fire(30000);
  await settle();
  assert(lists() === before + 1 && due(30000) === 0, 'one, and the slow poll has stopped: ' + (lists() - before) + ' ' + timers());
  // Hidden with the stream open: it is aborted, and nothing opens it again.
  s = last();
  s.push(frame('session.started'));
  await settle();
  await show(true);
  assert(s.init.signal.aborted && open().length === 0 && due(1000) === 0, 'hidden, an open stream is aborted: ' + timers());
  before = lists();
  fire(500);
  await settle();
  assert(lists() === before, 'and a refresh it had due does nothing');
  hiddenAt = streams.length;
  await show(true);
  before = lists();
  fire(30000);
  await settle();
  assert(lists() === before + 1 && due(30000) === 1, 'hidden twice is one slow poll: ' + (lists() - before) + ' ' + timers());
  // Signed in while hidden: no stream, only the slow poll, until shown.
  await tp.signOut();
  fire(30000);
  await settle();
  assert(due(30000) === 0, 'signing out ends the slow poll: ' + timers());
  await tp.signIn('driver', 'right', () => {});
  await settle();
  assert(streams.length === hiddenAt && open().length === 0 && due(30000) === 1, 'a page signed in hidden opens no stream: ' + timers());
  await show(false);
  fire(500);
  fire(30000);
  await settle();
  assert(streams.length === hiddenAt + 1 && open().length === 1 && due(30000) === 0, 'and opens one when shown: ' + timers());
  // A page asked to follow while hidden, its hiding not yet heard, closes
  // the stream it has.
  s = last();
  document.hidden = true;
  tp.termEvents();
  await settle();
  assert(s.init.signal.aborted && open().length === 0 && due(30000) === 1, 'hidden, asking to follow closes the stream: ' + timers());
  await show(false);
  fire(500);
  fire(30000);
  await settle();
  assert(open().length === 1, 'and shown, it opens');

  // A 401 or a 403 is not retried for that credential: a revoked token is
  // not tried again, by a drop, a retry or being shown, until another
  // credential or another sign-in.
  for (const status of [401, 403, 429]) {
    answer = { status, type: 'application/json' };
    page.nodes['#token'].value = TOKEN + status;
    await tp.connect();
    await settle();
    let k = streams.length;
    assert(last().init.headers.authorization === 'Bearer ' + TOKEN + status && open().length === 0 && due(1000) === 0,
      'a ' + status + ' is not retried: ' + timers());
    assert(tp.schema === null && tp.token === '' && page.nodes['#termshell'].hidden,
      'and the page signs itself out, to the sign-in: ' + status);
    answer = { status: 200, type: 'text/event-stream' };
    tp.termEvents();
    const asked = lists();
    await show(true);
    fire(30000);
    await settle();
    fire(30000);
    await settle();
    assert(lists() === asked && due(30000) === 0, 'hidden, the list is never asked for with a token the stream refused: ' + (lists() - asked) + ' ' + timers());
    await show(false);
    fire(500);
    page.fire();
    await settle();
    assert(streams.length === k && open().length === 0, 'nor the stream asked for again with that token: ' + (streams.length - k));
    page.nodes['#token'].value = TOKEN;
    await tp.connect();
    await settle();
    assert(streams.length === k + 1 && open().length === 1 && last().init.headers.authorization === 'Bearer ' + TOKEN,
      'another token opens one stream');
  }
  answer = { status: 401, type: 'application/json' };
  await tp.signOut();
  await tp.signIn('driver', 'right', () => {});
  await settle();
  let k401 = streams.length;
  assert(open().length === 0 && due(1000) === 0, 'a cookie the stream refuses is not retried: ' + timers());
  answer = { status: 200, type: 'text/event-stream' };
  tp.termEvents();
  await settle();
  assert(streams.length === k401, 'nor asked for again');
  await tp.signOut();
  await tp.signIn('driver', 'right', () => {});
  await settle();
  assert(streams.length === k401 + 1 && open().length === 1, 'and another sign-in opens one stream');

  // The hidden page's own poll refused: it stops, and neither it nor the
  // stream asks with that credential again until another sign-in.
  let listRefuse = 0;
  page.route('GET', '/v1/terminals', path => (listRefuse && path === '/v1/terminals'
    ? { status: listRefuse, doc: { error: 'invalid or missing bearer token' } } : undefined));
  for (const status of [401, 403, 429]) {
    await tp.signOut();
    await tp.signIn('driver', 'right', () => {});
    await settle();
    assert(open().length === 1, 'signed in, the stream is open');
    await show(true);
    listRefuse = status;
    before = lists();
    fire(30000);
    await settle();
    assert(lists() === before + 1 && due(30000) === 0, 'a hidden page whose list is refused ' + status + ' stops asking: ' + timers());
    fire(30000);
    await settle();
    assert(lists() === before + 1, 'and asks nothing more');
    listRefuse = 0;
    const k = streams.length;
    await show(false);
    fire(500);
    await settle();
    assert(streams.length === k && open().length === 0, 'shown, no stream is asked for with that credential: ' + (streams.length - k));
  }
  // Signed out by it, a page signed in again from the sign-in, with a cookie
  // again, follows the stream: the cookie refused before is "" as the new
  // one is, and is not taken for it.
  {
    await tp.signOut();
    await tp.signIn('driver', 'right', () => {});
    await settle();
    await show(true);
    listRefuse = 401;
    fire(30000);
    await settle();
    listRefuse = 0;
    assert(tp.schema === null && page.nodes['#termshell'].hidden, 'a hidden page whose cookie its list refused is signed out');
    await show(false);
    const k = streams.length;
    await tp.signIn('driver', 'right', () => {});
    await settle();
    assert(streams.length === k + 1 && open().length === 1, 'signed in again, it follows the stream: ' + (streams.length - k));
  }
  await tp.signOut();
  await tp.signIn('driver', 'right', () => {});
  await settle();
  assert(open().length === 1, 'another sign-in opens the stream');
  await show(true);
  before = lists();
  fire(30000);
  await settle();
  assert(lists() === before + 1 && due(30000) === 1, 'and hidden, the list is polled again: ' + timers());
  await show(false);
  fire(500);
  fire(30000);
  await settle();

  // A 404 stops it for the page's life.
  await tp.signOut();
  answer = { status: 404, type: 'application/json' };
  await tp.signIn('driver', 'right', () => {});
  await settle();
  const after404 = streams.length;
  assert(open().length === 0 && due(1000) === 0, 'a 404 is not retried: ' + JSON.stringify(page.timers.map(t => t.ms)));
  answer = { status: 200, type: 'text/event-stream' };
  await tp.signOut();
  await tp.signIn('driver', 'right', () => {});
  await settle();
  assert(streams.length === after404, 'nor asked for again, even after another sign-in');
  // And a 405, and an answer that is not a stream, the same.
  for (const a of [{ status: 405, type: 'application/json' }, { status: 200, type: 'text/html' }]) {
    tp.termEvOff = false;
    await tp.signOut();
    answer = a;
    await tp.signIn('driver', 'right', () => {});
    await settle();
    const k = streams.length;
    assert(open().length === 0 && due(1000) === 0 && tp.termEvOff, JSON.stringify(a) + ' stops it');
    answer = { status: 200, type: 'text/event-stream' };
    tp.termEvents();
    await settle();
    assert(streams.length === k, 'for good');
  }

  // The poll is as it was: every ten seconds.
  assert(page.timers.some(t => t.ms === 10000), 'the list is still polled');

  kit.ok();
})().catch(e => { console.error('FAILED:', e.stack); process.exit(1); });
