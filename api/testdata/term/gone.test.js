// A credential refused while the page is open: a token taken out of the
// file and the daemon restarted, or a cookie its restart forgot. The page
// asks with it at most three times, once each: an upgrade, the event stream
// and a read (twice here, where the kit serves no stream), and then shows the
// sign-in: each try with a refused token is counted against this address,
// and ten of them lock everybody behind it out of signing in for an hour.
const kit = require(process.env.T + '/term/kit.js');
const { assert, byId } = kit;

const ID = 'aaaaaaaaaaaaaaaa';
const TERM = { id: ID, kind: 'account', label: 'x', cwd: '/w', started: new Date(kit.CLOCK).toISOString(),
  cols: 80, rows: 24, holder: null, viewers: [], offset: 0, ended: false, recording: false };

(async () => {
  const page = await kit.load({ signedIn: false, terminals: [TERM] });
  const { tp, nodes, sockets, fetches } = page;
  const settle = async () => { for (let i = 0; i < 4; i++) await page.settle(); };

  // refuse is what every read is answered with, 0 for the defaults.
  let refuse = 0;
  page.route('GET', '/', () => (refuse
    ? { status: refuse, doc: { error: refuse === 429 ? 'too many bad tokens; try again later' : 'invalid or missing bearer token' } }
    : undefined));

  const gated = () => nodes['#termshell'].hidden === true && !!byId(nodes['#gate'], 'signin_name');
  const lists = () => fetches.filter(f => f.method === 'GET' && f.path === '/v1/terminals').length;

  // signInBy signs in the way given, opens the session, and has it say hello.
  const signInBy = async how => {
    refuse = 0;
    if (how === 'token') {
      nodes['#token'].value = 'tok';
      await tp.connect();
    } else {
      await tp.signIn('driver', 'right', () => {});
    }
    await settle();
    assert(tp.schema && !nodes['#termshell'].hidden, how + ': signed in');
    await tp.termSelect(ID);
    await settle();
    const s = sockets[sockets.length - 1];
    assert(s && !s.closes.length, how + ': the session has a socket');
    s.open();
    s.feed({ type: 'hello', offset: 0, cols: 80, rows: 24, you: { name: 'token', role: 'control', conn: 'c1' }, viewers: [] });
    assert(tp.termStatus === 'live', how + ': and it is live');
    return s;
  };

  // gone revokes the credential, drops the socket as a restart does, and
  // lets every timer run twelve times over, a refused upgrade being only a
  // 1006 to a browser.
  const gone = async (how, status, wantState) => {
    const s0 = await signInBy(how);
    refuse = status;
    const fetched = fetches.length, socks = sockets.length;
    s0.close(1006);
    for (let i = 0; i < 12; i++) {
      page.fire();
      await settle();
      const s = sockets[sockets.length - 1];
      if (s !== s0 && !s.closes.length) s.close(1006);
      await settle();
    }
    const reads = fetches.slice(fetched).filter(f => f.method === 'GET').length;
    const upgrades = sockets.length - socks;
    assert(reads + upgrades <= 2, how + ' ' + status + ': the refused credential is asked with at most twice: ' +
      reads + ' reads ' + JSON.stringify(fetches.slice(fetched).map(f => f.path)) + ', ' + upgrades + ' upgrades');
    assert(tp.schema === null && tp.me === null && tp.token === '', how + ' ' + status + ': the page has signed itself out');
    let stored = 'unread';
    try { stored = sessionStorage.getItem('rota.token'); } catch {}
    assert(stored === null, how + ' ' + status + ': and forgotten the token: ' + stored);
    assert(gated(), how + ' ' + status + ': and shows the sign-in, not an empty list');
    assert(nodes['#state'].textContent === wantState, how + ' ' + status + ': the header says ' + nodes['#state'].textContent);
    assert(tp.termId === null && tp.terms.length === 0 && tp.termSock === null, how + ' ' + status + ': with nothing open');
    // And nothing more is asked, however long the tab stays open.
    const after = fetches.length, sockAfter = sockets.length;
    for (let i = 0; i < 6; i++) { page.fire(); await settle(); }
    assert(fetches.length === after && sockets.length === sockAfter,
      how + ' ' + status + ': and asks nothing more: ' + JSON.stringify(fetches.slice(after).map(f => f.path)));
    assert(page.timers.length === 0, how + ' ' + status + ': with no timer left: ' + JSON.stringify(page.timers.map(t => t.ms)));
  };

  await gone('token', 401, 'rejected');
  await gone('token', 429, 'blocked');
  // A cookie a restart forgot is no guess, but the page still has nobody
  // behind it: the sign-in, not "No terminals" and "reconnecting" for ever.
  await gone('cookie', 401, 'rejected');

  // The poll refusing first is the same: the socket's pending retry does
  // nothing once the page has signed out.
  {
    await signInBy('token');
    refuse = 401;
    const fetched = fetches.length, socks = sockets.length;
    page.fire();
    await settle();
    page.fire();
    await settle();
    assert(fetches.length - fetched <= 1 && sockets.length === socks && gated(),
      'a refused poll signs the page out at once: ' + (fetches.length - fetched) + ' ' + (sockets.length - socks));
  }

  // The description refused, as a link opened after the credential went.
  {
    await signInBy('token');
    await tp.termSelect(null);
    refuse = 401;
    const socks = sockets.length;
    await tp.termSelect(ID);
    await settle();
    assert(sockets.length === socks && gated(), 'a refused description opens no socket and shows the sign-in');
    page.fire(); await settle();
  }

  // A description that never comes, the network gone, is tried again as a
  // socket that dropped is, rather than left at connecting.
  {
    await signInBy('token');
    await tp.termSelect(null);
    let down = true;
    page.route('GET', '/v1/terminals/' + ID, () => { if (down) throw new TypeError('Failed to fetch'); });
    const socks = sockets.length;
    await tp.termSelect(ID);
    await settle();
    assert(tp.termStatus === 'reconnecting' && sockets.length === socks,
      'a description with no answer waits to try again: ' + tp.termStatus);
    down = false;
    page.fire();
    await settle();
    assert(sockets.length === socks + 1, 'and then attaches: ' + (sockets.length - socks));
    await tp.termSelect(null);
  }

  // A socket that closes before its hello, with a credential that is still
  // good, asks the list once and is then tried again as before.
  {
    const s0 = await signInBy('token');
    s0.close(1006);
    page.fire(); await settle();
    const s1 = sockets[sockets.length - 1];
    assert(s1 !== s0 && !s1.closes.length, 'a dropped socket is tried again');
    const before = lists(), socks = sockets.length;
    s1.close(1006);
    await settle();
    assert(lists() === before + 1 && sockets.length === socks, 'one that closed before its hello asks the list first: ' +
      (lists() - before));
    assert(tp.termStatus === 'reconnecting' && tp.schema, 'and, not refused, waits to try again: ' + tp.termStatus);
    const waiting = page.timers.filter(t => t.ms === 2000).length;
    assert(waiting === 1, 'after its back-off: ' + JSON.stringify(page.timers.map(t => t.ms)));
  }

  // One poll loop for each sign-in: a sign-out and a sign-in before the old
  // loop's timer has fired leave one loop, not two.
  {
    await tp.signOut();
    await tp.signIn('driver', 'right', () => {});
    await settle();
    await tp.signOut();
    await tp.signIn('driver', 'right', () => {});
    await settle();
    // Only the poll's own timers are run, round after round.
    const poll = () => {
      const due = page.timers.filter(t => t.ms === 10000);
      page.timers = page.timers.filter(t => t.ms !== 10000);
      for (const t of due) t.fn();
    };
    page.timers.splice(0, page.timers.length, ...page.timers.filter(t => t.ms === 10000));
    for (let i = 0; i < 2; i++) { poll(); await settle(); }
    const before = lists();
    poll();
    await settle();
    assert(lists() === before + 1, 'ten seconds ask for the list once: ' + (lists() - before));
    assert(page.timers.filter(t => t.ms === 10000).length === 1, 'and leave one poll waiting: ' +
      JSON.stringify(page.timers.map(t => t.ms)));
  }

  // A cookie's read refused after a sign-out and a sign-in with a cookie
  // again is the earlier sign-in's, and leaves the new one alone, though
  // both are asked with no token at all.
  {
    await tp.signOut();
    await tp.signIn('driver', 'right', () => {});
    await settle();
    let release = null, held = 0;
    page.route('GET', '/v1/terminals', path => {
      if (path !== '/v1/terminals' || !release) return undefined;
      const go = release;
      release = null;
      held++;
      return go.then(() => ({ status: 401, doc: { error: 'invalid or missing bearer token' } }));
    });
    let open;
    release = new Promise(r => { open = r; });
    const old = tp.refreshTerminals();
    await settle();
    assert(held === 1, 'the earlier read is on its way');
    await tp.signOut();
    await tp.signIn('driver', 'right', () => {});
    await settle();
    assert(tp.schema && !nodes['#termshell'].hidden, 'signed in again');
    open();
    await old;
    await settle();
    assert(tp.schema && tp.me && !nodes['#termshell'].hidden && !gated(),
      "the earlier sign-in's refusal leaves the new sign-in alone: " + nodes['#state'].textContent);
    // While a refusal for this sign-in still signs it out.
    refuse = 401;
    await tp.refreshTerminals();
    await settle();
    refuse = 0;
    assert(gated(), 'and one for this sign-in signs it out');
  }

  // A link to a session this server does not have, whose description did
  // not come the first time: the retry asks for the description again
  // before any socket, says there is no such session, and tries nothing
  // more.
  {
    await tp.signIn('driver', 'right', () => {});
    await settle();
    const NONE = 'bbbbbbbbbbbbbbbb';
    let down = true;
    page.route('GET', '/v1/terminals/' + NONE, () => { if (down) throw new TypeError('Failed to fetch'); });
    const socks = sockets.length;
    await tp.termSelect(NONE);
    await settle();
    assert(tp.termStatus === 'reconnecting' && sockets.length === socks, 'no description, it waits to try again: ' + tp.termStatus);
    down = false;
    const asked = fetches.length;
    page.fire();
    await settle();
    const described = fetches.slice(asked).filter(f => f.path === '/v1/terminals/' + NONE).length;
    assert(described === 1, 'the retry asks for the description: ' + JSON.stringify(fetches.slice(asked).map(f => f.path)));
    assert(sockets.length === socks, 'and opens no socket: ' + (sockets.length - socks));
    assert(tp.termStatus === 'stopped' && nodes['#tscreen'].textContent.includes('no session ' + NONE + ' on this server'),
      'it says there is no such session: ' + tp.termStatus + ' ' + nodes['#tscreen'].textContent);
    for (let i = 0; i < 4; i++) { page.fire(); await settle(); }
    assert(sockets.length === socks && fetches.slice(asked).filter(f => f.path.startsWith('/v1/terminals/' + NONE)).length === 1,
      'and tries nothing more: ' + JSON.stringify(fetches.slice(asked).map(f => f.path)));
    await tp.termSelect(null);
  }

  // The page loaded again while signed in, a description still on its way:
  // no socket until the description has answered, and then one.
  {
    await tp.signIn('driver', 'right', () => {});
    await settle();
    let release = null;
    page.route('GET', '/v1/terminals/' + ID, () => (release ? release.then(() => undefined) : undefined));
    let answer;
    release = new Promise(r => { answer = r; });
    const socks = sockets.length;
    const picked = tp.termSelect(ID);
    await settle();
    await tp.load();
    await settle();
    assert(sockets.length === socks, 'loaded again before the description, no socket is opened: ' + (sockets.length - socks));
    const go = release;
    release = null;
    answer();
    await go;
    await picked;
    await settle();
    assert(sockets.length === socks + 1, 'and once it answers, one is: ' + (sockets.length - socks));
    await tp.termSelect(null);
  }

  kit.ok();
})().catch(e => { console.error('FAILED:', e.stack); process.exit(1); });
