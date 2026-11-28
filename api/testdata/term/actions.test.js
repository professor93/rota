// Resume and Move: actions.js. What is offered for which session, the
// bodies a PATCH carries, the confirmation a move that costs something asks
// in the server's own sentence, what a refusal says, and how the page
// follows a session that moved under it; and how a resuming session is said.
const kit = require(process.env.T + '/term/kit.js');
const { assert, byId, findAll } = kit;

const CLOCK = kit.CLOCK;
const ago = ms => new Date(CLOCK - ms).toISOString();
const on1 = { id: 1, label: 'a@x', provider: 'claude' };
const base = { kind: 'account', cwd: '/src', started: ago(7200000), cols: 80, rows: 24, holder: null,
  viewers: [], offset: 0, recording: false, held: true, title: '', waiting_for: '', account: on1 };

// Stopped, interrupted, listed from its record: no screen to attach to.
const broke = Object.assign({}, base, { id: 'a000000000000001', name: 'broke', state: 'interrupted',
  status: 'stopped', attachable: false, reachable: false, ended: true, exit: -1, ended_at: ago(600000),
  resumable: true, conversation: 'c0ffee11-0000' });
// Stopped, ended, still held by the daemon: it can be attached to.
const done = Object.assign({}, base, { id: 'a000000000000002', name: 'done', state: 'ended',
  status: 'stopped', attachable: true, ended: true, exit: 0, ended_at: ago(300000),
  resumable: true, conversation: 'c0ffee22-0000' });
// Live, at work.
const work = Object.assign({}, base, { id: 'a000000000000003', name: 'work', state: 'live',
  status: 'running', attachable: true, reachable: true, ended: false, resumable: false,
  conversation: 'c0ffee33-0000', started: ago(60000) });
// A live codex session: nothing moves it.
const cdx = Object.assign({}, base, { id: 'a000000000000004', name: 'cdx', state: 'live',
  status: 'running', attachable: true, ended: false, resumable: false, conversation: 'x',
  account: { id: 2, label: 'c@x', provider: 'codex' } });
// A stopped session on its way back, and a live one moving in place.
const back = Object.assign({}, base, { id: 'a000000000000005', name: 'back', state: 'resuming',
  status: 'stopped', attachable: false, ended: true, exit: 0, ended_at: ago(900000),
  resumable: false, conversation: 'c0ffee55-0000' });
const going = Object.assign({}, base, { id: 'a000000000000006', name: 'going', state: 'resuming',
  status: 'stopped', attachable: true, ended: false, resumable: false, conversation: 'c0ffee66-0000',
  started: ago(30000) });

(async () => {
  const page = await kit.load({ terminals: [broke, done, work, cdx, back, going] });
  const { nodes, sockets, fakes } = page;
  const tp = page.tp;
  tp.accounts = [
    { id: 1, provider: 'claude', status: 'ok', name: 'one' },
    { id: 2, provider: 'codex', status: 'ok', name: 'two' },
    { id: 3, provider: 'claude', status: 'ok', name: 'three' },
    { id: 4, provider: 'claude', status: 'reauth', name: 'four' },
  ];
  const screen = () => nodes['#tscreen'];
  const panel = () => nodes['#tinfo'];
  const strip = () => nodes['#tstrip'];
  const patches = () => page.fetches.filter(f => f.method === 'PATCH');
  const open = async id => { await tp.termSelect(id); await page.settle(); };
  const lastSock = () => sockets[sockets.length - 1];
  const options = node => findAll(node, e => e.tagName === 'OPTION').map(e => e.attrs.value);
  let asked = [];
  let answer = true;
  globalThis.confirm = q => { asked.push(q); return answer; };

  // 1. What is offered. An interrupted session leads with Resume; Move lists
  //    the claude accounts but its own and one that needs signing in again.
  let acts = tp.termActions(broke);
  const resume = byId(acts, 'term_resume');
  assert(resume && resume.classList.contains('primary'), 'an interrupted session leads with Resume');
  assert(JSON.stringify(options(byId(acts, 'term_move_to'))) === '["3"]',
    'Move offers 3 and not 4, whose status is reauth, nor its own 1 or codex 2: ' + JSON.stringify(options(byId(acts, 'term_move_to'))));
  assert(byId(acts, 'term_move') && byId(acts, 'term_move_to').value === '3', 'with 3 chosen, and Move');
  acts = tp.termActions(done);
  assert(byId(acts, 'term_resume') && !byId(acts, 'term_resume').classList.contains('primary'),
    'an ended session offers Resume, plainly');
  acts = tp.termActions(work);
  assert(!byId(acts, 'term_resume') && byId(acts, 'term_move'), 'a live session moves and does not resume');
  assert(tp.termActions(cdx) === null, 'a codex session sees no Move');
  assert(tp.termActions(back) === null && tp.termActions(going) === null,
    'a session on its way somewhere is offered nothing more');
  assert(tp.termActions(Object.assign({}, broke, { resumable: false })) === null,
    'nor is a stopped one that cannot be resumed');
  // The server moves a live session only in place, so a live one it lists
  // from its record alone, made by another rota or not linked to, is
  // refused as running: it is not offered. Only one the daemon holds
  // carries waiting_for.
  assert(!byId(tp.termActions(Object.assign({}, work, { made_by: '1.5.0' })), 'term_move'),
    'a live session made by another rota is not offered Move');
  const unlinked = Object.assign({}, work, { reachable: false });
  delete unlinked.waiting_for;
  assert(tp.termActions(unlinked) === null, 'nor is a live one the daemon is not linked to');
  assert(byId(tp.termActions(Object.assign({}, work, { reachable: false })), 'term_move'),
    'while one it holds whose link is down for a moment is');
  tp.accounts = tp.accounts.filter(a => a.id !== 3);
  assert(!byId(tp.termActions(work), 'term_move'), 'with no other claude account to go to, there is no Move');
  tp.accounts = [{ id: 1, provider: 'claude', status: 'ok', name: 'one' }, { id: 2, provider: 'codex', status: 'ok', name: 'two' },
    { id: 3, provider: 'claude', status: 'ok', name: 'three' }, { id: 4, provider: 'claude', status: 'reauth', name: 'four' },
    { id: 5, provider: 'claude', name: 'five' }];

  // A watcher sees neither control.
  const me = tp.me;
  tp.me = Object.assign({}, me, { role: 'watch' });
  assert(tp.termActions(broke) === null && tp.termActions(work) === null, 'a watcher sees neither control');
  tp.me = me;

  // 2. Resume, from a session with no screen: 120×40, and attached again.
  page.route('PATCH', '/v1/terminals/' + broke.id, () => {
    Object.assign(broke, { state: 'live', status: 'running', attachable: true, ended: false, resumable: false });
    return { status: 200, doc: broke };
  });
  await open(broke.id);
  assert(byId(screen(), 'term_resume'), 'a session with no screen has Resume on it');
  let before = sockets.length;
  byId(screen(), 'term_resume').dispatch('click');
  // While it is out both controls are disabled, and only Resume says it is
  // under way; a second click sends nothing.
  assert(byId(screen(), 'term_resume').disabled && byId(screen(), 'term_resume').textContent === 'Resuming…' &&
    byId(screen(), 'term_move').disabled && byId(screen(), 'term_move').textContent === 'Move',
    'a resume under way: ' + byId(screen(), 'term_resume').textContent + ' ' + byId(screen(), 'term_move').textContent);
  byId(screen(), 'term_resume').dispatch('click');
  tp.termResume(broke.id);
  tp.termMove(broke.id, 3);
  await page.settle(); await page.settle();
  assert(patches().length === 1, 'one PATCH, however often it was clicked: ' + patches().length);
  assert(JSON.stringify(patches()[0].body) === '{"resume":true,"cols":120,"rows":40}',
    'with no emulator a resume asks for 120×40: ' + JSON.stringify(patches()[0].body));
  assert(sockets.length === before + 1 && tp.termId === broke.id && tp.termStatus !== 'stopped',
    'and the page attaches to it again: ' + (sockets.length - before) + ' ' + tp.termStatus);

  // Resume from a session on screen asks for this window's size at 13 px,
  // whatever it is drawn at.
  page.route('PATCH', '/v1/terminals/' + done.id, () => ({ status: 200, doc: Object.assign({}, done,
    { state: 'live', ended: false, resumable: false }) }));
  await open(done.id);
  let sock = lastSock(); sock.open();
  sock.feed({ type: 'hello', id: done.id, kind: 'account', cols: 80, rows: 24, offset: 0, holder: null,
    holder_conn: null, you: { name: 'driver', role: 'control', conn: 'c-1' }, viewers: [] });
  sock.feed({ type: 'exit', code: 0 });
  tp.termSetFont(10);
  before = sockets.length;
  byId(panel(), 'term_resume').dispatch('click');
  await page.settle(); await page.settle();
  assert(JSON.stringify(patches()[1].body) === '{"resume":true,"cols":96,"rows":30}',
    'a resume asks for what fits at 13 px: ' + JSON.stringify(patches()[1].body));
  assert(sockets.length === before + 1, 'and attaches again');

  // 3. A refusal says the server's sentence, which stays text.
  const said = '<b>session old</b> is being resumed or moved already; wait for that to finish';
  const broke2 = Object.assign({}, broke, { id: 'a000000000000007', name: 'old', state: 'interrupted', ended: true,
    attachable: false, resumable: true });
  page.terminals.push(broke2);
  page.route('PATCH', '/v1/terminals/' + broke2.id, () => ({ status: 409, doc: { error: said, reason: 'moving' } }));
  await open(broke2.id);
  byId(screen(), 'term_resume').dispatch('click');
  await page.settle(); await page.settle();
  assert(tp.termNote === said && strip().textContent.includes(said), 'a 409 shows its sentence: ' + tp.termNote);
  assert(byId(screen(), 'term_resume') && !byId(screen(), 'term_resume').disabled, 'and Resume can be pressed again');

  // A move refused for any reason but confirm asks nothing, and says why.
  let n = patches().length;
  asked = [];
  byId(screen(), 'term_move').dispatch('click');
  await page.settle(); await page.settle();
  assert(!asked.length && patches().length === n + 1 && tp.termNote === said,
    'a move answered 409 moving is said, not asked: ' + JSON.stringify(asked) + ' ' + (patches().length - n) + ' ' + tp.termNote);

  // A session opened while a change of another is out has its controls
  // disabled only until that change is answered, and the page stays on it.
  const sa = Object.assign({}, broke2, { id: 'a000000000000008', name: 'sa', conversation: 'c0ffee88-0000' });
  const sb = Object.assign({}, broke2, { id: 'a000000000000009', name: 'sb', conversation: 'c0ffee99-0000' });
  page.terminals.push(sa, sb);
  let release = null;
  page.route('PATCH', '/v1/terminals/' + sa.id, () => new Promise(ok => { release = ok; }));
  await tp.refreshTerminals();
  await open(sa.id);
  byId(screen(), 'term_resume').dispatch('click');
  await page.settle();
  await open(sb.id);
  assert(tp.termId === sb.id && byId(screen(), 'term_resume').disabled && byId(screen(), 'term_move').disabled,
    'while the change of another is out, this session\'s controls are disabled');
  before = sockets.length;
  release({ status: 200, doc: Object.assign(sa, { state: 'live', status: 'running', ended: false, attachable: true, resumable: false }) });
  await page.settle(); await page.settle();
  assert(tp.termId === sb.id && sockets.length === before, 'once it is answered the page stays on the session opened meanwhile');
  assert(!byId(screen(), 'term_resume').disabled && !byId(screen(), 'term_move').disabled,
    'and that session\'s controls can be pressed again');
  await open(broke2.id);

  // 4. A stopped session's move between accounts of one organization costs
  //    nothing: no confirmation, a stopped session's size, and attached again.
  n = patches().length;
  page.route('PATCH', '/v1/terminals/' + broke2.id, (p, b) => (b && b.account === 5
    ? { status: 200, doc: Object.assign(broke2, { state: 'live', status: 'running', ended: false, attachable: true,
      resumable: false, account: { id: 5, label: 'five', provider: 'claude' } }) } : undefined));
  asked = [];
  const to = byId(screen(), 'term_move_to');
  to.value = '5'; to.dispatch('change');
  tp.renderTermInfo(); tp.termStopped();
  assert(byId(screen(), 'term_move_to').value === '5', 'the choice survives a redraw');
  before = sockets.length;
  byId(screen(), 'term_move').dispatch('click');
  await page.settle(); await page.settle();
  assert(JSON.stringify(patches()[n].body) === '{"account":5,"cols":120,"rows":40}' && patches().length === n + 1,
    'a move sends the account: ' + JSON.stringify(patches().slice(n).map(f => f.body)));
  assert(!asked.length, 'a move that costs nothing asks nothing: ' + JSON.stringify(asked));
  assert(sockets.length === before + 1, 'and the page attaches again');

  // 5. A live session's move asks in the server's words; no sends nothing more.
  const sentence = 'Move work to #3 three? Its CLI is stopped and starts again there on the same conversation; whatever it is doing in this turn is lost.';
  page.route('PATCH', '/v1/terminals/' + work.id, (p, b) => (b && b.confirm
    ? { status: 200, doc: Object.assign(work, { account: { id: 3, label: 'three', provider: 'claude' } }) }
    : { status: 409, doc: { error: sentence, reason: 'confirm', warnings: ['turn'] } }));
  await open(work.id);
  sock = lastSock(); sock.open();
  sock.feed({ type: 'hello', id: work.id, kind: 'account', cols: 80, rows: 24, offset: 0, holder: null,
    holder_conn: null, you: { name: 'driver', role: 'control', conn: 'c-1' }, viewers: [] });
  n = patches().length; asked = []; answer = false;
  byId(panel(), 'term_move').dispatch('click');
  await page.settle(); await page.settle();
  assert(asked.length === 1 && asked[0] === sentence, 'a live move asks in the server\'s own sentence: ' + JSON.stringify(asked));
  assert(patches().length === n + 1 && !patches()[n].body.confirm, 'and a no sends nothing more: ' +
    JSON.stringify(patches().slice(n).map(f => f.body)));
  answer = true; asked = [];
  before = sockets.length;
  const view = tp.termView;
  byId(panel(), 'term_move').dispatch('click');
  await page.settle(); await page.settle();
  assert(JSON.stringify(patches()[patches().length - 1].body) === '{"account":3,"confirm":true}',
    'a yes sends it again with confirm: ' + JSON.stringify(patches()[patches().length - 1].body));
  assert(sockets.length === before && tp.termSock === sock && !sock.closes.length && tp.termView === view,
    'a page attached to a live session that moved stays attached');

  // The moved frame: the panel says the new account, and the screen waits
  // for its repaint.
  const writes = view.writes.length;
  const fetched = page.fetches.length;
  // The session moves on to account 1 again, as the frame says, before the
  // listing has caught up.
  sock.feed({ type: 'moved', account: { id: 1, label: '<i>one</i>', provider: 'claude' } });
  assert(tp.termInfo.account.id === 1, 'moved says the account it is on now');
  assert(panel().textContent.includes('#1 <i>one</i>'), 'and the panel says it, as text: ' + panel().textContent);
  await page.settle();
  assert(page.fetches.slice(fetched).some(f => f.method === 'GET' && f.path === '/v1/terminals'), 'and the list is asked again');
  assert(view.writes.length === writes && !view.disposed && tp.termView === view, 'the screen is left for the repaint');
  tp.termInfo.account = { id: 1, label: 'one', provider: 'claude' };
  sock.feed({ type: 'moved', account: { id: '3', label: 'three', provider: 'claude' } });
  assert(tp.termInfo.account.id === 1, 'a moved frame whose account has no numeric id changes nothing');
  await page.settle();

  // A live move's 504, 502 and 503 are said as the server words them.
  for (const [code, words] of [[504, 'the move is still under way; the session list shows how it ends'],
    [502, 'session work was stopped, but could not be started on #3 three: its CLI did not let go of the session in time; r resumes it where it was'],
    [503, 'this server is stopping; session work moved and goes on running, for the next rota daemon']]) {
    page.route('PATCH', '/v1/terminals/' + work.id, (p, b) => (b && b.confirm
      ? { status: code, doc: { error: words } } : { status: 409, doc: { error: sentence, reason: 'confirm', warnings: ['turn'] } }));
    tp.termNote = '';
    byId(panel(), 'term_move').dispatch('click');
    await page.settle(); await page.settle();
    assert(tp.termNote === words, code + ' is said as the server says it: ' + tp.termNote);
  }
  // A PATCH whose answer never comes is said, and sent once.
  n = patches().length;
  page.route('PATCH', '/v1/terminals/' + work.id, () => { throw new Error('the network went'); });
  tp.termNote = '';
  byId(panel(), 'term_move').dispatch('click');
  await page.settle(); await page.settle();
  assert(patches().length === n + 1 && tp.termNote === 'no answer came; the session list shows what became of it',
    'a lost answer is said: ' + tp.termNote);
  assert(byId(panel(), 'term_move') && !byId(panel(), 'term_move').disabled, 'and Move can be asked again');

  // 6. A resuming session is said so, in the group its ended puts it in.
  assert(tp.termEnding(back) === 'resuming', 'a session on its way back ended as resuming: ' + tp.termEnding(back));
  assert(tp.termWhyNot(back) === 'this session is being resumed',
    'and its screen says so as the server refuses an attach to it: ' + tp.termWhyNot(back));
  assert(tp.termStatusOf(back).word === 'resuming' && tp.termStatusOf(back).key === 'stopped',
    'and is stopped until it runs: ' + JSON.stringify(tp.termStatusOf(back)));
  assert(tp.termStatusOf(going).word === 'resuming' && tp.termStatusOf(going).key !== 'stopped',
    'a live move is live: ' + JSON.stringify(tp.termStatusOf(going)));
  await tp.refreshTerminals();
  const list = nodes['#tlist'];
  const row = id => findAll(list, e => e.attrs && e.attrs['data-id'] === id)[0];
  const kids = list.children;
  const stoppedAt = kids.findIndex(e => e.attrs && e.attrs.id === 'term_stopped');
  assert(kids.indexOf(row(going.id)) < stoppedAt && kids.indexOf(row(back.id)) > stoppedAt,
    'the list keeps a live move under Live and a stopped resume under Stopped');
  assert(row(back.id).textContent.includes('resuming') && !row(back.id).textContent.includes('ago'),
    'a resuming row says resuming, with no age of its last life: ' + row(back.id).textContent);
  assert(row(going.id).textContent.includes('resuming'), 'and a live move says it too: ' + row(going.id).textContent);

  kit.ok();
})().catch(e => { console.error('FAILED:', e.stack); process.exit(1); });
