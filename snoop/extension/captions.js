// Snoop: finding Meet's controls and reading its captions. Kept apart from
// content.js so a test can run it against a saved page (snoop/testdata,
// run by `go test ./snoop`).
//
// Meet's markup changes now and then and is not documented, so nothing here
// rests on one class name. Every element is looked for in several ways, in
// order: by its accessible label, by its role and structure, by the name of
// its icon, and last by the old internal names. diagnose() counts what each
// way found; that goes out with a problem report, so a page change can be
// fixed from evidence. The counts never carry caption text, names or labels.
(function (root) {
  // name -> CSS selector. Only simple selectors (tag, .class, [attr],
  // [attr="v"], [attr*="v" i], comma lists): the test's small DOM reads them.
  const SEL = {
    leave_label: 'button[aria-label*="Leave call" i], button[aria-label*="leave the call" i]',
    leave_jsname: '[jsname="CQylAd"]',
    cc_on_label: 'button[aria-label*="Turn on captions" i]',
    cc_off_label: 'button[aria-label*="Turn off captions" i]',
    cc_pressed: 'button[aria-pressed="true"][aria-label*="caption" i]',
    region_label: '[role="region"][aria-label*="caption" i]',
    region_tabindex: 'div[role="region"][tabindex="0"]',
    region_legacy: '[jsname="dsyhDe"], .a4cQT',
    icon: '.google-symbols, .material-icons-extended, .material-icons',
    title: '[data-meeting-title]',
    account: '[aria-label*="Google Account" i][aria-label*="@"]',
  };
  // Icon names (the text of an icon-font element) on the buttons we need.
  const ICON = { leave: 'call_end', cc_on: 'closed_caption_off', cc_off: 'closed_caption' };

  function all(doc, sel) {
    try { return Array.from(doc.querySelectorAll(sel)); } catch (e) { return []; }
  }
  const clean = (s) => (s || '').replace(/\s+/g, ' ').trim();
  const kids = (el) => Array.from(el.children || []);

  function button(el) {
    for (let p = el; p; p = p.parentElement) {
      const tag = (p.tagName || '').toLowerCase();
      if (tag === 'button' || (p.getAttribute && p.getAttribute('role') === 'button')) return p;
    }
    return null;
  }

  // byIcon: the buttons that carry the icon with this name.
  function byIcon(doc, name) {
    const out = [];
    for (const el of all(doc, SEL.icon)) {
      if (clean(el.textContent) !== name) continue;
      const b = button(el);
      if (b && !out.includes(b)) out.push(b);
    }
    return out;
  }

  // leaveButton: there while Mark is in the call, gone once he left.
  function leaveButton(doc) {
    return all(doc, SEL.leave_label)[0] || all(doc, SEL.leave_jsname)[0] || byIcon(doc, ICON.leave)[0] || null;
  }

  // captionsToggle: {on} is the button that switches captions on (they are
  // off now), {off} the one that switches them off (they are on now). The
  // button's label says which it is; its icon is asked only when no label
  // is understood (another language).
  function captionsToggle(doc) {
    const on = all(doc, SEL.cc_on_label)[0];
    if (on) return { on, off: null };
    const off = all(doc, SEL.cc_off_label)[0] || all(doc, SEL.cc_pressed)[0];
    if (off) return { on: null, off };
    return { on: byIcon(doc, ICON.cc_on)[0] || null, off: byIcon(doc, ICON.cc_off)[0] || null };
  }

  // captionsRegion: the box Meet writes the captions into, or null while
  // captions are off.
  function captionsRegion(doc) {
    const labelled = all(doc, SEL.region_label);
    if (labelled.length) return labelled[0];
    const tab = all(doc, SEL.region_tabindex);
    if (tab.length) return tab.find((r) => all(r, 'img').length) || tab[0];
    return all(doc, SEL.region_legacy)[0] || null;
  }

  function textKids(el) {
    return kids(el).filter((k) => clean(k.textContent)).length;
  }

  // structParts splits one caption block into who speaks and what they
  // said: the first child with text is the speaker (next to the picture),
  // the rest is the caption. Wrappers with a single child are stepped
  // through. A box whose first part itself has two parts holds several
  // blocks, so it is not one.
  function structParts(el) {
    let ks = kids(el);
    while (ks.length === 1) ks = kids(ks[0]);
    const withText = ks.filter((k) => (k.tagName || '').toLowerCase() !== 'button' && clean(k.textContent));
    if (withText.length < 2 || textKids(withText[0]) >= 2) return null;
    const texts = withText.map((k) => clean(k.textContent));
    return { speaker: texts[0], text: texts.slice(1).join(' ') };
  }

  function parts(el) {
    const p = structParts(el);
    if (p) return p;
    // Not laid out as two parts: the rendered text, first line the speaker.
    const lines = (el.innerText || '').split('\n').map(clean).filter(Boolean);
    return lines.length >= 2 ? { speaker: lines[0], text: lines.slice(1).join(' ') } : null;
  }

  // blocksOf: the caption blocks in the region, one per speaker turn. Each
  // has the speaker's picture, so a block is the smallest box around one
  // picture that holds a name and a text. Without pictures, the region's
  // children (through single wrappers) are the blocks.
  function blocksOf(region) {
    const out = [];
    const imgs = all(region, 'img');
    for (const img of imgs) {
      let a = img.parentElement;
      while (a && a !== region && textKids(a) < 2) a = a.parentElement;
      if (!a || a === region || all(a, 'img').length !== 1 || out.includes(a)) continue;
      out.push(a);
    }
    if (imgs.length) return out;
    let ks = kids(region);
    while (ks.length === 1 && !structParts(ks[0])) ks = kids(ks[0]);
    return ks;
  }

  // readCaptions: null when there is no captions region, else what is in it
  // now: [{el, speaker, text}].
  function readCaptions(doc) {
    const region = captionsRegion(doc);
    if (!region) return null;
    const out = [];
    for (const el of blocksOf(region)) {
      const p = parts(el);
      if (p && p.speaker && p.text) out.push({ el, speaker: p.speaker, text: p.text });
    }
    return out;
  }

  // diagnose: what each way of looking found on this page. Numbers only.
  function diagnose(doc) {
    const d = {};
    for (const name of ['leave_label', 'leave_jsname', 'cc_on_label', 'cc_off_label', 'cc_pressed', 'region_label', 'region_tabindex', 'region_legacy']) {
      d[name] = all(doc, SEL[name]).length;
    }
    d.leave_icon = byIcon(doc, ICON.leave).length;
    d.cc_on_icon = byIcon(doc, ICON.cc_on).length;
    d.cc_off_icon = byIcon(doc, ICON.cc_off).length;
    d.regions = all(doc, '[role="region"]').length;
    d.buttons = all(doc, 'button').length;
    d.icons = all(doc, SEL.icon).length;
    const region = captionsRegion(doc);
    d.region_found = region ? 1 : 0;
    d.region_children = region ? kids(region).length : 0;
    d.region_pictures = region ? all(region, 'img').length : 0;
    d.blocks = region ? (readCaptions(doc) || []).length : 0;
    return d;
  }

  const api = { SEL, ICON, leaveButton, captionsToggle, captionsRegion, readCaptions, diagnose };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.SnoopCaptions = api;
})(typeof globalThis !== 'undefined' ? globalThis : this);
