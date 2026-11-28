"use strict";

/* The server's event stream, which keeps the list live between polls.
 *
 * GET /v1/events is read with fetch rather than EventSource, which can set
 * no header: a bearer token goes in one, as on every other request, and
 * never in the URL. A session starting, ending, wanting its person or
 * gaining a viewer asks for the list again, at most once in each
 * TERM_EVENTS_GAP. The poll goes on beside it unchanged, so a server with no
 * stream, or a stream that has dropped, is a list on the poll alone.
 *
 * The stream is held only while the page is shown. A browser speaking
 * HTTP/1.1, as it does to a loopback or a tunnel, keeps six connections to
 * a server, and six tabs each holding a stream would leave none for
 * anything else. A hidden page closes its stream and asks for the list
 * every TERM_EVENTS_HIDDEN instead, so the count of the sessions that need
 * you in its title stays true; shown again, it opens the stream and asks
 * for the list once.
 */

const TERM_EVENTS_GAP = 500;      // ms: the most often an event refreshes the list
const TERM_EVENTS_HIDDEN = 30000; // ms: how often a hidden page asks for the list
const TERM_EVENTS_MAX = 64 << 10; // the most a frame may hold before its blank line

let termEvAbort = null;  // the open stream's AbortController; there is never a second
let termEvWith = "";     // the token it was opened with, "" for the cookie
let termEvGen = 0;       // the sign-in it was opened in (signInGen)
let termEvRun = 1;       // which following is current, across awaits and timers
let termEvTries = 0;     // drops since the last stream that said anything
let termEvMissed = false; // a stream dropped, so events may have gone unheard
let termEvDue = 0;       // the run a refresh is already due for, 0 for none
let termEvOff = false;   // the server has no stream: not asked again for this page's life
let termEvRefused = null; // the token a 401, 403 or 429 was for ("" the cookie), null for none
let termEvSlow = 0;      // the run a hidden page's slow poll is for, 0 for none
let termEvHeard = false; // visibilitychange is listened for

const termEvHidden = () => !!(typeof document !== "undefined" && document && document.hidden);
// termEvRefusal is an answer saying the credential it was asked with is not
// taken, as core's termRefusal says for every read.
const termEvRefusal = termRefusal;

// termEvents starts following the stream, unless it is followed already: a
// second sign-in on one page opens no second stream, only a new one when the
// credential it was opened with is not this page's any more. A hidden page
// polls slowly instead, and a credential the stream refused is not tried on
// it again.
function termEvents() {
  if (!schema) return;
  termEvListen();
  if (termEvHidden()) {
    if (termEvAbort) termEvClose();
    termEvSlowPoll();
    return;
  }
  if (termEvOff || termEvRefused === token) return;
  if (termEvAbort && termEvWith === token) return;
  if (termEvAbort) termEvClose();
  termEvOpen(termEvRun);
}

// termEventsStop stops following it, for a sign-out: as termEvClose, and the
// next sign-in may try the stream again whatever it refused before.
function termEventsStop() {
  termEvClose();
  termEvRefused = null;
}

// termEvClose aborts the stream, and no retry, refresh or slow poll already
// waiting does anything.
function termEvClose() {
  termEvRun++;
  termEvDue = 0; termEvTries = 0; termEvMissed = false;
  const c = termEvAbort;
  termEvAbort = null;
  if (c) { try { c.abort(); } catch {} }
}

// termEvListen listens for the page being hidden and shown, once.
function termEvListen() {
  if (termEvHeard) return;
  termEvHeard = true;
  try { document.addEventListener("visibilitychange", termEvShown); } catch {}
}

// termEvShown is the page hidden or shown: hidden, its stream is closed and
// the list is asked for every TERM_EVENTS_HIDDEN; shown, the stream opens
// again and the list is asked for once, for what was not heard meanwhile.
function termEvShown() {
  if (!schema) return;
  termEvClose();
  if (termEvHidden()) { termEvSlowPoll(); return; }
  termEvents();
  termEvRefresh(termEvRun);
}

// termEvSlowPoll asks for the list every TERM_EVENTS_HIDDEN while the page
// is hidden and this run is current, and never twice over. Nobody is looking
// to sign in again, so a credential refused, by the stream or by this poll,
// is never asked with by it: each try would count against this address.
function termEvSlowPoll() {
  if (termEvSlow === termEvRun || termEvRefused === token) return;
  const run = termEvSlow = termEvRun;
  const tick = () => termLater(async () => {
    if (run !== termEvRun || !schema || !termEvHidden()) return;
    const used = token;
    let r = null;
    try { r = await refreshTerminals(); } catch {}
    // A refusal that signed the page out has ended this run, and what it
    // refused is forgotten with it: a cookie is "" for the next sign-in too.
    if (run !== termEvRun) return;
    if (r && termEvRefusal(r.status)) { termEvRefused = used; return; }
    tick();
  }, TERM_EVENTS_HIDDEN);
  tick();
}

// termEvOpen opens one stream for run and reads it until it ends.
async function termEvOpen(run) {
  if (run !== termEvRun || termEvOff || termEvAbort || !schema || termEvHidden()) return;
  const ctl = new AbortController();
  termEvAbort = ctl;
  termEvWith = token;
  termEvGen = signInGen;
  const live = () => termEvAbort === ctl;
  let r;
  try {
    r = await fetch("/v1/events", { headers: token ? { authorization: "Bearer " + token } : {},
      credentials: "same-origin", signal: ctl.signal });
  } catch { termEvDrop(ctl, run); return; }
  if (!live()) return;
  // A server that never had the route, or has it for something else, will
  // not have it in a minute either; nor will a body that cannot be read as
  // it comes, or one that is not a stream at all.
  const type = (r.headers && r.headers.get && r.headers.get("content-type")) || "";
  if (r.status === 404 || r.status === 405 ||
      (r.ok && (!r.body || typeof r.body.getReader !== "function" || !/^text\/event-stream/i.test(type)))) {
    termEvOff = true;
    termEvAbort = null;
    try { ctl.abort(); } catch {}
    return;
  }
  // A credential the server does not take will not be taken in a minute
  // either, and each try would be counted against this address: the
  // stream is left until another credential, or another sign-in, and the
  // page signs itself out, as termGone does for any read.
  if (termEvRefusal(r.status)) {
    termEvRefused = termEvWith;
    termEvAbort = null;
    try { ctl.abort(); } catch {}
    termGone(r, termEvGen);
    return;
  }
  if (!r.ok) { termEvDrop(ctl, run); return; }
  // What happened while there was no stream was not heard, so the list is
  // asked for once now rather than at the next poll.
  if (termEvMissed) { termEvMissed = false; termEvRefresh(run); }
  // buf is what has come since the last blank line, its line ends made \n;
  // only each new chunk is made so, and searched from where buf ended.
  let buf = "", cr = false;
  try {
    const reader = r.body.getReader();
    const dec = new TextDecoder();
    for (;;) {
      const { done, value } = await reader.read();
      if (!live()) return;
      if (done) break;
      let text = dec.decode(value, { stream: true });
      // A carriage return ends its line at once, and the line feed of a CRLF
      // split after it, at the start of the next chunk, is no line of its own.
      if (cr && text.startsWith("\n")) text = text.slice(1);
      if (text) cr = text.endsWith("\r");
      let from = Math.max(0, buf.length - 1);
      buf += text.replace(/\r\n?/g, "\n");
      let at;
      while ((at = buf.indexOf("\n\n", from)) >= 0) {
        termEvFrame(buf.slice(0, at), run);
        buf = buf.slice(at + 2);
        from = 0;
      }
      if (buf.length > TERM_EVENTS_MAX) break; // not an event: drop it and start again
    }
  } catch {}
  termEvDrop(ctl, run);
}

// termEvDrop is the stream ctl ended for any reason but being stopped: it is
// opened again after 1, 2, 4, 8 and then every 15 s.
function termEvDrop(ctl, run) {
  if (termEvAbort !== ctl) return; // stopped, or replaced: nothing to retry
  termEvAbort = null;
  try { ctl.abort(); } catch {}
  if (run !== termEvRun) return;
  termEvMissed = true;
  const wait = TERM_BACKOFF[Math.min(termEvTries, TERM_BACKOFF.length - 1)];
  termEvTries++;
  termLater(() => termEvOpen(run), wait * 1000);
}

// termEvFrame is one frame of the stream, its blank line taken off. A frame
// that says anything at all, an event or the heartbeat, is a stream that
// works, and the next drop is waited on from 1 s again; the retry: line the
// stream opens with is not enough, since a server that is stopping says it
// and nothing more.
function termEvFrame(frame, run) {
  const data = [];
  let said = false;
  for (const line of frame.split("\n")) {
    if (line.startsWith(":")) { said = true; continue; }
    if (line === "data" || line.startsWith("data:")) {
      const v = line.slice(5);
      data.push(v.startsWith(" ") ? v.slice(1) : v);
    }
  }
  if (data.length) said = true;
  if (said) termEvTries = 0;
  if (!data.length) return;
  let e = null;
  try { e = JSON.parse(data.join("\n")); } catch { return; }
  if (e && typeof e === "object") termEvEvent(e, run);
}

// termEvEvent is one event: one about a session or its viewers refreshes the
// list.
function termEvEvent(e, run) {
  const t = typeof e.type === "string" ? e.type : "";
  if (t.startsWith("session.") || t.startsWith("viewer.")) termEvRefresh(run);
}

// termEvRefresh asks for the list once TERM_EVENTS_GAP from now, and an
// event before then is in that same refresh.
function termEvRefresh(run) {
  if (run !== termEvRun || termEvDue === run) return;
  termEvDue = run;
  termLater(() => {
    if (termEvDue !== run) return;
    termEvDue = 0;
    if (run !== termEvRun || !schema) return;
    refreshTerminals().catch(() => {});
  }, TERM_EVENTS_GAP);
}
