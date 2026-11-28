// New's Remote Control. The server takes it over the control socket alone,
// so New shows it where the TUI's New does, for a claude account or the
// rotation's choice, disabled, with the one line that says where it is
// started; never for codex, grok or a plain shell; and never sends it. The
// fixture's accounts are 1 claude, 2 codex, 3 claude and 4 claude (dead).
const kit = require(process.env.T + '/term/kit.js');
const { assert, byId } = kit;

(async () => {
  const page = await kit.load({ signedIn: true, role: 'control' });
  const { nodes, tp } = page;
  const posted = [];
  page.route('POST', '/v1/terminals', (path, body) => { if (path === '/v1/terminals') posted.push(body || {}); });
  tp.accounts = tp.accounts.concat([{ id: 9, provider: 'grok', email: 'g@x' }]);
  tp.schema = Object.assign({}, tp.schema, { shell: true });

  const form = () => {
    tp.termOpenNew = true; tp.renderTerm();
    const f = {};
    for (const k of ['account', 'args', 'shell', 'start', 'rc', 'rc_help', 'rc_row']) f[k] = byId(nodes['#tlist'], 'nt_' + k);
    return f;
  };
  const choose = (f, id) => { f.account.value = id; f.account.dispatch('change'); };
  const shown = f => !f.rc_row.hidden && f.rc_row.style.display !== 'none';
  const line = id => 'Remote Control starts only from this machine: rota run ' + (id ? id + ' ' : '') +
    "--detach --remote-control, or n in rota's Sessions tab.";
  const start = async f => {
    const n = posted.length;
    f.start.dispatch('click', { target: f.start });
    await page.settle(); await page.settle();
    assert(posted.length === n + 1, 'Start posts one terminal');
    return posted[posted.length - 1];
  };

  let f = form();
  assert(f.rc && f.rc_help && f.rc_row && f.shell, 'New has a Remote Control row and a plain shell');
  assert(f.rc_row.textContent.includes('Remote Control'), 'the row is called Remote Control: ' + f.rc_row.textContent);

  // The rotation's choice: shown, disabled, and started with no id.
  assert(shown(f) && f.rc.disabled && !f.rc.checked, "the rotation's choice shows it, disabled");
  assert(f.rc_help.textContent === line(''), "with where it is started: " + f.rc_help.textContent);

  // A claude account: shown, disabled, and started with its id.
  for (const id of ['1', '3']) {
    choose(f, id);
    assert(shown(f) && f.rc.disabled, 'claude account ' + id + ' shows it, disabled');
    assert(f.rc_help.textContent === line(id), 'with its own id: ' + f.rc_help.textContent);
  }

  // Codex, grok and a plain shell: hidden.
  choose(f, '2');
  assert(!shown(f), 'a codex account hides it');
  choose(f, '9');
  assert(!shown(f), 'a grok account hides it');
  choose(f, '1');
  f.shell.checked = true; f.shell.dispatch('change');
  assert(!shown(f), 'a plain shell hides it');
  f.shell.checked = false; f.shell.dispatch('change');
  assert(shown(f), 'and turning the shell off shows it again');
  choose(f, '');
  assert(shown(f), "as does the rotation's choice after another account");

  // Even forced on, it is never sent: not as remote_control, nor as an
  // argument.
  const bodies = [];
  for (const id of ['', '1', '3', '2']) {
    f = form(); choose(f, id);
    f.rc.checked = true; f.rc.dispatch('change');
    bodies.push(await start(f));
  }
  f = form(); choose(f, '1'); f.args.value = '--model opus';
  bodies.push(await start(f));
  for (const b of bodies) {
    assert(!('remote_control' in b), 'New sends no remote_control: ' + JSON.stringify(b));
    for (const a of b.args || []) assert(!/remote-control|^--rc$/.test(a), 'nor an argument asking for it: ' + JSON.stringify(b));
  }
  assert(JSON.stringify(bodies[4].args) === '["--model","opus"]', 'the arguments are as typed: ' + JSON.stringify(bodies[4]));

  kit.ok();
})().catch(e => { console.error('FAILED:', e.stack); process.exit(1); });
