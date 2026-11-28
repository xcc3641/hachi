/*! hachi web tracker: a small re-implementation of the Umami tracker
 * protocol (POST /api/send) for hachi. Behaviour follows Umami's
 * src/tracker/index.ts, MIT License, Copyright (c) 2022 Umami Software, Inc.
 * See NOTICE. */
(function (window) {
  var screen = window.screen, navigator = window.navigator, location = window.location,
    document = window.document, history = window.history;
  var script = document.currentScript;
  if (!script) return;
  var attr = function (k) { return script.getAttribute('data-' + k); };
  var website = attr('website-id');
  var hostUrl = attr('host-url');
  var tag = attr('tag') || undefined;
  var autoTrack = attr('auto-track') !== 'false';
  var dnt = attr('do-not-track') === 'true';
  var excludeSearch = attr('exclude-search') === 'true';
  var excludeHash = attr('exclude-hash') === 'true';
  var beforeSend = attr('before-send');
  // Running next to Umami's own tracker: leave window.umami to it and copy
  // every umami.track / umami.identify call to hachi as well.
  var mirror = attr('mirror-umami') === 'true';
  var domain = attr('domains') || '';
  var domains = domain.split(',').map(function (d) { return d.trim(); });
  var host = hostUrl || script.src.split('/').slice(0, -1).join('/');
  var endpoint = host.replace(/\/$/, '') + '/api/send';
  var screenSize = screen.width + 'x' + screen.height;
  var origin = location.origin;
  var eventAttr = 'data-umami-event';
  var eventRegex = /data-umami-event-([\w-_]+)/;
  var storage;
  try { storage = window.localStorage; } catch (e) { /* blocked */ }

  var normalize = function (raw) {
    if (!raw) return raw;
    try {
      var u = new URL(raw, location.href);
      if (excludeSearch) u.search = '';
      if (excludeHash) u.hash = '';
      return u.toString();
    } catch (e) { return raw; }
  };
  var stripOrigin = function (u) {
    return u && (u === origin || u.indexOf(origin + '/') === 0) ? u.slice(origin.length) : u;
  };

  var currentUrl = normalize(location.href);
  var currentRef = normalize(document.referrer);
  var identity, disabled = false, initialized = false;

  var payload = function () {
    return {
      website: website, screen: screenSize, language: navigator.language, title: document.title,
      hostname: location.hostname, url: currentUrl, referrer: stripOrigin(currentRef), tag: tag,
      id: identity
    };
  };
  var hasDNT = function () {
    var v = window.doNotTrack || navigator.doNotTrack || navigator.msDoNotTrack;
    return v === 1 || v === '1' || v === 'yes';
  };
  var off = function () {
    return disabled || !website || (storage && storage.getItem('umami.disabled')) ||
      (domain && domains.indexOf(location.hostname) < 0) || (dnt && hasDNT());
  };

  var send = function (body, type) {
    if (off() || !body) return Promise.resolve();
    type = type || 'event';
    try {
      var cb = beforeSend && window[beforeSend];
      if (typeof cb === 'function') {
        return Promise.resolve(cb(type, body)).then(function (b) { return post(b, type); }, function () {});
      }
    } catch (e) { return Promise.resolve(); }
    return post(body, type);
  };
  var post = function (body, type) {
    if (!body) return Promise.resolve();
    try {
      // text/plain keeps this a CORS "simple request" (no preflight).
      return fetch(endpoint, {
        method: 'POST', keepalive: true, credentials: 'omit',
        headers: { 'Content-Type': 'text/plain' },
        body: JSON.stringify({ type: type, payload: body })
      }).then(function (r) { return r.json(); }).then(function (d) {
        if (d && d.disabled) disabled = true;
      }).catch(function () {});
    } catch (e) { return Promise.resolve(); }
  };

  var track = function (name, data) {
    if (typeof name === 'string') {
      var p = payload(); p.name = name; p.data = data; return send(p);
    }
    if (typeof name === 'object' && name) return send(Object.assign({}, name));
    if (typeof name === 'function') return send(name(payload()));
    return send(payload());
  };

  var identify = function (id, data) {
    var next = typeof id === 'string' ? id : id && id.id;
    if (next !== undefined) identity = next;
    var p = payload(); p.data = typeof id === 'object' ? id : data;
    return send(p, 'identify');
  };

  var onPush = function (state, title, url) {
    if (!url) return;
    currentRef = currentUrl;
    currentUrl = normalize(url.toString());
    if (currentUrl !== currentRef) setTimeout(track, 300);
  };
  var hook = function (method) {
    var orig = history[method];
    history[method] = function () {
      var result = orig.apply(this, arguments);
      onPush.apply(null, arguments);
      return result;
    };
  };

  var trackElement = function (el) {
    var name = el.getAttribute(eventAttr);
    if (!name) return Promise.resolve();
    var data = {};
    el.getAttributeNames().forEach(function (n) {
      var m = n.match(eventRegex);
      if (m) data[m[1]] = el.getAttribute(n);
    });
    return track(name, data);
  };
  var onClick = function (e) {
    var t = e.target;
    if (!t || typeof t.closest !== 'function') return;
    var el = t.closest('[' + eventAttr + ']');
    if (!el) return;
    // With Umami on the page its own click handler owns the navigation;
    // keepalive lets this request outlive the page.
    if (el.tagName === 'A' && el.href && !mirror) {
      var href = el.href, target = el.target;
      var external = target === '_blank' || e.ctrlKey || e.shiftKey || e.metaKey || (e.button && e.button === 1);
      if (!external) e.preventDefault();
      return trackElement(el).then(function () {
        if (!external) (target === '_top' ? window.top.location : location).href = href;
      });
    }
    trackElement(el);
  };

  var init = function () {
    if (initialized || document.readyState !== 'complete') return;
    initialized = true;
    track();
    hook('pushState');
    hook('replaceState');
    document.addEventListener('click', onClick, true);
  };

  var own = { track: track, identify: identify };
  var wrap = function (u) {
    if (!u || u === own || u.__hachi) return u;
    var copy = function (name, mine) {
      var theirs = u[name];
      if (typeof theirs !== 'function') return;
      u[name] = function () {
        var r = theirs.apply(u, arguments);
        try { mine.apply(null, arguments); } catch (e) { /* never break the page */ }
        return r;
      };
    };
    copy('track', track);
    copy('identify', identify);
    try { Object.defineProperty(u, '__hachi', { value: true }); } catch (e) { /* frozen */ }
    return u;
  };
  if (!mirror) {
    if (!window.umami) window.umami = own;
  } else if (window.umami) {
    wrap(window.umami);
  } else {
    // Umami loads later: catch its `window.umami = {…}`. If it never comes
    // (blocked), page calls go to hachi alone, as after the switch.
    var held;
    try {
      Object.defineProperty(window, 'umami', {
        configurable: true, enumerable: true,
        get: function () { return held; },
        set: function (v) { held = wrap(v); }
      });
      var fallback = function () { if (!held) held = own; };
      if (document.readyState === 'complete') setTimeout(fallback, 3000);
      else window.addEventListener('load', fallback);
    } catch (e) { window.umami = own; }
  }
  if (autoTrack && !off()) {
    if (document.readyState === 'complete') init();
    else document.addEventListener('readystatechange', init, true);
  }
})(window);
