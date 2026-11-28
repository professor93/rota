// New's Remote Control. It is shown where the TUI's New shows it, for a
// claude account or the rotation's choice, and never for codex, grok or a
// plain shell. Where the server takes it from here (the schema's
// remote_control, which terminal.remote_control turns on) it is a toggle
// with an optional name, sending remote_control: true or the name. Where it
// does not, it is off for good, with the one line that says where it is
// started and how the file lets it start here, and nothing about it is ever
// sent. The fixture's accounts are 1 claude, 2 codex, 3 claude and 4 claude
// (dead).
const kit = require(process.env.T + '/term/kit.js');
const { assert, byId } = kit;

(async () => {
  const page = await kit.load({ signedIn: true, role: 'control' });
  const { nodes, tp } = page;
  const posted = [];
  page.route('POST', '/v1/terminals', (path, body) => { if (path === '/v1/terminals') posted.push(body || {}); });
  tp.accounts = tp.accounts.concat([{ id: 9, provider: 'grok', email: 'g@x' }]);
  const base = tp.schema;
  assert(base.remote_control !== true, "the fixture's server does not take Remote Control from here");

  const form = () => {
    tp.termOpenNew = true; tp.renderTerm();
    const f = {};
    for (const k of ['account', 'args', 'shell', 'start', 'rc', 'rc_help', 'rc_row', 'rc_name', 'rc_field']) f[k] = byId(nodes['#tlist'], 'nt_' + k);
    return f;
  };
  const choose = (f, id) => { f.account.value = id; f.account.dispatch('change'); };
  const toggle = (f, on) => { f.rc.checked = on; f.rc.dispatch('change'); };
  const shown = f => !f.rc_row.hidden && f.rc_row.style.display !== 'none';
  // gone is hidden both ways: .toggle is display:flex, so hidden alone shows it.
  const gone = f => f.rc_row.hidden && f.rc_row.style.display === 'none';
  const line = id => 'Remote Control starts only from this machine: rota run ' + (id ? id + ' ' : '') +
    "--detach --remote-control, or n in rota's Sessions tab. To start it here, set remote_control = true under [terminal] in server.toml.";
  const ON = "Claude Code's Remote Control, so the session can be driven from claude.ai; the account's remote control setting is turned on first.";
  const start = async f => {
    const n = posted.length;
    f.start.dispatch('click', { target: f.start });
    await page.settle(); await page.settle();
    assert(posted.length === n + 1, 'Start posts one terminal');
    return posted[posted.length - 1];
  };
  // hiddenFor is the same for either server: codex, grok and a plain shell
  // hide it, and turning the shell off shows it again.
  const hiddenFor = (f, how) => {
    choose(f, '2');
    assert(gone(f), how + ': a codex account hides it');
    choose(f, '9');
    assert(gone(f), how + ': a grok account hides it');
    choose(f, '1');
    f.shell.checked = true; f.shell.dispatch('change');
    assert(gone(f), how + ': a plain shell hides it');
    f.shell.checked = false; f.shell.dispatch('change');
    assert(shown(f), how + ': and turning the shell off shows it again');
  };

  /* ---- off: the server takes it over its control socket alone ---- */
  tp.schema = Object.assign({}, base, { shell: true, remote_control: false });
  let f = form();
  assert(f.rc && f.rc_help && f.rc_row && f.shell, 'New has a Remote Control row and a plain shell');
  assert(f.rc_row.textContent.includes('Remote Control'), 'the row is called Remote Control: ' + f.rc_row.textContent);
  assert(!f.rc_name && !f.rc_field, 'off, there is no name to give it');
  assert(shown(f) && f.rc.disabled && !f.rc.checked, "off, the rotation's choice shows it, disabled");
  assert(f.rc_help.textContent === line(''), 'with where it is started and how to start it here: ' + f.rc_help.textContent);
  for (const id of ['1', '3']) {
    choose(f, id);
    assert(shown(f) && f.rc.disabled, 'off, claude account ' + id + ' shows it, disabled');
    assert(f.rc_help.textContent === line(id), 'with its own id: ' + f.rc_help.textContent);
  }
  hiddenFor(f, 'off');
  // Even forced on, it is never sent: not as remote_control, nor as an
  // argument.
  const offBodies = [];
  for (const id of ['', '1', '3', '2']) {
    f = form(); choose(f, id);
    // Checked without a change event, so only the send's own condition keeps it out.
    f.rc.checked = true;
    offBodies.push(await start(f));
  }
  f = form(); choose(f, '1'); f.args.value = '--model opus';
  offBodies.push(await start(f));
  for (const b of offBodies) {
    assert(!('remote_control' in b), 'off, New sends no remote_control: ' + JSON.stringify(b));
    for (const a of b.args || []) assert(!/remote-control|^--rc$/.test(a), 'nor an argument asking for it: ' + JSON.stringify(b));
  }
  assert(JSON.stringify(offBodies[4].args) === '["--model","opus"]', 'the arguments are as typed: ' + JSON.stringify(offBodies[4]));

  /* ---- on: terminal.remote_control = true ---- */
  tp.schema = Object.assign({}, base, { shell: true, remote_control: true });
  f = form();
  assert(f.rc_name && f.rc_field, 'on, there is a name to give it');
  assert(shown(f) && !f.rc.disabled && !f.rc.checked, "on, the rotation's choice offers it, off until turned on");
  assert(f.rc_help.textContent === ON, 'and says what it does: ' + f.rc_help.textContent);
  assert(f.rc_field.hidden && f.rc_name.disabled, 'the name waits until it is turned on');
  toggle(f, true);
  assert(!f.rc_field.hidden && !f.rc_name.disabled, 'and is offered once it is');
  hiddenFor(f, 'on');

  // Turned on, it is remote_control: true, or the name given, for the
  // rotation's choice or a claude account; and nothing among the arguments.
  f = form(); choose(f, ''); toggle(f, true);
  let b = await start(f);
  assert(b.remote_control === true && !('account' in b) && !('args' in b), "on, the rotation's choice sends remote_control true: " + JSON.stringify(b));
  f = form(); choose(f, '3'); toggle(f, true); f.rc_name.value = '  laptop  ';
  b = await start(f);
  assert(b.remote_control === 'laptop' && b.account === 3, 'a name given is sent as remote_control: ' + JSON.stringify(b));
  f = form(); choose(f, '1'); toggle(f, true); f.rc_name.value = '   ';
  b = await start(f);
  assert(b.remote_control === true, 'a blank name is true: ' + JSON.stringify(b));
  // Off, or no longer on offer, nothing is sent.
  f = form(); choose(f, '1');
  b = await start(f);
  assert(!('remote_control' in b), 'on but not turned on, none is sent: ' + JSON.stringify(b));
  f = form(); choose(f, '1'); toggle(f, true); f.rc_name.value = 'x';
  choose(f, '2');
  assert(!f.rc.checked && f.rc_field.hidden, 'moving to codex turns it off');
  b = await start(f);
  assert(!('remote_control' in b) && b.account === 2, 'and a codex account is started without it: ' + JSON.stringify(b));
  f = form(); choose(f, '1'); toggle(f, true);
  f.shell.checked = true; f.shell.dispatch('change');
  b = await start(f);
  assert(b.kind === 'shell' && !('remote_control' in b), 'nor is a plain shell: ' + JSON.stringify(b));

  kit.ok();
})().catch(e => { console.error('FAILED:', e.stack); process.exit(1); });
