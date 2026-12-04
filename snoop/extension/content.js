// Snoop: reads Meet's live captions in this tab and hands the lines to the
// background worker, which uploads them. Captions are free for everyone in a
// call, so this works in any Meet, whoever hosts it.
//
// Meet's markup changes now and then. Everything that reads the page is in
// captions.js, so a fix is one place; when no captions are found for a
// minute, Snoop says so (badge "!" and on the call's page) and sends what it
// did find on the page as counts, instead of failing quietly.
(() => {
  const code = (location.pathname.match(/^\/([a-z]{3}-[a-z]{4}-[a-z]{3})(?:$|[/?])/) || [])[1];
  if (!code) return;

  // Everything that looks at Meet's page lives in captions.js (loaded
  // before this file), which is tested against saved pages.
  const CAP = globalThis.SnoopCaptions;
  const SEL = CAP.SEL;
  const ACCOUNT_DEFAULT = 'mark@sreday.com';
  const STABLE_MS = 3000;     // a caption unchanged this long is firm enough to keep
  const NO_CAPTIONS_MS = 60000;

  let inCall = false;
  let startedAt = null;
  let joinedAt = 0;
  let problemSent = false;
  const blocks = new Map(); // element -> {speaker, text, committed, changedAt, firstAt}

  const send = (msg) => chrome.runtime.sendMessage({ ...msg, code, startedAt, title: title() }).catch(() => {});

  // Snoop only runs when this tab's Meet is signed in as the traced account
  // (mark@sreday.com), never in a call joined from a personal account.
  // The account menu's label carries the email; Meet's page data is the backup.
  let account = ACCOUNT_DEFAULT;
  chrome.storage.local.get('account').then((s) => { if (s.account) account = s.account.toLowerCase(); });
  function signedIn() {
    const el = document.querySelector(SEL.account);
    const m = (el && el.getAttribute('aria-label').match(/[\w.+-]+@[\w-]+(\.[\w-]+)+/)) ||
      document.documentElement.innerHTML.match(/"oPEP7c":"([^"]+@[^"]+)"/);
    if (!m) return '';
    return (m[1] && m[1].includes('@') ? m[1] : m[0]).toLowerCase();
  }

  function title() {
    const el = document.querySelector(SEL.title);
    const t = el && el.getAttribute('data-meeting-title');
    return t && t !== code ? t : '';
  }

  // The new part of a caption: Meet grows a block while someone talks,
  // corrects recent words, and trims old text off the front of long blocks.
  function newPart(committed, text) {
    if (!committed) return text;
    if (text.startsWith(committed)) return text.slice(committed.length);
    for (let k = Math.min(committed.length, text.length); k >= 20; k--) {
      if (committed.endsWith(text.slice(0, k))) return text.slice(k);
    }
    let i = 0;
    while (i < committed.length && i < text.length && committed[i] === text[i]) i++;
    return text.slice(text.lastIndexOf(' ', i) + 1);
  }

  let blocksRead = 0; // caption blocks seen in this call: a count for the diagnostics
  function readBlocks() {
    const found = CAP.readCaptions(document);
    if (!found) return null;
    const seen = new Set();
    for (const { el, speaker, text } of found) {
      seen.add(el);
      const b = blocks.get(el);
      if (!b) {
        blocksRead++;
        blocks.set(el, { speaker, text, committed: '', changedAt: Date.now(), firstAt: Date.now() });
      } else if (b.text !== text || b.speaker !== speaker) {
        Object.assign(b, { speaker, text, changedAt: Date.now() });
      }
    }
    return seen;
  }

  // What was found on the page, as numbers under fixed names (captions.js
  // diagnose): never caption text, names or labels.
  let linesSent = 0;
  let clicks = 0;
  let lastClick = 0;
  let regionTicks = 0;
  function diag() {
    let d = {};
    try { d = CAP.diagnose(document); } catch (e) { d = { diagnose_failed: 1 }; }
    return { ...d, blocks_read: blocksRead, lines_sent: linesSent, cc_clicks: clicks, region_ticks: regionTicks, secs_in_call: Math.round((Date.now() - joinedAt) / 1000) };
  }

  function commit(force) {
    const seen = readBlocks();
    const out = [];
    for (const [el, b] of blocks) {
      const gone = seen && !seen.has(el);
      if (force || gone || Date.now() - b.changedAt >= STABLE_MS) {
        const part = newPart(b.committed, b.text).trim();
        if (part) {
          out.push({ at: new Date(b.committed ? b.changedAt : b.firstAt).toISOString(), speaker: b.speaker, text: part });
          b.committed = b.text;
        }
      }
      if (gone) blocks.delete(el);
    }
    if (out.length) { linesSent += out.length; send({ type: 'lines', lines: out }); }
    return seen;
  }

  function tick() {
    const leave = CAP.leaveButton(document);
    if (leave && !inCall) {
      const who = signedIn();
      if (who !== account) return; // another account (or not known yet): leave this call alone
      inCall = true;
      joinedAt = Date.now();
      blocksRead = linesSent = clicks = lastClick = regionTicks = 0;
      problemSent = false;
      startedAt = startedAt || new Date().toISOString();
      send({ type: 'joined' });
    }
    if (!inCall) return;
    if (!leave) { // left the call: Meet shows "You left the meeting"
      commit(true);
      inCall = false;
      send({ type: 'ended', diag: diag() });
      startedAt = null; // a rejoin is a new stretch; the server merges it into the same call
      return;
    }
    const seen = commit(false);
    if (seen) regionTicks++;
    // Captions off: switch them on. Not more than once in five seconds and
    // ten times a call, so a button that was misread is not hammered.
    if (!seen && clicks < 10 && Date.now() - lastClick > 5000) {
      const cc = CAP.captionsToggle(document);
      if (cc.on && !cc.off) { cc.on.click(); clicks++; lastClick = Date.now(); }
    }
    if (!seen && !problemSent && Date.now() - joinedAt > NO_CAPTIONS_MS) {
      problemSent = true;
      send({ type: 'problem', problem: 'the extension found no captions', diag: diag() });
    }
  }

  setInterval(tick, 1000);
  window.addEventListener('pagehide', () => { if (inCall) { commit(true); send({ type: 'ended', diag: diag() }); } });
})();
