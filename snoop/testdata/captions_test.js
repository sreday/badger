// Runs the Snoop extension's caption reader (../extension/captions.js)
// against saved, invented Meet pages. No packages: a small HTML reader and
// selector matcher below stand in for the browser. Started by `go test
// ./snoop` (extension_test.go) with node; it also runs under macOS's jsc.
//
//   node captions_test.js <captions.js> <testdata dir>
'use strict';
var isNode = typeof process !== 'undefined' && typeof require === 'function';
var args = isNode ? process.argv.slice(2) : Array.prototype.slice.call(typeof scriptArgs !== 'undefined' ? scriptArgs : arguments);
var read = isNode ? function (p) { return require('fs').readFileSync(p, 'utf8'); } : function (p) { return readFile(p); };
var say = isNode ? console.log : print;

// --- a small DOM ------------------------------------------------------------

function El(tag, attrs, parent) {
  this.tagName = tag.toUpperCase();
  this.attrs = attrs;
  this.parentElement = parent;
  this.nodes = []; // elements and strings
}
Object.defineProperty(El.prototype, 'children', { get: function () { return this.nodes.filter(function (n) { return n instanceof El; }); } });
Object.defineProperty(El.prototype, 'textContent', { get: function () {
  return this.nodes.map(function (n) { return n instanceof El ? n.textContent : n; }).join('');
} });
El.prototype.getAttribute = function (k) { return Object.prototype.hasOwnProperty.call(this.attrs, k) ? this.attrs[k] : null; };
El.prototype.querySelectorAll = function (sel) {
  var tests = sel.split(',').map(function (s) { return compile(s.trim()); });
  var out = [];
  (function walk(el) {
    el.children.forEach(function (c) {
      if (tests.some(function (t) { return t(c); })) out.push(c);
      walk(c);
    });
  })(this);
  return out;
};

// compile turns one compound selector (tag, .class, [attr], [attr="v"],
// [attr*="v" i]) into a test. Anything else is a mistake in the test.
function compile(sel) {
  var checks = [];
  var rest = sel.replace(/^[a-zA-Z][a-zA-Z0-9]*/, function (tag) {
    checks.push(function (el) { return el.tagName === tag.toUpperCase(); });
    return '';
  });
  var re = /^(?:\.([\w-]+)|\[([\w-]+)(?:(\*?=)"([^"]*)"(\s+i)?)?\])/;
  while (rest) {
    var m = re.exec(rest);
    if (!m) throw new Error('selector not supported by the test DOM: ' + sel);
    rest = rest.slice(m[0].length);
    (function (m) {
      if (m[1]) checks.push(function (el) { return (' ' + (el.getAttribute('class') || '') + ' ').indexOf(' ' + m[1] + ' ') >= 0; });
      else if (!m[3]) checks.push(function (el) { return el.getAttribute(m[2]) !== null; });
      else checks.push(function (el) {
        var v = el.getAttribute(m[2]);
        if (v === null) return false;
        var want = m[4];
        if (m[5]) { v = v.toLowerCase(); want = want.toLowerCase(); }
        return m[3] === '=' ? v === want : v.indexOf(want) >= 0;
      });
    })(m);
  }
  return function (el) { return checks.every(function (c) { return c(el); }); };
}

function parse(html) {
  var doc = new El('#document', {}, null);
  var cur = doc;
  var re = /<!--[\s\S]*?-->|<\/([a-zA-Z0-9]+)\s*>|<([a-zA-Z0-9]+)((?:\s+[\w-]+(?:="[^"]*")?)*)\s*\/?>|([^<]+)/g;
  var m;
  while ((m = re.exec(html))) {
    if (m[1]) {
      if (cur.tagName !== m[1].toUpperCase()) throw new Error('fixture: </' + m[1] + '> closes <' + cur.tagName + '>');
      cur = cur.parentElement;
    } else if (m[2]) {
      var attrs = {};
      (m[3] || '').replace(/([\w-]+)(?:="([^"]*)")?/g, function (_, k, v) { attrs[k] = v === undefined ? '' : v; return ''; });
      var el = new El(m[2], attrs, cur);
      cur.nodes.push(el);
      if (m[2].toLowerCase() !== 'img') cur = el;
    } else if (m[4]) {
      cur.nodes.push(m[4]);
    }
  }
  if (cur !== doc) throw new Error('fixture: <' + cur.tagName + '> is not closed');
  return doc;
}

// --- the tests ---------------------------------------------------------------

var mod = { exports: {} };
new Function('module', read(args[0]))(mod);
var cap = mod.exports;
var dir = args[1].replace(/\/+$/, '') + '/';
var failed = 0;
function check(what, got, want) {
  var g = JSON.stringify(got), w = JSON.stringify(want);
  if (g !== w) { failed++; say('FAIL ' + what + '\n  got  ' + g + '\n  want ' + w); }
}
function lines(doc) {
  var got = cap.readCaptions(doc);
  return got && got.map(function (b) { return [b.speaker, b.text]; });
}
var spoken = [
  ['Jane Doe', 'We would like a booth at the conference next spring.'],
  ['You', 'Sounds good, the floor plan goes out tomorrow.'],
];

// Captions on, the page as it is known today: both turns are read; the
// block with a name and no words yet, and the "jump to bottom" button, are not.
var on = parse(read(dir + 'meet-captions.html'));
check('captions on: lines', lines(on), spoken);
check('captions on: leave button', !!cap.leaveButton(on), true);
check('captions on: toggle', [!!cap.captionsToggle(on).on, !!cap.captionsToggle(on).off], [false, true]);
var d = cap.diagnose(on);
check('captions on: diagnostics', [d.region_label, d.region_tabindex, d.region_found, d.region_pictures, d.blocks, d.leave_label, d.leave_icon, d.cc_off_label, d.cc_off_icon, d.cc_on_label, d.cc_on_icon],
  [1, 1, 1, 3, 2, 1, 1, 1, 1, 0, 0]);

// The diagnostics are numbers under fixed names: no text from the page.
var names = Object.keys(d);
check('diagnostics: numbers only', names.filter(function (k) { return typeof d[k] !== 'number' || !/^[a-z_]{1,32}$/.test(k); }), []);
check('diagnostics: no page text', /Jane|booth|Booth|floor/.test(JSON.stringify(d)), false);

// Meet changed its class names, nesting and language: roles, structure and
// icon names still find everything.
var changed = parse(read(dir + 'meet-captions-changed.html'));
check('changed page: lines', lines(changed), spoken);
check('changed page: leave button', !!cap.leaveButton(changed), true);
check('changed page: toggle', [!!cap.captionsToggle(changed).on, !!cap.captionsToggle(changed).off], [false, true]);
d = cap.diagnose(changed);
check('changed page: diagnostics', [d.region_label, d.region_tabindex, d.region_legacy, d.region_found, d.blocks, d.leave_label, d.leave_icon], [0, 1, 0, 1, 2, 0, 1]);

// The same page without the speakers' pictures.
var bare = parse(read(dir + 'meet-captions-changed.html').replace(/<img[^>]*>/g, ''));
check('no pictures: lines', lines(bare), spoken);

// Only the old internal class is left.
var legacy = parse(read(dir + 'meet-captions.html').replace('role="region" tabindex="0" aria-label="Captions" class="vNKgIf UDinHf"', 'class="a4cQT"'));
check('legacy class: lines', lines(legacy), spoken);

// Captions off: no region (another region on the page is not taken for
// it), and the button to switch them on is found.
var off = parse(read(dir + 'meet-no-captions.html'));
check('captions off: lines', lines(off), null);
check('captions off: toggle', [!!cap.captionsToggle(off).on, !!cap.captionsToggle(off).off], [true, false]);
d = cap.diagnose(off);
check('captions off: diagnostics', [d.regions, d.region_found, d.blocks, d.cc_on_label, d.cc_on_icon, d.leave_label], [1, 0, 0, 1, 1, 1]);

if (failed) {
  say(failed + ' check(s) failed');
  if (isNode) process.exit(1); else throw new Error('captions test failed');
}
say('captions ok');
