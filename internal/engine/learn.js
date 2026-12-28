// Functions of learn.go, run on the page of a chat site.
const seen = el => { const r = el.getBoundingClientRect(), s = getComputedStyle(el); return r.width > 0 && r.height > 0 && s.visibility !== 'hidden' && s.display !== 'none'; };
const flat = s => (s || '').replace(/\s+/g, ' ').trim();
const quote = v => '"' + v.replace(/["\\]/g, '\\$&') + '"';
// A name somebody wrote, not one a build tool made up.
const spoken = c => /^[a-zA-Z][a-zA-Z_-]{2,40}$/.test(c) && !/[a-z][A-Z][a-z]?[A-Z]|[A-Z]{3}|^(css|sc|jsx|svelte|emotion)-/.test(c);

// selectorsOf lists simple selectors that match el, the most telling first.
const selectorsOf = el => {
  const out = [];
  for (const a of el.attributes) {
    if (!/^(data-|role$|aria-label$|name$|placeholder$|itemprop$)/.test(a.name)) continue;
    if (/^data-(state|v-|reactid|radix|index|id|time)/.test(a.name)) continue;
    if (a.value && a.value.length < 60 && !/\d{3}|[0-9a-f]{8}/.test(a.value)) out.push('[' + a.name + '=' + quote(a.value) + ']');
    else if (a.name.startsWith('data-')) out.push('[' + a.name + ']');
  }
  if (el.localName.includes('-')) out.push(el.localName);
  const classes = [...el.classList];
  for (const c of classes.filter(spoken)) out.push('.' + CSS.escape(c));
  for (const c of classes.filter(c => !spoken(c))) out.push('.' + CSS.escape(c));
  if (classes.length > 1) out.push(classes.slice(0, 6).map(c => '.' + CSS.escape(c)).join(''));
  return out;
};

// oneSelector is a selector that matches el before anything else.
const oneSelector = el => {
  const first = s => { try { return [...document.querySelectorAll(s)].find(seen) === el; } catch { return false; } };
  if (el.id && !/\d{2}|[:.]/.test(el.id) && first('#' + CSS.escape(el.id))) return '#' + CSS.escape(el.id);
  const tag = el.localName;
  for (const s of selectorsOf(el)) if (first(tag + s)) return tag + s;
  if (el.isContentEditable && first('[contenteditable]:not([contenteditable=false])')) return '[contenteditable]:not([contenteditable=false])';
  if (first(tag)) return tag;
  for (let p = el.parentElement; p && p !== document.body; p = p.parentElement) {
    for (const s of p.id && !/\d{2}|[:.]/.test(p.id) ? ['#' + CSS.escape(p.id)] : selectorsOf(p)) if (first(s + ' ' + tag)) return s + ' ' + tag;
  }
  return '';
};

const findComposer = () => {
  const login = [...document.querySelectorAll('input[type=password]')].some(seen);
  const hint = /ask|messag|chat|type|prompt|write|question|talk|napisz|zapytaj|wiadomo|frag|nachricht/i;
  let best = null, top = 0;
  for (const el of document.querySelectorAll('textarea, [contenteditable]:not([contenteditable=false]), [role=textbox], input[type=text], input:not([type])')) {
    if (!seen(el) || el.disabled || el.readOnly || el.getBoundingClientRect().width < 120) continue;
    if (el.closest('[role=search]') || el.parentElement && el.parentElement.closest('[contenteditable]:not([contenteditable=false])')) continue;
    const words = [el.placeholder, el.getAttribute('aria-label'), el.getAttribute('aria-placeholder'), el.getAttribute('data-placeholder'), el.id, el.name,
      (el.querySelector('[data-placeholder]') || { getAttribute: () => '' }).getAttribute('data-placeholder')].join(' ');
    let score = el.localName === 'input' ? 1 : 4;
    if (hint.test(words)) score += 4;
    if (/search|e-?mail|name|filter/i.test(words) && !/ask|messag/i.test(words)) score -= 4;
    if (score > top || score === top && best && el.getBoundingClientRect().top > best.getBoundingClientRect().top) { best = el; top = score; }
  }
  if (!best || top < 2) return { selector: '', mode: '', login };
  return { selector: oneSelector(best), mode: 'value' in best ? 'fill' : 'insert', login };
};

const holds = ({ selector, text }) => {
  const el = document.querySelector(selector);
  return !!el && flat('value' in el ? el.value : el.innerText).includes(flat(text).slice(0, 40));
};

const findSend = selector => {
  const box = document.querySelector(selector);
  if (!box) return '';
  const words = b => [b.getAttribute('aria-label'), b.title, b.id, b.className, b.getAttribute('data-testid'), b.innerText].join(' ');
  for (let p = box.parentElement, n = 0; p && n < 8; p = p.parentElement, n++) {
    const all = [...p.querySelectorAll('button, [role=button], input[type=submit]')].filter(b => seen(b) && !b.disabled && b.getAttribute('aria-disabled') !== 'true');
    const b = all.find(b => /send|submit|wyślij|senden|envoyer/i.test(words(b))) || all.find(b => b.type === 'submit' && b.hasAttribute('type'));
    if (b) return oneSelector(b);
  }
  return '';
};

const look = want => {
  const all = [...document.querySelectorAll('button, [role=button]')].filter(seen);
  const stop = all.find(b => /\bstop\b/i.test([b.getAttribute('aria-label'), b.title, b.getAttribute('data-testid'), b.innerText].join(' ')));
  const text = document.body.innerText;
  return { found: text.toUpperCase().includes(want), size: text.length, stop: stop ? oneSelector(stop) : '',
    login: [...document.querySelectorAll('input[type=password]')].some(seen) };
};

// derive finds what selects the user's messages, and what the answers.
const derive = ({ composer, turns }) => {
  const asks = turns.map(t => flat(t[0])), wants = turns.map(t => t[1]);
  const box = document.querySelector(composer);
  // Some sites keep the message in a read-only field.
  const text = el => flat([el.localName === 'textarea' ? el.value : el.innerText, ...[...el.querySelectorAll('textarea')].map(t => t.value)].join(' '));
  // Titles of conversations in a sidebar repeat the messages.
  const aside = el => el.closest('nav, aside, [role=navigation], title, script, style, dialog') || box && (box.contains(el) || el.contains(box));
  const leaf = (has, not) => [...document.body.querySelectorAll('*')].filter(el => seen(el) && !aside(el) && has(text(el)) && !not(text(el)))
    .filter((el, _, all) => !all.some(o => o !== el && el.contains(o))).pop();
  const ask = asks[1].slice(0, 40), want = wants[1];
  const user = leaf(t => t.includes(ask), t => t.toUpperCase().includes(want));
  if (!user) return { error: 'the message that was sent is not on the page' };
  const ai = leaf(t => t.toUpperCase().includes(want), t => t.includes(ask));
  if (!ai) return { error: 'the answer cannot be told apart from the message' };
  // candidates: every selector of the element and of what is around it, as
  // long as that holds nothing of the other side.
  const pick = (el, mine, other, want2) => {
    let best = '', top = -1e9;
    for (let p = el, depth = 0; p && p !== document.body && depth < 10; p = p.parentElement, depth++) {
      const t = text(p).toUpperCase();
      if (other.some(o => t.includes(o)) || !t.includes(mine[1])) break;
      const own = selectorsOf(p), tries = own.map((s, i) => [s, i]);
      own.slice(0, 4).forEach((s, i) => { for (const q of p.parentElement ? selectorsOf(p.parentElement).slice(0, 4) : []) tries.push([q + ' > ' + s, i + 6]); });
      for (const [s, rank] of tries) {
        let list; try { list = [...document.querySelectorAll(s)].filter(seen); } catch { continue; }
        if (list.length !== 2 || list[1] !== p) continue;
        const a = text(list[0]).toUpperCase(), b = text(list[1]).toUpperCase();
        if (!a.includes(mine[0]) || !b.includes(mine[1]) || other.some(o => a.includes(o) || b.includes(o))) continue;
        let score = -rank - (b.length - want2.length) / 4 + depth / 10;
        if (/user|human|query|prompt|question|assistant|bot|answer|response|model|markdown|prose|message|author|role/i.test(s)) score += 8;
        if (!s.split(/[.\[\]="> ]+/).filter(Boolean).every(w => spoken(w) || /^(data-|role$|aria-)/.test(w))) score -= 6;
        if (score > top) { top = score; best = s; }
      }
    }
    return best;
  };
  const U = asks.map(a => a.slice(0, 40).toUpperCase());
  const userSel = pick(user, U, wants, asks[1]);
  if (!userSel) return { error: 'nothing marks the messages of the user' };
  const aiSel = pick(ai, wants, U, wants[1]);
  if (!aiSel) return { error: 'nothing marks the answers' };
  return { user: userSel, ai: aiSel, error: '' };
};
