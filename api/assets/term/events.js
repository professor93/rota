"use strict";

/* The server's event stream, which keeps the list live between polls.
 *
 * GET /v1/events is read with fetch rather than EventSource, which can set
 * no header: a bearer token goes in one, as on every other request, and
 * never in the URL. A session starting, ending, wanting its person or
 * gaining a viewer asks for the list again, at most once in each
 * TERM_EVENTS_GAP. The poll goes on beside it unchanged, so a server with no
 * stream, or a stream that has dropped, is a list on the poll alone.
 */

const TERM_EVENTS_GAP = 500;      // ms: the most often an event refreshes the list
const TERM_EVENTS_MAX = 64 << 10; // the server's own bound on one event

let termEvAbort = null;  // the open stream's AbortController; there is never a second
let termEvWith = "";     // the token it was opened with, "" for the cookie
let termEvRun = 1;       // which following is current, across awaits and timers
let termEvTries = 0;     // drops since the last stream that said anything
let termEvMissed = false; // a stream dropped, so events may have gone unheard
let termEvDue = 0;       // the run a refresh is already due for, 0 for none
let termEvOff = false;   // the server has no stream: not asked again for this page's life

// termEvents starts following the stream, unless it is followed already: a
// second sign-in on one page opens no second stream, only a new one when the
// credential it was opened with is not this page's any more.
function termEvents() {
  if (termEvOff || !schema) return;
  if (termEvAbort && termEvWith === token) return;
  if (termEvAbort) termEventsStop();
  termEvOpen(termEvRun);
}

// termEventsStop stops following it: the stream is aborted, and no retry
// or refresh already waiting does anything.
function termEventsStop() {
  termEvRun++;
  termEvDue = 0; termEvTries = 0; termEvMissed = false;
  const c = termEvAbort;
  termEvAbort = null;
  if (c) { try { c.abort(); } catch {} }
}

// termEvOpen opens one stream for run and reads it until it ends.
async function termEvOpen(run) {
  if (run !== termEvRun || termEvOff || termEvAbort || !schema) return;
  const ctl = new AbortController();
  termEvAbort = ctl;
  termEvWith = token;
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
  if (!r.ok) { termEvDrop(ctl, run); return; }
  // What happened while there was no stream was not heard, so the list is
  // asked for once now rather than at the next poll.
  if (termEvMissed) { termEvMissed = false; termEvRefresh(run); }
  let buf = "";
  try {
    const reader = r.body.getReader();
    const dec = new TextDecoder();
    for (;;) {
      const { done, value } = await reader.read();
      if (!live()) return;
      if (done) break;
      let text = buf + dec.decode(value, { stream: true });
      // A carriage return at the end may be half of a CRLF.
      const half = text.endsWith("\r");
      if (half) text = text.slice(0, -1);
      text = text.replace(/\r\n?/g, "\n");
      let at;
      while ((at = text.indexOf("\n\n")) >= 0) {
        const frame = text.slice(0, at);
        text = text.slice(at + 2);
        termEvFrame(frame, run);
      }
      buf = half ? text + "\r" : text;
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
