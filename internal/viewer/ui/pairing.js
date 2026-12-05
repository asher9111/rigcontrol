// Pure helpers for easy pairing (spec 7.2): no DOM, no fetch; tested with node.

// formatCode shows a 6-digit pairing code as "482 913".
export function formatCode(code) {
  const c = String(code ?? '').replace(/\s+/g, '');
  return /^\d{6}$/.test(c) ? c.slice(0, 3) + ' ' + c.slice(3) : c;
}

// splitLines takes the text received so far (plus the unfinished tail of the last chunk)
// and returns the complete newline-delimited JSON objects and the unfinished rest.
// A line that is not valid JSON is skipped.
export function splitLines(buffer) {
  const parts = String(buffer).split('\n');
  const rest = parts.pop();
  const events = [];
  for (const p of parts) {
    if (!p.trim()) continue;
    try { events.push(JSON.parse(p)); } catch (e) { /* skip */ }
  }
  return { events, rest };
}

// nearbyLabel says which group a PC on the network belongs to ('' = none), by its main PC.
export function nearbyLabel(n) {
  if (!n || !n.group) return '';
  if (n.main && n.main !== n.name) return 'group of ' + n.main;
  if (n.ca_holder) return 'main PC of its group';
  return 'in another group';
}

// joinResult maps the last line of a join stream to what the dialog shows.
// kind: 'done' (joined), 'no' (declined or timed out), 'error', or 'close' (nothing to say).
export function joinResult(ev, host) {
  const h = host || ev.host || 'that PC';
  switch (ev.outcome) {
    case 'allowed': return { kind: 'done', text: 'Done \u2014 this PC is now in your group.' };
    case 'denied': return { kind: 'no', text: h + ' said no.' };
    case 'expired': return { kind: 'no', text: 'No answer from ' + h + ' within 10 minutes.' };
    case 'replaced': return { kind: 'close', text: '' };
    case 'declined': return { kind: 'no', text: 'Cancelled. This PC was not added.' };
    case 'error':
      if (ev.error && ev.error.code === 'shutting_down') return { kind: 'error', text: 'RigControl on ' + h + ' is restarting ' + String.fromCharCode(8212) + ' try again in a minute.' };
      return { kind: 'error', text: (ev.error && ev.error.message) || 'Joining failed.' };
    default: return { kind: 'error', text: (ev.error && ev.error.message) || 'Joining failed.' };
  }
}

// reconcileQueue merges the polled pending requests into the popup queue: requests
// that are gone (expired, answered elsewhere) leave it, new ones are added after the
// ones already waiting (newest last), unless they were already handled here.
// queue and the result are arrays of request objects; handled is a Set of ids.
export function reconcileQueue(queue, polled, handled) {
  const byID = new Map(polled.map((r) => [r.id, r]));
  const out = [];
  for (const q of queue) if (byID.has(q.id)) out.push(byID.get(q.id));
  const have = new Set(out.map((r) => r.id));
  const fresh = polled.filter((r) => !have.has(r.id) && !(handled && handled.has(r.id)));
  fresh.sort((a, b) => String(a.expires).localeCompare(String(b.expires)));
  return out.concat(fresh);
}

// decideError turns a failed Allow/Deny into the text shown in the popup.
export function decideError(e) {
  if (e && e.code === 'not_ca_holder') {
    const who = e.data && e.data.ca_holder;
    return who ? 'Approve this on ' + who + ', which manages your group.' : 'Approve this on the PC that manages your group.';
  }
  if (e && e.status === 404) return 'This request is gone (it expired or was withdrawn).';
  return (e && e.message) || 'That did not work.';
}

// requestView says what the host's popup shows for request r: 'ask' (Allow / Deny) or
// 'waiting' (allowed here, the new PC has yet to confirm). waiting is the Set of ids
// allowed from this window; the node's own state covers a popup opened afterwards.
export function requestView(r, waiting) {
  return r.state === 'approved' || (waiting && waiting.has(r.id)) ? 'waiting' : 'ask';
}

// joinedAlready reports whether machines (the PC list) holds the PC named name.
export function joinedAlready(name, machines) {
  return machines.some((m) => m.name === name);
}
