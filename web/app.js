/*
 * abs-series-ext UI script (v2).
 *
 * The missing/upcoming volumes are now injected into Audiobookshelf's own API
 * responses (see merge.go), so ABS renders, sorts, paginates and styles those
 * cards itself. This script only decorates them: dimming, the "Not in library" /
 * "Coming <date>" tag, the Audible link and a refresh button.
 *
 * It never positions a card. If it does nothing, the page is still correct.
 */
(function () {
  'use strict';
  if (window.__absSeriesExt) return;
  window.__absSeriesExt = true;

  var script = document.currentScript;
  var BASE = new URL('.', (script && script.src) || location.href); // .../series-ext/
  var STYLE_ID = 'abs-series-ext-style';
  var GAP_PREFIX = 'absx-';

  var DEBUG = /(\?|&)absx-debug=1/.test(location.search);
  function dbg() {
    if (!DEBUG || !window.console) return;
    console.log.apply(console, ['[absx]'].concat([].slice.call(arguments)));
  }

  function api(path) {
    return new URL(path, BASE).toString();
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
    return {
      libraryId: decodeURIComponent(m[1]),
      seriesId: decodeURIComponent(m[2])
    };
  }

  // ---- Audible links ----------------------------------------------------

  var audibleWww = 'www.audible.com';

  function productHref(asin) {
    // ipRedirectOverride stops Audible bouncing non-US visitors to their local
    // storefront home page (which drops the /pd/ path entirely).
    return 'https://' + audibleWww + '/pd/' + encodeURIComponent(asin) + '?ipRedirectOverride=true';
  }

  var regionProbe = null;
  function probeRegion() {
    if (regionProbe) return;
    regionProbe = fetch(api('api/health'))
      .then(function (r) { return r.json(); })
      .then(function (j) {
        var host = String((j && j.region) || '').replace(/^api\./, 'www.');
        if (/^www\.audible\.[a-z.]+$/.test(host)) audibleWww = host;
      })
      .catch(function () {});
  }

  // ---- styling ----------------------------------------------------------

  function installStyle() {
    if (document.getElementById(STYLE_ID)) return;
    var css = [
      /* the cover of a gap card is dimmed and outlined; ABS keeps its layout */
      '.absx-gap [id^="cover-area"], .absx-gap .absx-coverarea{position:relative}',
      '.absx-gap img{filter:grayscale(.55) brightness(.66) !important;transition:filter .15s}',
      '.absx-gap:hover img{filter:grayscale(.25) brightness(.85) !important}',
      '.absx-gap [id^="cover-area"]{outline:1px dashed rgba(255,255,255,.28);outline-offset:2px;border-radius:14px}',
      '.absx-gap.absx-soon [id^="cover-area"]{outline-color:rgba(227,189,125,.5)}',
      '.absx-gap.absx-soon img{filter:grayscale(.3) brightness(.8) !important}',
      /* a gap card has nothing to play or edit */
      '.absx-gap [id^="cover-area"] .absolute.inset-0{display:none !important}',
      /* tag + link hint, drawn over the cover */
      '.absx-gap [id^="cover-area"]::after{content:attr(data-absx-tag);position:absolute;left:0;right:0;bottom:0;',
      '  text-align:center;font-weight:500;font-size:11px;line-height:20px;padding:3px 6px;',
      '  background:rgba(0,0,0,.82);color:#f3efe7;pointer-events:none;z-index:3}',
      '.absx-gap.absx-soon [id^="cover-area"]::after{color:#f0cd92}',
      '.absx-gap [id^="cover-area"]::before{content:"Audible \\2197";position:absolute;top:8px;left:10px;',
      '  font-size:11px;line-height:19px;padding:0 6px;border-radius:6px;background:rgba(0,0,0,.9);',
      '  color:#fff;opacity:0;transition:opacity .12s;pointer-events:none;z-index:3}',
      '.absx-gap:hover [id^="cover-area"]::before{opacity:1}',
      '.absx-gap{cursor:pointer}'
    ].join('');
    var st = document.createElement('style');
    st.id = STYLE_ID;
    st.textContent = css;
    (document.head || document.documentElement).appendChild(st);
  }

  // ---- decorating ABS's own cards --------------------------------------

  var books = {}; // asin -> book
  var currentSeries = null;
  var requested = null;

  function gapAsinOfCard(card) {
    var img = card.querySelector('img[src*="/api/items/' + GAP_PREFIX + '"]');
    if (img) {
      var m = img.getAttribute('src').match(/\/api\/items\/(absx-[A-Za-z0-9]+)/);
      if (m) return m[1].substring(GAP_PREFIX.length);
    }
    var link = card.querySelector('a[href*="/item/' + GAP_PREFIX + '"]');
    if (link) {
      var m2 = link.getAttribute('href').match(/\/item\/(absx-[A-Za-z0-9]+)/);
      if (m2) return m2[1].substring(GAP_PREFIX.length);
    }
    if (card.id && card.id.indexOf(GAP_PREFIX) === 0) return card.id.substring(GAP_PREFIX.length);
    return null;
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

  function tagFor(book) {
    if (!book) return 'Not in library';
    if (book.upcoming) return book.releaseDate ? 'Coming ' + fmtDate(book.releaseDate) : 'Announced';
    if (book.ebookOnly) return 'Audiobook missing';
    return 'Not in library';
  }

  function decorate() {
    var shelf = document.getElementById('bookshelf');
    if (!shelf) return 0;
    var cards = shelf.querySelectorAll('img[src*="/api/items/' + GAP_PREFIX + '"], a[href*="/item/' + GAP_PREFIX + '"]');
    var marked = 0;
    for (var i = 0; i < cards.length; i++) {
      var card = cards[i].closest('[id^="book-card"], .book-card') || cards[i].parentElement;
      if (!card) continue;
      var asin = gapAsinOfCard(card);
      if (!asin) continue;
      var book = books[asin];
      var cover = card.querySelector('[id^="cover-area"]');
      if (!card.classList.contains('absx-gap')) card.classList.add('absx-gap');
      if (book && book.upcoming) card.classList.add('absx-soon');
      if (cover) {
        var tag = tagFor(book);
        if (cover.getAttribute('data-absx-tag') !== tag) cover.setAttribute('data-absx-tag', tag);
      }
      if (!card.getAttribute('data-absx-asin')) card.setAttribute('data-absx-asin', asin);
      if (!card.getAttribute('aria-label')) {
        card.setAttribute('aria-label', ((book && book.title) || asin) + ' - open on Audible');
      }
      marked++;
    }
    return marked;
  }

  // ---- data (served from the worker's database) -------------------------

  function loadSeries(seriesId) {
    var t = token();
    if (!t) return Promise.resolve(null);
    return fetch(api('api/series/' + encodeURIComponent(seriesId)), {
      headers: { Authorization: 'Bearer ' + t },
      credentials: 'omit'
    })
      .then(function (r) { return r.ok ? r.json() : null; })
      .then(function (data) {
        if (!data) return null;
        books = {};
        (data.missing || []).forEach(function (b) { books[b.asin] = b; });
        (data.upcoming || []).forEach(function (b) { b.upcoming = true; books[b.asin] = b; });
        dbg('series data', (data.missing || []).length, 'missing,', (data.upcoming || []).length, 'upcoming');
        return data;
      })
      .catch(function () { return null; });
  }

  // ---- grid guard -------------------------------------------------------

  // ABS positions the cards from the width it measured for a card. When that
  // measurement is missed (page load / resize / theme rebuild race on a narrow
  // window) it measures 0, computes "20 cards per shelf" and stacks every card
  // in one shelf a few pixels apart instead of in a grid. Detect that and ask
  // ABS to measure again and rebuild the shelf once.
  var lastGridFix = 0;

  function fixGrid() {
    var shelf = document.getElementById('bookshelf');
    if (!shelf) return;
    var vm = shelf.__vue__;
    if (!vm || typeof vm.setCardSize !== 'function' || typeof vm.executeRebuild !== 'function') return;

    var cardW = typeof vm.cardWidth === 'number' ? vm.cardWidth : 0;
    var eps = typeof vm.entitiesPerShelf === 'number' ? vm.entitiesPerShelf : 0;
    // cheap pre-check so this stays free on a healthy page
    var suspicious = cardW < 40 || (cardW > 0 && eps > 0 && eps * cardW > shelf.clientWidth * 2);
    if (!suspicious) return;

    var cards = shelf.querySelectorAll('[id^="book-card-"]');
    if (cards.length < 2) return;
    var first = cards[0].getBoundingClientRect();
    if (first.width < 40) return; // not laid out yet
    var stacked = false;
    for (var i = 1; i < cards.length; i++) {
      var b = cards[i].getBoundingClientRect();
      if (Math.abs(b.top - first.top) < 8 && Math.abs(b.left - first.left) < 40) {
        stacked = true;
        break;
      }
    }
    if (!stacked) return;
    if (Date.now() - lastGridFix < 4000) return;
    lastGridFix = Date.now();
    dbg('cards are stacked (measured width ' + cardW + '), re-measuring');
    Promise.resolve(vm.setCardSize())
      .then(function () { vm.executeRebuild(); })
      .catch(function () {});
  }

  // ---- clicks -----------------------------------------------------------

  document.addEventListener(
    'click',
    function (e) {
      var card = e.target && e.target.closest ? e.target.closest('.absx-gap, [data-absx-asin]') : null;
      if (!card) return;
      var asin = card.getAttribute('data-absx-asin') || gapAsinOfCard(card);
      if (!asin) return;
      e.preventDefault();
      e.stopPropagation();
      window.open(productHref(asin), '_blank', 'noopener');
    },
    true
  );

  // ---- sync loop --------------------------------------------------------

  var scheduled = false;
  function schedule() {
    if (scheduled) return;
    scheduled = true;
    requestAnimationFrame(function () {
      scheduled = false;
      sync();
    });
  }

  function sync() {
    installStyle();
    probeRegion();
    fixGrid();

    var r = route();
    if (!r) {
      currentSeries = null;
      requested = null;
      return;
    }

    if (r.seriesId !== currentSeries) {
      currentSeries = r.seriesId;
      books = {};
    }
    // One metadata fetch per series visit; the payload comes from SQLite.
    if (requested !== r.seriesId) {
      requested = r.seriesId;
      var id = r.seriesId;
      loadSeries(id).then(function () {
        if (currentSeries === id) decorate();
      });
    }
    decorate();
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

  var mo = new MutationObserver(function () { schedule(); });
  function observe() {
    if (document.body) mo.observe(document.body, { childList: true, subtree: true });
  }
  if (document.body) observe();
  else document.addEventListener('DOMContentLoaded', observe);

  document.addEventListener('DOMContentLoaded', schedule);
  setInterval(function () {
    if (document.hidden) return;
    var r = route();
    if (!r) return;
    fixGrid();
    if (r.seriesId !== currentSeries || !document.querySelector('.absx-gap')) schedule();
  }, 1500);

  window.addEventListener('resize', function () { setTimeout(fixGrid, 400); });

  schedule();
})();
