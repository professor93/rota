"use strict";

/* What can be done to a held session beyond looking at it: resuming a
 * stopped one on its conversation, and moving a claude one to another
 * claude account. Both are PATCH /v1/terminals/{id}, and this file is the
 * only code that names its bodies.
 */

// termActing is the session a change of this page's is out for, and
// termActingWhat which change, "resume" or "move", so a second click while
// the first is unanswered does nothing.
let termActing = null;
let termActingWhat = "";
// termMoveChoice is the account Move was last pointed at, for one session,
// so a redraw from a poll or a frame does not put the choice back.
let termMoveChoice = null;   // {id, account}

// termMoveTargets are the claude accounts the session d could move to: every
// one but its own that does not need signing in again.
function termMoveTargets(d) {
  return (accounts || []).filter(a => a.provider === "claude" && a.id !== d.account.id && a.status !== "reauth");
}

// termCanMove: a held claude session on a conversation rota knows, neither
// on its way somewhere already nor one the server would refuse to move for
// what it is — live and this rota's, or stopped and resumable.
function termCanMove(d) {
  if (!d.held || !d.account || d.account.provider !== "claude" || !d.conversation) return false;
  if (d.state === "resuming") return false;
  return d.ended ? !!d.resumable : !d.made_by;
}

// termActions is the controls for the session d describes, or null: Resume,
// leading for an interrupted session, and Move, with the accounts it could
// go to. A watcher is offered neither.
function termActions(d) {
  if (!d || watching()) return null;
  const busy = termActing !== null;
  const kids = [];
  if (d.resumable) {
    kids.push(el("button", { class: "btn" + (d.state === "interrupted" ? " primary" : ""), id: "term_resume",
      text: termActing === d.id && termActingWhat === "resume" ? "Resuming…" : "Resume", disabled: busy,
      title: "start it again on its conversation, at this window's size",
      onclick: () => termResume(d.id) }));
  }
  const targets = termCanMove(d) ? termMoveTargets(d) : [];
  if (targets.length) {
    const kept = termMoveChoice && termMoveChoice.id === d.id &&
      targets.find(a => a.id === termMoveChoice.account);
    const chosen = kept || targets[0];
    const to = el("select", { class: "ctl", id: "term_move_to", "aria-label": "the account to move it to",
      disabled: busy,
      onchange: () => { termMoveChoice = { id: d.id, account: Number(to.value) }; } },
      targets.map(a => el("option", { value: String(a.id), text: termAccountName(a), selected: a === chosen })));
    to.value = String(chosen.id);
    kids.push(to);
    kids.push(el("button", { class: "btn", id: "term_move", text: termActing === d.id && termActingWhat === "move" ? "Moving…" : "Move",
      disabled: busy, title: "go on with this conversation on another claude account",
      onclick: () => termMove(d.id, Number(to.value)) }));
  }
  if (!kids.length) return null;
  return el("span", { class: "termacts", style: "display:inline-flex;flex-wrap:wrap;gap:6px;margin-left:6px" }, kids);
}

// termResumeSize is the size a resume asks for: what this window fits at
// 13 px, as Fit would make it, else the server's own 120×40. Spec section
// 13: Resume starts at the requester's size.
function termResumeSize() {
  if (!termView) return { cols: 120, rows: 40 };
  termSetFont(TERM_FONT);
  const p = termPropose();
  termScale();
  return p ? { cols: p.cols, rows: p.rows } : { cols: 120, rows: 40 };
}

// termChange sends one change of the session id and says what came of it:
// the answer, or null when none came. One whose answer was lost is never
// sent again by the page: the list is asked what became of it instead.
async function termChange(id, body) {
  let r = null;
  try { r = await api("PATCH", "/v1/terminals/" + encodeURIComponent(id), body); }
  catch {
    termSay("no answer came; the session list shows what became of it");
    refreshTerminals().catch(() => {});
  }
  return r;
}

// termRefused says a refusal in the server's own words.
function termRefused(r, fallback) {
  termSay((r && r.doc && typeof r.doc.error === "string" && r.doc.error) || fallback);
}

// termAgain shows the session id as it is now, once a change of it has been
// made: a page with no socket on it attaches again, from the top, and one
// still attached, as through a live move, stays attached and is told the
// rest by its frames. A page that has opened another meanwhile stays there.
async function termAgain(id, attached) {
  if (termId !== id) { refreshTerminals(); return; }
  if (attached && termSock && termEnded === null) { await refreshTerminals(); return; }
  await termSelect(null);
  await termSelect(id);
  refreshTerminals();
}

// termActOn runs one change of the session id, and none while another is
// out: its controls are drawn disabled meanwhile, wherever they are.
async function termActOn(id, what, fn) {
  if (termActing !== null) return;
  termActing = id; termActingWhat = what;
  termNote = "";
  renderTermInfo(); if (termStatus === "stopped") termStopped();
  try { await fn(); }
  finally {
    termActing = null; termActingWhat = "";
    if (termId === id) { renderTermInfo(); if (termStatus === "stopped") termStopped(); }
  }
}

// termResume starts the stopped session id again under its own id.
async function termResume(id) {
  await termActOn(id, "resume", async () => {
    const size = termResumeSize();
    const r = await termChange(id, { resume: true, cols: size.cols, rows: size.rows });
    if (!r) return;
    if (!r.ok) { termRefused(r, "the session was not resumed"); refreshTerminals(); return; }
    await termAgain(id, false);
  });
}

// termMove moves the session id to the account given. A move that costs
// something is answered 409 confirm, in a sentence that says what; it is
// asked in that sentence, and made only on a yes, with confirm.
async function termMove(id, account) {
  if (!account) return;
  await termActOn(id, "move", async () => {
    const attached = termId === id && !!termSock && termEnded === null;
    let r = await termChange(id, { account });
    if (!r) return;
    if (r.status === 409 && r.doc && r.doc.reason === "confirm") {
      const d = terms.find(t => t.id === id) || termInfo || { id };
      const ask = typeof r.doc.error === "string" && r.doc.error ? r.doc.error
        : `Move ${termName(d)} to #${account}? Its CLI is stopped and the conversation goes on under #${account}; whatever it is doing in this turn is lost.`;
      if (!confirm(ask)) return;
      r = await termChange(id, { account, confirm: true });
      if (!r) return;
    }
    if (!r.ok) { termRefused(r, "the session was not moved"); refreshTerminals(); return; }
    if (termMoveChoice && termMoveChoice.id === id) termMoveChoice = null;
    await termAgain(id, attached);
  });
}
