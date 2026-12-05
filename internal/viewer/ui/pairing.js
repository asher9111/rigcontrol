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

// nearbyLabel says which group a PC on the network belongs to ('' = none), by its main PC. Only `main`
// (proven by the back end) names it; a PC's own claim to hold the group's key is not trusted.
export function nearbyLabel(n) {
  if (!n || !n.group) return '';
  if (n.main && n.main !== n.name) return 'group of ' + n.main;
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
      if (ev.error && ev.error.code === 'now_ca_holder') return { kind: 'error', text: "This PC now manages its own group, so it can't join another one." };
      if (ev.error && ev.error.code === 'already_in_group') return { kind: 'error', text: 'This PC is already in a group.' };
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

const DASH = String.fromCharCode(8212);

// nearbyDetail is the small line under a PC on the network: which group, where, and the
// start of its key, so the exact PC that will be asked is visible.
export function nearbyDetail(n) {
  const host = String(n.addr || '').replace(/:\d+$/, '');
  return [nearbyLabel(n), host, n.fingerprint ? 'key ' + String(n.fingerprint).slice(0, 8) : ''].filter(Boolean).join(' · ');
}

// nearbyView decides what the "on your network" section shows. A PC in no group gets a Join
// button for every PC found; a PC that is in a group only learns of new (group-less) PCs, which
// must be joined from their own viewer.
export function nearbyView(nearby, isMember) {
  if (!isMember) return { joins: nearby, notes: [] };
  return { joins: [], notes: nearby.filter((n) => !n.group).map((n) => 'New PC found: ' + n.name + ' ' + DASH + ' open the viewer on ' + n.name + ' and click Join') };
}

const hhmm = (d) => String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0');

// pausedNote is shown while the host refuses join requests after unfinished ones ('' = not paused).
export function pausedNote(until, now) {
  const t = Date.parse(until);
  if (!Number.isFinite(t) || t <= (now ?? Date.now())) return '';
  return 'Join requests are paused until ' + hhmm(new Date(t)) + ' ' + DASH + ' something on your network kept starting join requests and dropping them.';
}

// newRequestIDs are the ids in list that were not seen before (known is a Set that grows).
export function newRequestIDs(known, list) {
  const out = [];
  for (const r of list) if (!known.has(r.id)) { known.add(r.id); out.push(r.id); }
  return out;
}

// endMessage says what became of a request the popup was showing that has left the host's
// list: prev is its last known row, machines the PC list (refreshed), now in ms.
export function endMessage(prev, machines, now) {
  if (joinedAlready(prev.name, machines)) return { kind: 'ok', text: prev.name + ' joined', autoClose: 5000 };
  if (Date.parse(prev.expires) <= now) return { kind: 'info', text: 'Request expired' };
  if (prev.state === 'approved') return { kind: 'info', text: prev.name + ' said no' };
  return { kind: 'info', text: prev.name + ' cancelled' };
}

// confirmQuestion is what the new PC asks once the host has approved.
export function confirmQuestion(host, code) {
  return 'Did you click Allow on ' + host + ' for code ' + formatCode(code) + '?';
}

// LOOKING_ROUNDS is how many nearby refreshes (10 s apart) say "Looking…" before searchHelp explains.
export const LOOKING_ROUNDS = 2;

const RSQ = String.fromCharCode(8217); // ’

// searchHelp says what the "on your network" section shows while this PC, in no group, has found
// no other RigControl PC: "Looking…" for the first rounds, then what to check, in plain words.
// self is /api/self (null when unknown: then nothing is claimed about this PC).
export function searchHelp(rounds, self) {
  if (rounds < LOOKING_ROUNDS) return { title: 'Looking for your other RigControl PCs' + String.fromCharCode(8230), tips: [] };
  const addrs = (self && self.addrs) || [];
  if (self && addrs.length === 0) {
    return { title: 'This PC isn' + RSQ + 't connected to a network.', tips: ['Connect it to your home Wi-Fi or router (a cable works too). RigControl keeps looking.'] };
  }
  const v4 = addrs.map((a) => a.replace(/:\d+$/, '')).find((h) => /^\d+\.\d+\.\d+\.\d+$/.test(h));
  const tips = [];
  if (self && self.firewall_ok === false) {
    tips.push('Windows Firewall isn' + RSQ + 't open for RigControl on this PC. Run the RigControl setup again to fix it.');
  }
  tips.push('Is the other PC switched on, with RigControl installed? Use the same version on every PC' +
    (self && self.version ? ' (this one has ' + self.version + ')' : '') + '.');
  tips.push('Both PCs must be connected to the same router.' + (v4
    ? ' This PC' + RSQ + 's address is ' + v4 + '; the other PC shows its own address here, and the first three numbers usually match.'
    : ''));
  tips.push('Guest Wi-Fi keeps devices apart: connect both PCs to your main Wi-Fi.');
  tips.push('An antivirus with its own firewall (ESET, Kaspersky, Norton' + String.fromCharCode(8230) + ') can block RigControl: allow RigControl there.');
  return { title: 'No other RigControl PCs found yet ' + DASH + ' still looking.', tips };
}
