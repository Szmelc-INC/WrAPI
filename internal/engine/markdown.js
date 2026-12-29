// md(root, skip, plain): renders an answer element as Markdown. `skip` is an
// optional selector of elements to leave out, `plain` one of links to keep as
// their text alone. Available to every driver script.
const md = (root, skip, plain) => {
  const BLOCK = new Set(['DIV', 'P', 'SECTION', 'ARTICLE', 'UL', 'OL', 'LI', 'PRE', 'TABLE', 'BLOCKQUOTE', 'H1', 'H2', 'H3', 'H4', 'H5', 'H6', 'HR', 'FIGURE']);
  const DROP = new Set(['SCRIPT', 'STYLE', 'SVG', 'BUTTON', 'TEMPLATE', 'NOSCRIPT', 'VIDEO', 'AUDIO', 'INPUT', 'TEXTAREA']);
  // An underlined word that opens an explanation (Google AI Mode) is a button
  // by role, but part of the sentence, often the whole of a short answer.
  const term = el => el.tagName === 'SPAN' && el.parentElement && el.parentElement.closest('u') !== null;
  const hidden = el => {
    if (DROP.has(el.tagName.toUpperCase())) return true;
    const role = el.getAttribute('role');
    if (el.getAttribute('aria-hidden') === 'true' || ['status', 'alert', 'progressbar', 'tooltip'].includes(role) || (role === 'button' && !term(el))) return true;
    if (skip && el.matches(skip)) return true;
    const cs = getComputedStyle(el);
    return cs.display === 'none' || cs.visibility === 'hidden';
  };
  // A one-word caption right before a code block names its language.
  const caption = el => {
    const next = el.nextElementSibling;
    if (!next || !['DIV', 'SPAN'].includes(el.tagName) || el.querySelector('ul, ol, p, pre, table')) return null;
    const first = next.firstElementChild;
    if (next.tagName !== 'PRE' && !(next.tagName === 'DIV' && first && first.tagName === 'PRE')) return null;
    const t = raw(el).trim();
    return /^[A-Za-z][\w+#.-]{0,15}$/.test(t) || t === '' ? t.toLowerCase() : null;
  };
  const inline = el => [...el.childNodes].map(node).join('');
  const wrap = (el, mark) => {
    const t = inline(el);
    const core = t.trim();
    // Punctuation alone, as the colon after a linked name, gains nothing from
    // emphasis, and glued to a word its marks do not even render.
    if (/^[\p{P}\s]*$/u.test(core)) return t;
    if (mark === '**' && core.includes(mark)) {
      // Bold inside bold is still just bold.
      const flat = core.split(mark).join('');
      return flat.includes('\n') ? t : t.replace(core, () => mark + flat + mark);
    }
    if (core.includes('\n')) return t;
    return t.replace(core, () => mark + core + mark);
  };
  // Whether an element starts a line of its own. One with display: contents has
  // no box: what is in it flows with the text around, unless that is a flex or
  // grid container, which makes a block of every item.
  const boxed = el => {
    const d = getComputedStyle(el).display;
    if (d !== 'contents') return d !== 'inline';
    let p = el.parentElement;
    while (p && getComputedStyle(p).display === 'contents') p = p.parentElement;
    return !!p && /flex|grid/.test(getComputedStyle(p).display);
  };
  const block = t => '\n\n' + t.replace(/^\n+|\s+$/g, '') + '\n\n';
  let lang = '';
  const list = el => {
    let n = parseInt(el.getAttribute('start') || '1', 10);
    const items = [...el.children].filter(c => !hidden(c)).map(li => {
      const mark = el.tagName === 'OL' ? (n++) + '. ' : '- ';
      const body = tidy(inline(li)).replace(/\n{2,}(?=\s*(?:- |\d+\. ))/g, '\n');
      return body ? mark + body.split('\n').map((l, i) => i && l ? ' '.repeat(mark.length) + l : l).join('\n') : '';
    });
    return block(items.filter(Boolean).join('\n'));
  };
  // Suggested follow-ups (Google AI Mode) are a list made of spans: each on a
  // line of its own, with one link by role and nothing else.
  const choice = el => {
    if (!el || el.tagName !== 'SPAN' || hidden(el) || getComputedStyle(el).display !== 'block') return false;
    const links = el.querySelectorAll('[role="link"]');
    return links.length === 1 && links[0].textContent.trim() !== '' && links[0].textContent.trim() === el.textContent.trim();
  };
  const table = el => {
    const rows = [...el.querySelectorAll('tr')].map(tr => [...tr.children].map(c => tidy(inline(c)).replace(/\s*\n\s*/g, ' ').replace(/\|/g, '\\|')));
    if (!rows.length) return '';
    const line = r => '| ' + r.join(' | ') + ' |';
    return block([line(rows[0]), line(rows[0].map(() => '---')), ...rows.slice(1).map(line)].join('\n'));
  };
  // The text of a code block: without buttons and headers, with the line
  // breaks of highlighters that render every line as a block of its own.
  const raw = el => {
    let out = '', line = false;
    for (const k of el.childNodes) {
      if (k.nodeType === Node.TEXT_NODE) {
        if (line && k.data && !/^[ \t]*\n/.test(k.data)) out += '\n';
        if (k.data) line = false;
        out += k.data;
        continue;
      }
      if (k.nodeType !== Node.ELEMENT_NODE) continue;
      if (DROP.has(k.tagName.toUpperCase()) || (skip && k.matches(skip))) continue;
      if (k.tagName === 'BR') { out += '\n'; line = false; continue; }
      const own = ['block', 'flex', 'grid', 'table', 'table-row'].includes(getComputedStyle(k).display);
      if (line || (own && out && !out.endsWith('\n'))) out += '\n';
      out += raw(k);
      line = own;
    }
    return out;
  };
  const node = n => {
    if (n.nodeType === Node.TEXT_NODE) {
      const keep = n.parentElement && getComputedStyle(n.parentElement).whiteSpace.startsWith('pre');
      return keep ? n.data.replace(/ /g, ' ') : n.data.replace(/\u2060/g, '').replace(/[\s ]+/g, ' ');
    }
    if (n.nodeType !== Node.ELEMENT_NODE || hidden(n)) return '';
    const tag = n.tagName.toUpperCase();
    const tex = n.getAttribute('data-xpm-latex');
    if (tex) return n.getAttribute('data-xpm-math-type') === 'block' ? block('$$' + tex.trim() + '$$') : '$' + tex.trim() + '$';
    if (n.classList.contains('katex')) {
      // KaTeX renders math twice (MathML and HTML); its TeX source is the one copy worth keeping.
      const src = n.querySelector('annotation[encoding="application/x-tex"]');
      if (src) return n.closest('.katex-display') ? block('$$' + src.textContent.trim() + '$$') : '$' + src.textContent.trim() + '$';
    }
    const cap = caption(n);
    if (cap !== null) { lang = cap; return ''; }
    switch (tag) {
      case 'BR': return '\n';
      case 'HR': return block('---');
      case 'B': case 'STRONG': return wrap(n, '**');
      case 'I': case 'EM': return wrap(n, '*');
      case 'CODE': case 'KBD':
        if (n.closest('pre')) return raw(n);
        // Some highlighters build code blocks without <pre>.
        if (!/language-/.test(n.className) && !n.textContent.trim().includes('\n')) return n.textContent.trim() ? '`' + n.textContent.trim() + '`' : '';
      // falls through
      case 'PRE': {
        const codes = n.querySelectorAll('code'), c = codes[0] || n;
        const l = lang || c.dataset.codeLanguage || ((c.className + ' ' + n.className).match(/language-([\w+#-]+)/) || [])[1] || '';
        lang = '';
        // What surrounds the only <code> is a header.
        const code = raw(codes.length === 1 ? c : n).replace(/\s+$/, '');
        // Code that contains fences needs a longer one around it.
        const f = '`'.repeat(Math.max(2, ...(code.match(/`{3,}/g) || []).map(r => r.length)) + 1);
        return block(f + l + '\n' + code + '\n' + f);
      }
      case 'UL': case 'OL': return list(n);
      case 'TABLE': return table(n);
      case 'BLOCKQUOTE': return block(tidy(inline(n)).split('\n').map(l => '> ' + l).join('\n'));
      case 'IMG': return n.matches('.emoji, [data-emoji]') ? n.alt || '' : '';
      case 'A': {
        if (plain && n.matches(plain)) return inline(n);
        const t = inline(n), href = n.getAttribute('href') || '', core = t.trim();
        return /^https?:/.test(href) && core && !href.startsWith(core) && !core.includes('\n') ? '[' + core + '](' + href + ')' : t;
      }
    }
    if (choice(n)) {
      // A lone one too: while the answer streams in, the next may still come.
      return (choice(n.previousElementSibling) ? '\n- ' : '\n\n- ') + tidy(inline(n)).replace(/\s*\n\s*/g, ' ') + (choice(n.nextElementSibling) ? '' : '\n\n');
    }
    const level = /^H[1-6]$/.test(tag) ? +tag[1] : n.getAttribute('role') === 'heading' ? Math.min(6, +n.getAttribute('aria-level') || 2) : 0;
    if (level) return block('#'.repeat(level) + ' ' + tidy(inline(n)).replace(/\s*\n\s*/g, ' '));
    return BLOCK.has(tag) && boxed(n) ? block(inline(n)) : inline(n);
  };
  // Collapse blank lines outside code fences.
  const tidy = t => {
    let code = '', blank = false;
    const out = [];
    for (const raw of t.split('\n')) {
      const run = (raw.match(/^\s*(`{3,})/) || [])[1] || '';
      const fence = code ? raw.trim() === code : run !== '';
      const line = code && !fence ? raw : raw.replace(/\s+$/, '');
      if (!code && !line.trim()) { blank = out.length > 0; continue; }
      if (blank && !code) out.push('');
      blank = false;
      out.push(code || fence ? line : line.replace(/^ (?=\S)/, '').replace(/(\S) {2,}/g, '$1 '));
      if (fence) code = code ? '' : run;
    }
    return out.join('\n').trim();
  };
  return root ? tidy(node(root) || inline(root)) : '';
};

// chat({user, ai, skip, busy, done, sources}): state and answer of an ordinary
// chat page, for state_js and extract_js alike. `user` and `ai` select the
// messages; only those after the last user message count. `skip` is left out
// of the text, `busy` is visible while the site works, `done` (inside the
// last answer) appears when it is complete, `sources` selects links.
const chat = o => {
  const all = s => s ? [...document.querySelectorAll(s)] : [];
  const seen = el => !!el && el.getClientRects().length > 0;
  const users = all(o.user), last = users[users.length - 1];
  const after = el => !last || ((last.compareDocumentPosition(el) & 4) && !last.contains(el));
  const ai = last ? all(o.ai).filter(after) : [];
  const text = ai.map(el => md(el, o.skip)).filter(Boolean).join('\n\n');
  const sources = [];
  for (const a of all(o.sources).filter(after)) {
    const href = a.href || '', lines = (a.innerText || '').split('\n').map(s => s.trim()).filter(Boolean);
    if (!/^https?:/.test(href) || sources.some(s => s.href === href)) continue;
    sources.push({ site: lines.length > 1 ? lines[0] : '', title: lines[lines.length > 1 ? 1 : 0] || '', snippet: lines.slice(2).join(' '), href });
  }
  return {
    ready: ai.length > 0, text, answer: text, sources,
    turn: users.length ? String(users.length) : '', turns: users.length,
    busy: all(o.busy).some(seen), complete: !!o.done && all(o.done).some(after),
  };
};
