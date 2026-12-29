/* Delta Agent documentation: theme, navigation, copy buttons, TOC and search.
   No dependencies, and no network requests but for the home page's film;
   everything runs from file:// too. */
(function () {
  "use strict";

  function onReady(fn) {
    if (document.readyState === "loading") {
      document.addEventListener("DOMContentLoaded", fn, { once: true });
    } else {
      fn();
    }
  }

  function rootPrefix() {
    var root = document.documentElement.dataset.root || "";
    return root;
  }

  function effectiveTheme() {
    var explicit = document.documentElement.dataset.theme;
    if (explicit === "light" || explicit === "dark") return explicit;
    return window.matchMedia && window.matchMedia("(prefers-color-scheme: light)").matches ? "light" : "dark";
  }

  function initTheme() {
    var button = document.querySelector("[data-theme-toggle]");
    if (!button) return;
    function update() {
      var next = effectiveTheme() === "light" ? "dark" : "light";
      button.setAttribute("aria-label", "Switch to " + next + " theme");
      button.setAttribute("title", "Switch to " + next + " theme");
    }
    update();
    button.addEventListener("click", function () {
      var next = effectiveTheme() === "light" ? "dark" : "light";
      document.documentElement.dataset.theme = next;
      try {
        localStorage.setItem("delta-agent-docs-theme", next);
      } catch (e) {}
      update();
    });
  }

  function initNav() {
    var button = document.querySelector("[data-nav-toggle]");
    var sidebar = document.getElementById("site-nav");
    var scrim = document.querySelector("[data-nav-close]");
    if (!button || !sidebar || !scrim) return;

    function setOpen(open) {
      document.body.classList.toggle("nav-open", open);
      button.setAttribute("aria-expanded", open ? "true" : "false");
      button.setAttribute("aria-label", open ? "Close navigation" : "Open navigation");
      scrim.hidden = !open;
      if (open) {
        var first = sidebar.querySelector("a");
        if (first) first.focus();
      } else if (document.activeElement && sidebar.contains(document.activeElement)) {
        button.focus();
      }
    }

    button.addEventListener("click", function () {
      setOpen(!document.body.classList.contains("nav-open"));
    });
    scrim.addEventListener("click", function () {
      setOpen(false);
    });
    sidebar.addEventListener("click", function (event) {
      if (event.target.closest("a") && window.matchMedia("(max-width: 900px)").matches) {
        setOpen(false);
      }
    });
    document.addEventListener("keydown", function (event) {
      if (event.key === "Escape" && document.body.classList.contains("nav-open")) {
        setOpen(false);
      }
    });
    window.addEventListener("resize", function () {
      if (window.innerWidth > 900 && document.body.classList.contains("nav-open")) {
        document.body.classList.remove("nav-open");
        button.setAttribute("aria-expanded", "false");
        scrim.hidden = true;
      }
    });
  }

  function copyText(text, done) {
    function fallback() {
      var area = document.createElement("textarea");
      area.value = text;
      area.setAttribute("readonly", "");
      area.style.position = "fixed";
      area.style.opacity = "0";
      document.body.appendChild(area);
      area.select();
      var ok = false;
      try {
        ok = document.execCommand("copy");
      } catch (e) {
        ok = false;
      }
      area.remove();
      done(ok);
    }
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(function () {
        done(true);
      }, fallback);
    } else {
      fallback();
    }
  }

  function flashButton(button, ok) {
    var original = button.dataset.originalLabel || button.textContent;
    button.dataset.originalLabel = original;
    button.textContent = ok ? "Copied" : "Copy failed";
    window.clearTimeout(button._copyTimer);
    button._copyTimer = window.setTimeout(function () {
      button.textContent = original;
    }, 1600);
  }

  // The film on the home page plays by itself, silently, with a button to
  // pause it. With reduced motion or data saving it waits for that button.
  // Without this script the browser's own controls stay.
  function initHeroVideo() {
    var video = document.querySelector("[data-hero-video]");
    var button = document.querySelector("[data-hero-video-toggle]");
    if (!video || !button) return;
    var wanted = false;
    var loading = null;

    function update() {
      button.textContent = wanted ? "Pause" : "Play";
      button.setAttribute("aria-label", wanted ? "Pause the video" : "Play the video");
    }

    // Safari asks for a film in byte ranges, which the site's host does not
    // serve, so the whole file is fetched first. From disk it plays as it is.
    function load() {
      if (loading) return loading;
      loading =
        location.protocol === "file:"
          ? Promise.resolve()
          : fetch(video.src)
              .then(function (response) {
                if (!response.ok) throw new Error("film: " + response.status);
                return response.blob();
              })
              .then(function (film) {
                video.src = URL.createObjectURL(film);
              })
              .catch(function () {
                // The browser may still manage with the plain address.
              });
      return loading;
    }

    function setPlaying(on) {
      wanted = on;
      update();
      if (!on) {
        video.pause();
        return;
      }
      load()
        .then(function () {
          if (wanted) return video.play();
        })
        .catch(function () {
          // Refused, for example in low power mode, or paused before it began.
          if (video.paused) {
            wanted = false;
            update();
          }
        });
    }

    video.controls = false;
    video.muted = true;
    button.hidden = false;
    button.addEventListener("click", function () {
      setPlaying(!wanted);
    });
    // The browser or a media key can pause and resume it as well.
    video.addEventListener("pause", function () {
      wanted = false;
      update();
    });
    video.addEventListener("play", function () {
      wanted = true;
      update();
    });
    update();
    var still = window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    var saving = navigator.connection && navigator.connection.saveData;
    if (!still && !saving) setPlaying(true);
  }

  function initCopyButtons() {
    document.querySelectorAll("[data-copy]").forEach(function (button) {
      button.addEventListener("click", function () {
        var box = button.closest(".install-box, .install-command") || button.parentElement;
        var code = box ? box.querySelector("code") : null;
        var text = code ? code.textContent.trim() : "";
        if (!text) return;
        copyText(text, function (ok) {
          flashButton(button, ok);
        });
      });
    });

    document.querySelectorAll(".prose pre").forEach(function (pre) {
      if (pre.parentElement && pre.parentElement.classList.contains("code-wrap")) return;
      var wrap = document.createElement("div");
      wrap.className = "code-wrap";
      pre.parentNode.insertBefore(wrap, pre);
      wrap.appendChild(pre);
      var button = document.createElement("button");
      button.type = "button";
      button.className = "code-copy";
      button.textContent = "Copy";
      button.setAttribute("aria-label", "Copy code block");
      button.addEventListener("click", function () {
        var code = pre.querySelector("code");
        var text = code ? code.textContent : pre.textContent;
        copyText(text.replace(/\n$/, ""), function (ok) {
          flashButton(button, ok);
        });
      });
      wrap.appendChild(button);
    });
  }

  function initHeadingAnchors() {
    document.querySelectorAll(".prose h2[id], .prose h3[id], .prose h4[id]").forEach(function (heading) {
      if (heading.querySelector(".heading-anchor")) return;
      var link = document.createElement("a");
      link.className = "heading-anchor";
      link.href = "#" + heading.id;
      link.setAttribute("aria-label", "Link to this section");
      link.textContent = "#";
      heading.appendChild(link);
    });
  }

  function initTOC() {
    var links = Array.prototype.slice.call(document.querySelectorAll(".toc-list a[href^='#']"));
    if (!links.length) return;
    var pairs = [];
    var seen = {};
    links.forEach(function (link) {
      var id = decodeURIComponent(link.getAttribute("href").slice(1));
      if (seen[id]) {
        link._headingId = id;
        return;
      }
      var heading = document.getElementById(id);
      if (!heading) return;
      seen[id] = true;
      link._headingId = id;
      pairs.push({ id: id, heading: heading });
    });
    if (!pairs.length) return;

    var ticking = false;
    var current = "";
    function update() {
      ticking = false;
      var marker = window.scrollY + 110;
      var active = pairs[0].id;
      for (var i = 0; i < pairs.length; i++) {
        if (pairs[i].heading.getBoundingClientRect().top + window.scrollY <= marker) {
          active = pairs[i].id;
        }
      }
      if (active === current) return;
      current = active;
      links.forEach(function (link) {
        var on = link._headingId === active;
        link.classList.toggle("is-active", on);
        if (on) {
          link.setAttribute("aria-current", "location");
        } else {
          link.removeAttribute("aria-current");
        }
      });
    }
    function schedule() {
      if (ticking) return;
      ticking = true;
      window.requestAnimationFrame(update);
    }
    window.addEventListener("scroll", schedule, { passive: true });
    window.addEventListener("resize", schedule);
    update();
  }

  function initSearch() {
    var dialog = document.getElementById("search-dialog");
    var input = document.getElementById("search-input");
    var results = document.getElementById("search-results");
    var empty = document.querySelector("[data-search-empty]");
    var openers = Array.prototype.slice.call(document.querySelectorAll("[data-search-open]"));
    var closers = Array.prototype.slice.call(document.querySelectorAll("[data-search-close]"));
    if (!dialog || !input || !results) return;

    var activeIndex = -1;
    var currentResults = [];
    var lastFocus = null;

    function normalize(text) {
      return String(text || "").toLowerCase();
    }

    function isOpen() {
      return dialog.hasAttribute("open");
    }

    function close() {
      if (!isOpen()) return;
      if (typeof dialog.close === "function") {
        dialog.close();
      } else {
        dialog.removeAttribute("open");
        document.body.classList.remove("search-open");
        if (lastFocus && typeof lastFocus.focus === "function") lastFocus.focus();
      }
    }

    function open() {
      if (isOpen()) return;
      lastFocus = document.activeElement;
      if (typeof dialog.showModal === "function") {
        dialog.showModal();
      } else {
        dialog.setAttribute("open", "");
        document.body.classList.add("search-open");
      }
      input.focus();
      input.select();
      if (input.value.trim()) render(input.value);
    }

    function snippetFor(entry, tokens) {
      var text = entry.text || entry.summary || "";
      var lower = normalize(text);
      var pos = -1;
      for (var i = 0; i < tokens.length; i++) {
        var p = lower.indexOf(tokens[i]);
        if (p >= 0 && (pos < 0 || p < pos)) pos = p;
      }
      if (pos < 0) {
        return text.length > 150 ? text.slice(0, 147).trimEnd() + "…" : text;
      }
      var start = Math.max(0, pos - 56);
      var end = Math.min(text.length, pos + 150);
      if (start > 0) {
        var spaceStart = text.indexOf(" ", start);
        if (spaceStart >= 0 && spaceStart < pos) start = spaceStart + 1;
      }
      if (end < text.length) {
        var spaceEnd = text.lastIndexOf(" ", end);
        if (spaceEnd > pos + 60) end = spaceEnd;
      }
      var out = text.slice(start, end).trim();
      return (start > 0 ? "…" : "") + out + (end < text.length ? "…" : "");
    }

    function search(query) {
      var phrase = normalize(query).trim();
      if (!phrase) return [];
      // Read here: search-index.js loads after this script.
      var entries = Array.isArray(window.DOCS_SEARCH) ? window.DOCS_SEARCH : [];
      var tokens = phrase.split(/\s+/).filter(Boolean);
      var found = [];
      entries.forEach(function (entry, order) {
        var title = normalize(entry.title);
        var summary = normalize(entry.summary);
        var headings = entry.headings || [];
        var headingText = headings.map(function (h) { return normalize(h.title); }).join(" ");
        var text = normalize(entry.text);
        var combined = title + " " + summary + " " + headingText + " " + text;
        for (var i = 0; i < tokens.length; i++) {
          if (combined.indexOf(tokens[i]) < 0) return;
        }
        var score = 0;
        if (title.indexOf(phrase) >= 0) score += 80;
        if (title.indexOf(phrase) === 0) score += 30;
        if (summary.indexOf(phrase) >= 0) score += 14;
        if (headingText.indexOf(phrase) >= 0) score += 18;
        if (text.indexOf(phrase) >= 0) score += 8;
        tokens.forEach(function (token) {
          if (title.indexOf(token) >= 0) score += 20;
          if (summary.indexOf(token) >= 0) score += 6;
          if (headingText.indexOf(token) >= 0) score += 10;
          if (text.indexOf(token) >= 0) score += 2;
        });
        var heading = null;
        var bestHeadingScore = -1;
        headings.forEach(function (h) {
          var ht = normalize(h.title);
          var hs = 0;
          if (ht.indexOf(phrase) >= 0) hs += 40;
          tokens.forEach(function (token) {
            if (ht.indexOf(token) >= 0) hs += 6;
          });
          if (hs > bestHeadingScore) {
            bestHeadingScore = hs;
            heading = hs > 0 ? h : null;
          }
        });
        found.push({
          entry: entry,
          heading: heading,
          score: score,
          order: order,
          snippet: snippetFor(entry, tokens)
        });
      });
      found.sort(function (a, b) {
        if (b.score !== a.score) return b.score - a.score;
        return a.order - b.order;
      });
      return found.slice(0, 24);
    }

    function setActive(index) {
      var links = results.querySelectorAll(".search-result");
      if (!links.length) {
        activeIndex = -1;
        return;
      }
      if (index < 0) index = links.length - 1;
      if (index >= links.length) index = 0;
      activeIndex = index;
      links.forEach(function (link, i) {
        var on = i === activeIndex;
        link.classList.toggle("is-active", on);
        if (on) {
          link.setAttribute("aria-selected", "true");
          if (typeof link.scrollIntoView === "function") {
            link.scrollIntoView({ block: "nearest" });
          }
        } else {
          link.removeAttribute("aria-selected");
        }
      });
    }

    function render(query) {
      results.textContent = "";
      activeIndex = -1;
      currentResults = search(query);
      if (!query.trim()) {
        currentResults = [];
        empty.hidden = true;
        return;
      }
      if (!currentResults.length) {
        empty.hidden = false;
        return;
      }
      empty.hidden = true;
      var root = rootPrefix();
      currentResults.forEach(function (result) {
        var li = document.createElement("li");
        var link = document.createElement("a");
        link.className = "search-result";
        link.setAttribute("role", "option");
        link.setAttribute("aria-selected", "false");
        var href = root + result.entry.url;
        if (result.heading && result.heading.id) {
          href += "#" + encodeURIComponent(result.heading.id);
        }
        link.href = href;

        var title = document.createElement("span");
        title.className = "search-result-title";
        title.textContent = result.entry.title;
        link.appendChild(title);

        var meta = document.createElement("span");
        meta.className = "search-result-meta";
        meta.textContent = result.heading && result.heading.title
          ? result.entry.section + " · " + result.heading.title
          : result.entry.section;
        link.appendChild(meta);

        if (result.snippet) {
          var snippet = document.createElement("span");
          snippet.className = "search-result-snippet";
          snippet.textContent = result.snippet;
          link.appendChild(snippet);
        }
        link.addEventListener("mouseenter", function () {
          var all = Array.prototype.slice.call(results.querySelectorAll(".search-result"));
          setActive(all.indexOf(link));
        });
        link.addEventListener("click", function () {
          close();
        });
        li.appendChild(link);
        results.appendChild(li);
      });
    }

    input.addEventListener("input", function () {
      render(input.value);
    });

    input.addEventListener("keydown", function (event) {
      if (event.key === "ArrowDown") {
        event.preventDefault();
        setActive(activeIndex + 1);
      } else if (event.key === "ArrowUp") {
        event.preventDefault();
        setActive(activeIndex - 1);
      } else if (event.key === "Enter") {
        var links = results.querySelectorAll(".search-result");
        if (!links.length) return;
        event.preventDefault();
        var link = links[activeIndex >= 0 ? activeIndex : 0];
        if (link) {
          link.click();
          window.location.href = link.href;
        }
      }
    });

    openers.forEach(function (button) {
      button.addEventListener("click", open);
    });
    closers.forEach(function (button) {
      button.addEventListener("click", close);
    });
    dialog.addEventListener("click", function (event) {
      if (event.target === dialog) close();
    });
    dialog.addEventListener("cancel", function (event) {
      event.preventDefault();
      close();
    });
    dialog.addEventListener("close", function () {
      if (lastFocus && typeof lastFocus.focus === "function") {
        lastFocus.focus();
      }
    });

    document.addEventListener("keydown", function (event) {
      if (event.defaultPrevented) return;
      var target = event.target || {};
      var tag = (target.tagName || "").toLowerCase();
      var typing = tag === "input" || tag === "textarea" || tag === "select" || target.isContentEditable;
      if ((event.key === "/" && !typing && !event.metaKey && !event.ctrlKey && !event.altKey) ||
          ((event.metaKey || event.ctrlKey) && (event.key === "k" || event.key === "K"))) {
        event.preventDefault();
        if (isOpen()) {
          input.focus();
        } else {
          open();
        }
      }
    });
  }

  onReady(function () {
    initTheme();
    initNav();
    initCopyButtons();
    initHeroVideo();
    initHeadingAnchors();
    initTOC();
    initSearch();
  });
})();
