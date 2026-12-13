/*
 * abs-series-ext — places greyed-out "not in library" / "coming" cards *in
 * sequence order* among your own books on Audiobookshelf series pages.
 *
 * Audiobookshelf positions each book card absolutely inside per-row containers,
 * so to interleave we take over positioning of that one grid (cards keep their
 * identity and click handlers). Everything is additive: no ABS code or database
 * is touched, and removing the container restores the stock UI.
 */
(function () {
  'use strict';
  if (window.__absSeriesExt) return;
  window.__absSeriesExt = true;

  var script = document.currentScript;
  var BASE = new URL('.', (script && script.src) || location.href); // .../series-ext/
  var MARK = 'data-abs-series-ext';
  var STYLE_ID = 'abs-series-ext-style';
  var LAYOUT_CLASS = 'absx-layout';
  var memo = new Map(); // seriesId -> { at, data }
  var currentSeries = null;
  var lastRun = 0;
  var touched = [];       // owned card elements whose inline style we changed
  var originals = new Map(); // element -> { transform, position }
  var lastSignature = '';
  var scrolling = false;
  var scrollTimer = 0;

  // Add ?absx-debug=1 to a series URL to see what the extension is doing.
  var DEBUG = /(\?|&)absx-debug=1/.test(location.search);

  function dbg() {
    if (!DEBUG || !window.console) return;
    var args = [].slice.call(arguments);
    console.log.apply(console, ['[absx]'].concat(args));
  }

  function api(path) {
    return new URL(path, BASE).toString();
  }

  // ---- Audible links ---------------------------------------------------

  var audibleWww = 'www.audible.com';
  var regionProbe = null;

  function productHref(asin) {
    // ipRedirectOverride stops Audible bouncing non-US visitors to their local
    // storefront home page (which drops the /pd/ path entirely).
    return 'https://' + audibleWww + '/pd/' + encodeURIComponent(asin) + '?ipRedirectOverride=true';
  }

  // Missing books have no ABS item page, so they link to the Audible product
  // page instead. The storefront follows the sidecar's AUDIBLE_REGION.
  function probeRegion() {
    if (regionProbe) return;
    regionProbe = fetch(api('api/health'))
      .then(function (r) { return r.json(); })
      .then(function (j) {
        var host = String((j && j.region) || '').replace(/^api\./, 'www.');
        if (!/^www\.audible\.[a-z.]+$/.test(host) || host === audibleWww) return;
        audibleWww = host;
        var links = document.querySelectorAll('.absx-card[data-absx-href]');
        for (var i = 0; i < links.length; i++) {
          links[i].href = productHref(links[i].getAttribute('data-absx-asin'));
        }
      })
      .catch(function () {});
  }

  function token() {
    try {
      return localStorage.getItem('token') || '';
    } catch (e) {
      return '';
    }
  }

  function route() {
    var m = location.pathname.match(/\/library\/([^/]+)\/series\/([^/]+)/);
    if (!m) return null;
    return { libraryId: decodeURIComponent(m[1]), seriesId: decodeURIComponent(m[2]) };
  }

  function installStyle() {
    if (document.getElementById(STYLE_ID)) return;
    var css = [
      /* our wrapper is normal-flow; cards inside are absolutely positioned
         relative to #bookshelf, exactly like ABS positions its own cards */
      '#bookshelf.' + LAYOUT_CLASS + '{position:relative !important}',
      '#bookshelf.' + LAYOUT_CLASS + ' > [id^="shelf-"]{position:static !important;height:0 !important;',
      '  min-height:0 !important;max-height:none !important;overflow:visible !important}',
      '#bookshelf.' + LAYOUT_CLASS + ' > [id^="shelf-"] > div:not([id^="book-card"]){display:none !important}',
      '#bookshelf.' + LAYOUT_CLASS + ' [id^="book-card"]{margin:0 !important}',
      '.absx-wrap{--absx-w:192px;--absx-radius:14px;--absx-title:14.4px;--absx-meta:12.8px;',
      '  position:static;box-sizing:border-box;color:inherit;font:inherit}',
      '.absx-card{position:absolute;top:0;left:0;width:var(--absx-w);z-index:10;cursor:default;',
      '  color:inherit;text-decoration:none;-webkit-tap-highlight-color:transparent}',
      '.absx-card[data-absx-href]{cursor:pointer}',
      '.absx-card[data-absx-href]:hover .absx-cover{outline-style:solid;outline-color:rgba(255,255,255,.5)}',
      '.absx-card[data-absx-href]:hover .absx-cover img{filter:grayscale(.25) brightness(.82)}',
      '.absx-card[data-absx-href]:hover .absx-name{text-decoration:underline}',
      '.absx-card:focus-visible{outline:2px solid #e3bd7d;outline-offset:6px;border-radius:4px}',
      '.absx-open{position:absolute;top:8px;left:10px;background:rgba(0,0,0,.9);color:#fff;',
      '  font-size:11px;line-height:19px;padding:0 6px;border-radius:6px;opacity:0;',
      '  transition:opacity .12s;pointer-events:none}',
      '.absx-card[data-absx-href]:hover .absx-open,',
      '.absx-card[data-absx-href]:focus-visible .absx-open{opacity:1}',
      '.absx-cover{position:relative;width:100%;aspect-ratio:1/1;border-radius:var(--absx-radius);',
      '  overflow:hidden;background:rgba(255,255,255,.05);box-shadow:0 6px 18px rgba(0,0,0,.3);',
      '  outline:1px dashed rgba(255,255,255,.28);outline-offset:2px}',
      '.absx-cover img{width:100%;height:100%;object-fit:cover;display:block;filter:grayscale(.55) brightness(.66)}',
      '.absx-cover.absx-upcoming img{filter:grayscale(.3) brightness(.8)}',
      '.absx-cover.absx-upcoming{outline-color:rgba(227,189,125,.45)}',
      '.absx-cover.absx-noimg{display:flex;align-items:center;justify-content:center}',
      '.absx-cover.absx-noimg::after{content:"";width:60%;height:2px;background:rgba(255,255,255,.18)}',
      '.absx-num{position:absolute;top:8px;right:10px;background:rgba(0,0,0,.9);color:#fff;',
      '  font-size:var(--absx-meta);line-height:19px;padding:0 6px;border-radius:6px}',
      '.absx-tag{position:absolute;left:0;right:0;bottom:0;text-align:center;font-weight:500;',
      '  font-size:11px;line-height:20px;padding:3px 6px;background:rgba(0,0,0,.82);color:#f3efe7}',
      '.absx-tag.absx-soon{color:#f0cd92}',
      '.absx-name{margin:8px 0 0;font-size:var(--absx-title);font-weight:500;line-height:1.35;',
      '  opacity:.9;display:-webkit-box;-webkit-line-clamp:2;-webkit-box-orient:vertical;overflow:hidden}',
      '.absx-meta{margin:2px 0 0;font-size:var(--absx-meta);line-height:19px;opacity:.5}',
      '.absx-date{margin:1px 0 0;font-size:var(--absx-meta);line-height:19px;color:#e3bd7d;opacity:.95}',
      '.absx-spacer{width:1px;pointer-events:none}',
      '.absx-pending .absx-card{visibility:hidden}',
      '.absx-foot{padding:0 32px;text-align:left}',
      '.absx-refresh{background:none;border:0;color:inherit;opacity:.42;font:inherit;font-size:11px;',
      '  cursor:pointer;padding:2px 4px;border-radius:6px}',
      '.absx-refresh:hover{opacity:.9}',
      '.absx-refresh[disabled]{cursor:progress;opacity:.25}'
    ].join('');
    var st = document.createElement('style');
    st.id = STYLE_ID;
    st.textContent = css;
    (document.head || document.documentElement).appendChild(st);
  }

  // ---- measuring -------------------------------------------------------

  function ownedCards() {
    return [].slice.call(document.querySelectorAll('#bookshelf [id^="book-card"], #bookshelf .book-card')).filter(function (c) {
      return !c.closest('[' + MARK + ']');
    });
  }

  function normTitle(s) {
    return String(s || '').toLowerCase().replace(/\([^)]*\)/g, ' ').replace(/[^a-z0-9]+/g, ' ').trim();
  }

  function titleOfCard(card) {
    var ps = card.querySelectorAll('p');
    for (var i = 0; i < ps.length; i++) {
      var t = (ps[i].textContent || '').trim();
      if (t.length > 2 && !/^#\d/.test(t)) return t;
    }
    return '';
  }

  // The badge label can disappear while a card is hovered, so prefer the
  // authoritative series list we got from the API (matched by title).
  function seqOfCard(card, byTitle) {
    var t = normTitle(titleOfCard(card));
    if (t && byTitle && Object.prototype.hasOwnProperty.call(byTitle, t)) return byTitle[t];
    var ps = card.querySelectorAll('p');
    for (var i = 0; i < ps.length; i++) {
      var m = (ps[i].textContent || '').trim().match(/^#(\d+(?:\.\d+)?)$/);
      if (m) return parseFloat(m[1]);
    }
    return Infinity;
  }

  function seqOf(v) {
    var n = parseFloat(String(v || '').replace(/[^0-9.]/g, ''));
    return isFinite(n) ? n : Infinity;
  }

  function cardWidth(card) {
    var w = card ? Math.round(card.getBoundingClientRect().width) : 0;
    return w >= 80 && w <= 400 ? w : 192;
  }

  // ---- rendering -------------------------------------------------------

  function el(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text != null) n.textContent = text;
    return n;
  }

  function fmtDate(iso) {
    if (!iso) return '';
    var d = new Date(iso + 'T00:00:00');
    if (isNaN(d)) return iso;
    try {
      return d.toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: 'numeric' });
    } catch (e) {
      return iso;
    }
  }

  function buildCard(book, soon, author) {
    var link = book.asin ? productHref(book.asin) : '';
    var card = el(link ? 'a' : 'div', 'absx-card');
    card.setAttribute('data-absx-card', '');
    card.title = book.title + (book.narrators && book.narrators.length ? '\nNarrated by ' + book.narrators.join(', ') : '');
    if (link) {
      card.href = link;
      card.target = '_blank';
      card.rel = 'noopener noreferrer';
      card.setAttribute('data-absx-href', '');
      card.setAttribute('data-absx-asin', book.asin);
      card.setAttribute('aria-label', (book.title || 'Untitled') + ' — open on Audible');
      card.title += '\nOpen on Audible ↗';
    }

    var cover = el('div', 'absx-cover' + (soon ? ' absx-upcoming' : ''));
    if (book.cover) {
      var img = document.createElement('img');
      img.loading = 'lazy';
      img.alt = '';
      img.src = api(book.cover);
      img.addEventListener('error', function () {
        img.remove();
        cover.classList.add('absx-noimg');
      });
      cover.appendChild(img);
    } else {
      cover.classList.add('absx-noimg');
    }

    if (book.sequence) cover.appendChild(el('span', 'absx-num', '#' + book.sequence));
    cover.appendChild(el('span', 'absx-tag' + (soon ? ' absx-soon' : ''),
      soon ? (book.releaseDate ? 'Coming ' + fmtDate(book.releaseDate) : 'Announced') : 'Not in library'));
    if (link) cover.appendChild(el('span', 'absx-open', 'Audible ↗'));

    card.appendChild(cover);
    card.appendChild(el('p', 'absx-name', book.title || 'Untitled'));
    if (author) card.appendChild(el('p', 'absx-meta', author));
    if (soon && book.releaseDate) card.appendChild(el('p', 'absx-date', 'Coming ' + fmtDate(book.releaseDate)));
    return card;
  }

  function buildShell() {
    var wrap = el('div', 'absx-wrap');
    wrap.setAttribute(MARK, '');
    var spacer = el('div', 'absx-spacer');
    var foot = el('div', 'absx-foot');
    var btn = el('button', 'absx-refresh', '↻ Refresh from Audible');
    btn.type = 'button';
    foot.appendChild(btn);
    wrap.appendChild(spacer);
    wrap.appendChild(foot);
    wrap.__absx = { spacer: spacer, btn: btn, cards: [] };
    return wrap;
  }

  // ---- layout ----------------------------------------------------------

  function setPos(element, x, y) {
    if (!originals.has(element)) {
      originals.set(element, { transform: element.style.transform, position: element.style.position });
      touched.push(element);
    }
    var t = 'translate3d(' + Math.round(x * 100) / 100 + 'px, ' + Math.round(y * 100) / 100 + 'px, 0px)';
    if (element.style.transform !== t) element.style.transform = t;
    if (element.style.position !== 'absolute') element.style.position = 'absolute';
  }

  function setStyleProp(element, prop, value, priority) {
    if (element.style.getPropertyValue(prop) === value) return;
    element.style.setProperty(prop, value, priority || '');
  }

  function restoreOwned() {
    for (var i = 0; i < touched.length; i++) {
      var e = touched[i];
      var o = originals.get(e);
      if (o) {
        e.style.transform = o.transform;
        e.style.position = o.position;
      }
    }
    touched = [];
    originals = new Map();
  }

  // ---- scroll preservation ---------------------------------------------
  //
  // Re-laying out the grid can briefly shrink the scroll container (ABS's own
  // rows collapse before our spacer is sized), which makes the browser clamp
  // scrollTop and the page jump back to the top. Remember where the user was
  // and put it back, including after the next frame.

  function scrollTargets() {
    var out = [];
    var el = document.querySelector('#bookshelf');
    while (el && el !== document.documentElement) {
      if (el.scrollTop) out.push([el, el.scrollTop]);
      el = el.parentElement;
    }
    if (window.scrollY) out.push([window, window.scrollY]);
    return out;
  }

  function restoreScroll(saved) {
    for (var i = 0; i < saved.length; i++) {
      var el = saved[i][0];
      var v = saved[i][1];
      if (el === window) {
        if (Math.abs(window.scrollY - v) > 1) {
          dbg('restore window scroll', window.scrollY, '->', v);
          window.scrollTo(window.scrollX || 0, v);
        }
      } else if (Math.abs(el.scrollTop - v) > 1) {
        dbg('restore scroll', Math.round(el.scrollTop), '->', Math.round(v), el.id || el.className);
        el.scrollTop = v;
      }
    }
  }

  function keepScroll(fn) {
    var saved = scrollTargets();
    var out = fn();
    if (!saved.length) return out;
    restoreScroll(saved);
    requestAnimationFrame(function () { restoreScroll(saved); });
    return out;
  }

  // The deepest ancestor of the grid that actually scrolls.
  function scrollTargetEl() {
    var el = document.querySelector('#bookshelf');
    while (el && el !== document.documentElement) {
      if (el.scrollHeight > el.clientHeight + 2) return el;
      el = el.parentElement;
    }
    var doc = document.scrollingElement || document.documentElement;
    return doc && doc.scrollHeight > doc.clientHeight + 2 ? doc : null;
  }

  var scrollMemory = { seriesId: null, top: 0 };
  var lastUserScroll = 0;
  var userActedAt = 0;
  var reclaimBudget = 0;
  var reclaimWindowStart = 0;

  ['wheel', 'touchstart', 'touchmove', 'keydown', 'pointerdown'].forEach(function (ev) {
    window.addEventListener(ev, function () { userActedAt = Date.now(); }, { passive: true, capture: true });
  });

  function rememberScroll() {
    var el = scrollTargetEl();
    if (!el || !currentSeries) return;
    scrollMemory = { seriesId: currentSeries, top: el.scrollTop || 0 };
    lastUserScroll = Date.now();
  }

  // ABS re-renders the grid — and zeroes the scroll offset — when our layout
  // changes its row structure. If the jump was not caused by the reader, undo it.
  function reclaimScroll() {
    if (!scrollMemory.top || scrollMemory.seriesId !== currentSeries) return false;
    if (Date.now() - userActedAt < 300) return false;
    var now = Date.now();
    if (now - reclaimWindowStart > 1500) {
      reclaimWindowStart = now;
      reclaimBudget = 5;
    }
    if (reclaimBudget <= 0) return false;
    var el = scrollTargetEl();
    if (!el || el.scrollTop >= scrollMemory.top - 60) return false;
    reclaimBudget--;
    dbg('reclaim scroll', Math.round(el.scrollTop), '->', Math.round(scrollMemory.top));
    el.scrollTop = scrollMemory.top;
    return true;
  }

  function restoreRemembered() {
    if (!currentSeries || scrollMemory.seriesId !== currentSeries || scrollMemory.top <= 0) return;
    var el = scrollTargetEl();
    if (el && el.scrollTop < scrollMemory.top - 2) el.scrollTop = scrollMemory.top;
  }

  function applyLayout(wrap, data) {
    var shelf = document.querySelector('#bookshelf');
    if (!shelf) return false;
    return keepScroll(function () { return layout(wrap, data); });
  }

  function layout(wrap, data) {
    var shelf = document.querySelector('#bookshelf');
    if (!shelf) return false;

    var owned = ownedCards();
    var byTitle = {};
    (data.owned || []).forEach(function (o) { byTitle[normTitle(o.title)] = seqOf(o.sequence); });
    var ownedSeq = {};
    var items = [];
    owned.forEach(function (c) {
      var s = seqOfCard(c, byTitle);
      if (isFinite(s)) ownedSeq[s] = true;
      items.push({ owned: c, seq: s, order: items.length });
    });

    var wanted = [];
    (data.missing || []).forEach(function (b) { wanted.push({ b: b, soon: false }); });
    (data.upcoming || []).forEach(function (b) { wanted.push({ b: b, soon: true }); });
    wanted = wanted.filter(function (x) { return !ownedSeq[seqOf(x.b.sequence)]; });

    var grid = wrap.__absx;

    // Nothing to add to this series: leave ABS's grid completely untouched.
    // Repositioning cards we do not need to move is pure risk (and was the
    // cause of piled-up cards on complete series).
    if (!wanted.length) {
      if (grid.key) {
        grid.cards.forEach(function (c) { c.remove(); });
        grid.cards = [];
        grid.key = '';
      }
      if (grid.spacer.style.height) grid.spacer.style.height = '0px';
      wrap.classList.remove('absx-pending');
      teardown(shelf);
      dbg('nothing to add, stock grid kept');
      return true;
    }

    activate(shelf);

    if (!items.length) return false;

    // Cards are only rebuilt when the data changes; layout runs independently.
    var key = data.status + '|' + wanted.map(function (x) {
      return (x.soon ? 'u' : 'm') + x.b.sequence + ':' + x.b.asin;
    }).join(',');
    if (grid.key !== key) {
      grid.cards.forEach(function (c) { c.remove(); });
      grid.cards = wanted.map(function (x) {
        var c = buildCard(x.b, x.soon, data.author || '');
        wrap.appendChild(c);
        return c;
      });
      grid.key = key;
      lastSignature = '';
    }
    wanted.forEach(function (x, i) {
      items.push({ owned: null, seq: seqOf(x.b.sequence), order: owned.length + i, card: grid.cards[i] });
    });

    items.sort(function (a, b) {
      if (a.seq !== b.seq) return a.seq < b.seq ? -1 : 1;
      if (!!a.owned !== !!b.owned) return a.owned ? -1 : 1;
      return a.order - b.order;
    });

    var probeCard = owned[0];
    var w = cardWidth(probeCard);
    var h = probeCard ? Math.round(probeCard.getBoundingClientRect().height) : 0;
    // ABS mounts its cards in stages (skeleton -> card). Positioning while a
    // card has no height yet produces an overlapping grid, so wait for it.
    if (h < 100 || w < 80) {
      wrap.classList.add('absx-pending');
      dbg('cards not measured yet', w + 'x' + h);
      return true;
    }
    wrap.classList.remove('absx-pending');
    var gap = 24;

    var shelfPadL = parseFloat(getComputedStyle(shelf).paddingLeft) || 0;
    var firstRow = shelf.querySelector('[id^="shelf-"]');
    var rowPadL = firstRow ? parseFloat(getComputedStyle(firstRow).paddingLeft) || 0 : 32;
    var rowPadR = firstRow ? parseFloat(getComputedStyle(firstRow).paddingRight) || 0 : 32;
    var rowWidth = firstRow ? firstRow.clientWidth : shelf.clientWidth;
    var avail = Math.max(w, rowWidth - rowPadL - rowPadR);

    var cols = Math.max(1, Math.floor((avail + gap) / (w + gap)));
    var usedW = cols * w + (cols - 1) * gap;
    var x0 = shelfPadL + rowPadL + Math.max(0, (avail - usedW) / 2);
    var padTop = parseFloat(getComputedStyle(shelf).paddingTop) || 0;
    var y0 = padTop + 16;
    var pitch = h + 16;

    var rows = Math.ceil(items.length / cols);

    setStyleProp(wrap, '--absx-w', w + 'px');
    if (probeCard) {
      var allP = probeCard.querySelectorAll('p');
      if (allP.length) {
        setStyleProp(wrap, '--absx-title', getComputedStyle(allP[0]).fontSize || '14.4px');
        setStyleProp(wrap, '--absx-meta', getComputedStyle(allP[allP.length - 1]).fontSize || '12.8px');
      }
      var cover = probeCard.querySelector('[id^="cover-area"]');
      if (cover) setStyleProp(wrap, '--absx-radius', (parseFloat(getComputedStyle(cover).borderTopLeftRadius) || 14) + 'px');
    }

    var totalBottom = y0 + (rows - 1) * pitch + h;
    var spacerHeight = Math.max(0, totalBottom + 34 - padTop) + 'px';
    if (grid.spacer.style.height !== spacerHeight) grid.spacer.style.height = spacerHeight;

    for (var i = 0; i < items.length; i++) {
      var it = items[i];
      var cardEl = it.owned || it.card;
      if (!cardEl) continue;
      var col = i % cols;
      var row = Math.floor(i / cols);
      setPos(cardEl, x0 + col * (w + gap), y0 + row * pitch);
    }
    dbg('layout', items.length, 'cards,', cols, 'cols, card', w + 'x' + h, ', spacer', spacerHeight);
    reclaimScroll();
    return true;
  }

  function teardown(shelf) {
    dbg('teardown', shelf ? 'shelf present' : 'no shelf');
    keepScroll(function () {
      restoreOwned();
      lastSignature = '';
      if (shelf) shelf.classList.remove(LAYOUT_CLASS);
    });
  }

  // ---- loading ---------------------------------------------------------

  function countOwned() {
    return ownedCards().length;
  }

  function activate(shelf) {
    if (shelf && !shelf.classList.contains(LAYOUT_CLASS)) shelf.classList.add(LAYOUT_CLASS);
  }

  function load(seriesId, wrap, force, attempt) {
    attempt = attempt || 0;
    var cached = memo.get(seriesId);
    if (!force && cached && Date.now() - cached.at < 5 * 60 * 1000 && cached.data.ownedCount === countOwned()) {
      var ok = applyLayout(wrap, cached.data);
      if (!ok) { teardown(document.querySelector('#bookshelf')); wrap.remove(); }
      return;
    }

    var t = token();
    if (!t) { teardown(document.querySelector('#bookshelf')); wrap.remove(); return; }

    var url = api('api/series/' + encodeURIComponent(seriesId) + (force ? '/refresh' : ''));
    var btn = wrap.__absx.btn;
    btn.disabled = true;

    fetch(url, { method: force ? 'POST' : 'GET', headers: { Authorization: 'Bearer ' + t }, credentials: 'omit' })
      .then(function (r) {
        if (r.status === 401 && attempt === 0) {
          // The ABS access token rotates hourly; wait for its refresh and retry.
          return new Promise(function (resolve) {
            setTimeout(function () { resolve(load(seriesId, wrap, force, 1)); }, 1200);
          }).then(function () { return null; });
        }
        if (!r.ok) throw new Error('http ' + r.status);
        return r.json();
      })
      .then(function (data) {
        if (!data) return;
        memo.set(seriesId, { at: Date.now(), data: data });
        if (applyLayout(wrap, data)) {
          activate(document.querySelector('#bookshelf'));
          btn.title = 'Re-check this series on Audible';
        } else {
          teardown(document.querySelector('#bookshelf'));
          wrap.remove();
        }
      })
      .catch(function () {
        var c = memo.get(seriesId);
        if (c && applyLayout(wrap, c.data)) return;
        teardown(document.querySelector('#bookshelf'));
        wrap.remove();
      })
      .then(function () { btn.disabled = false; });
  }

  // ---- sync loop -------------------------------------------------------

  function place(wrap) {
    var shelf = document.querySelector('#bookshelf') || document.querySelector('.nh-with-series-header') || document.querySelector('.page');
    if (!shelf) return false;
    if (wrap.parentElement === shelf) return true;
    try { shelf.appendChild(wrap); } catch (e) { return false; }
    return true;
  }

  function sync() {
    lastRun = Date.now();
    observeShelf();
    var r = route();
    var wrap = document.querySelector('[' + MARK + ']');
    var shelf = document.querySelector('#bookshelf');

    if (!r) {
      if (wrap) wrap.remove();
      teardown(shelf);
      currentSeries = null;
      return;
    }

    if (wrap && currentSeries === r.seriesId) {
      place(wrap);
      // ABS may have re-laid out its own cards; re-apply ours.
      var cached = memo.get(r.seriesId);
      if (cached && !applyLayout(wrap, cached.data)) {
        teardown(shelf);
        wrap.remove();
        currentSeries = null;
      }
      return;
    }

    if (wrap) wrap.remove();
    teardown(shelf);
    var sameSeries = currentSeries === r.seriesId;
    dbg('rebuild grid', r.seriesId, 'sameSeries=', sameSeries);
    currentSeries = r.seriesId;
    installStyle();
    var fresh = buildShell();
    if (!place(fresh)) return;
    fresh.__absx.btn.addEventListener('click', function () { load(r.seriesId, fresh, true, 0); });
    load(r.seriesId, fresh, false, 0);
    // If ABS re-created the grid, the offset was lost with the old element.
    if (sameSeries) {
      requestAnimationFrame(restoreRemembered);
      setTimeout(restoreRemembered, 250);
    } else {
      scrollMemory = { seriesId: r.seriesId, top: 0 };
    }
  }

  var scheduled = false;
  function schedule() {
    if (scheduled) return;
    scheduled = true;
    requestAnimationFrame(function () {
      scheduled = false;
      sync();
    });
  }

  // While the page is scrolling, ABS rewrites its own row styles on every
  // frame. Re-laying out in the middle of that fight makes the grid (and the
  // scroll offset) jump, so wait until scrolling has settled.
  function noteScroll() {
    scrolling = true;
    rememberScroll();
    clearTimeout(scrollTimer);
    scrollTimer = setTimeout(function () {
      scrolling = false;
      schedule();
    }, 140);
  }

  var reclaiming = false;
  function onScrollEvent() {
    if (!reclaiming) {
      reclaiming = true;
      try {
        reclaimScroll();
      } finally {
        reclaiming = false;
      }
    }
    noteScroll();
  }

  function scheduleUnlessScrolling() {
    if (scrolling) {
      noteScroll();
      return;
    }
    schedule();
  }

  ['pushState', 'replaceState'].forEach(function (name) {
    var orig = history[name];
    if (!orig) return;
    history[name] = function () {
      var out = orig.apply(this, arguments);
      setTimeout(schedule, 60);
      return out;
    };
  });
  window.addEventListener('popstate', function () { setTimeout(schedule, 60); });
  window.addEventListener('resize', function () {
    lastSignature = ''; // force a re-measure
    schedule();
  });
  window.addEventListener('scroll', onScrollEvent, { passive: true, capture: true });

  var mo = new MutationObserver(function () { scheduleUnlessScrolling(); });
  function observe() {
    if (document.body) mo.observe(document.body, { childList: true, subtree: true });
  }
  if (document.body) observe();
  else document.addEventListener('DOMContentLoaded', observe);

  // ABS rewrites its cards' inline transforms when it re-lays out; watch only
  // the bookshelf so we can restore our interleaved positions quickly.
  var shelfMo = new MutationObserver(function () { scheduleUnlessScrolling(); });
  var observedShelf = null;
  function observeShelf() {
    var shelf = document.querySelector('#bookshelf');
    if (!shelf || shelf === observedShelf) return;
    observedShelf = shelf;
    shelfMo.observe(shelf, { childList: true, subtree: true, attributes: true, attributeFilter: ['style'] });
    shelf.addEventListener('scroll', onScrollEvent, { passive: true });
  }

  probeRegion();
  document.addEventListener('DOMContentLoaded', schedule);
  setInterval(function () {
    if (document.hidden) return;
    var r = route();
    if (r && r.seriesId !== currentSeries) schedule();
    else if (r && !document.querySelector('[' + MARK + ']') && Date.now() - lastRun > 1500) schedule();
  }, 1500);

  schedule();
})();
