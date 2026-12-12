// Progressive enhancement only: every page works without this script.
// The "js" class lets CSS hide [data-nojs-only] elements (a submit button
// that the script makes redundant) once the script runs.
document.documentElement.classList.add("js");

// --- Auto-submit: a form[data-autosubmit] is submitted when one of its
// selects changes. Keep a submit button in the markup, marked data-nojs-only.
document.querySelectorAll("form[data-autosubmit]").forEach(function (form) {
  form.addEventListener("change", function (event) {
    if (!event.target.matches("select")) { return; }
    if (form.requestSubmit) { form.requestSubmit(); } else { form.submit(); }
  });
});

// --- Preset chips: a [data-preset] button under a number, duration or size
// input copies its value into the input and fires an input event (so the
// settings form notices the edit). The chip matching the input is pressed.
document.querySelectorAll(".field .chips").forEach(function (chips) {
  var input = chips.closest(".field").querySelector("input[name^='f.']:not([type='hidden'])");
  if (!input) { return; }

  function same(a, b) {
    return a.replace(/\s+/g, "").toLowerCase() === b.replace(/\s+/g, "").toLowerCase();
  }

  function mark() {
    chips.querySelectorAll("button[data-preset]").forEach(function (chip) {
      chip.setAttribute("aria-pressed", same(chip.getAttribute("data-preset"), input.value) ? "true" : "false");
    });
  }

  chips.addEventListener("click", function (event) {
    var chip = event.target.closest("button[data-preset]");
    if (!chip) { return; }
    input.value = chip.getAttribute("data-preset");
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  input.addEventListener("input", mark);
  mark();
});

// --- Settings forms: unsaved-changes bar, changed-field highlight, leave
// warning, checklist reordering. The forms work without any of this.
(function () {
  var form = document.querySelector("[data-settings-form]");
  if (!form) { return; }

  var fields = Array.prototype.slice.call(form.querySelectorAll(".field[data-field]"));
  var countEl = form.querySelector("[data-count]");
  var submitting = false;

  function entries(text) {
    return text.split(/[\n\r,]+/).map(function (s) { return s.trim(); }).filter(Boolean);
  }

  // The control's value in the form the server compares with data-orig.
  function currentValue(field) {
    if (field.getAttribute("data-control") === "list") {
      // Checked rows in page order, which is the order the server reads
      // from the position selects (kept in step below).
      return Array.prototype.map.call(
        field.querySelectorAll("input[type='checkbox'][name^='fl.']:checked"),
        function (box) { return box.value; }
      ).join(",");
    }
    if (field.getAttribute("data-control") === "tristate") {
      // The checked radio of the segmented control.
      var picked = field.querySelector("input[type='radio'][name^='f.']:checked");
      return picked ? picked.value : null;
    }
    if (field.getAttribute("data-control") === "model") {
      // The picker's choice, or the typed name for "Other..." (the reserved
      // values are the server's: see unsetChoice and otherChoice).
      var picker = field.querySelector("select[data-model-picker]");
      var typed = field.querySelector("input[name^='fo.']");
      if (!picker) { return null; }
      if (picker.value === "__unset__") { return ""; }
      if (picker.value === "__other__") { return typed ? typed.value.trim() : ""; }
      return picker.value;
    }
    var control = field.querySelector("[name^='f.']:not([type='hidden']), input[type='checkbox'][name^='f.']");
    if (!control) { return null; }
    if (control.type === "checkbox") { return control.checked ? "true" : "false"; }
    return control.value.trim();
  }

  function isChanged(field) {
    var clear = field.querySelector("input[name^='clear.']");
    // Clearing a field that has nothing to clear changes nothing.
    if (clear && clear.checked) { return field.getAttribute("data-clear-noop") !== "1"; }
    var value = currentValue(field);
    if (value === null) { return false; }
    var orig = field.getAttribute("data-orig") || "";
    if (field.getAttribute("data-control") === "list") { orig = entries(orig).join(","); }
    return value !== orig.trim();
  }

  function refresh() {
    var changed = 0;
    fields.forEach(function (field) {
      var on = isChanged(field);
      field.classList.toggle("changed", on);
      if (on) { changed++; }
    });
    if (countEl) {
      countEl.textContent = changed === 0
        ? "Edit a setting, then review the changes."
        : changed + " unsaved change" + (changed === 1 ? "" : "s");
    }
    return changed;
  }

  form.addEventListener("input", refresh);
  form.addEventListener("change", refresh);
  form.addEventListener("submit", function () { submitting = true; });
  // A page restored from the back/forward cache keeps the old flag.
  window.addEventListener("pageshow", function () { submitting = false; });
  window.addEventListener("beforeunload", function (event) {
    if (!submitting && refresh() > 0) {
      event.preventDefault();
      event.returnValue = "";
    }
  });

  // Ordered checklists: without the script a row's position select is the
  // way to reorder. Here the selects are hidden (data-nojs-only) and each
  // checked row gets move buttons; moving a row reorders the DOM and rewrites
  // the selects, so the posted form is the same as the no-script one.
  form.querySelectorAll("ol.checklist[data-list]").forEach(function (list) {
    var live = document.createElement("p");
    live.className = "visually-hidden";
    live.setAttribute("aria-live", "polite");
    list.insertAdjacentElement("afterend", live);

    function rows() { return Array.prototype.slice.call(list.children); }
    function isOn(row) { return row.querySelector("input[type='checkbox']").checked; }
    function nameOf(row) { return row.querySelector(".checklist-name").textContent; }

    rows().forEach(function (row) {
      var tools = document.createElement("span");
      tools.className = "checklist-move";
      [["Move up", "\u2191", -1], ["Move down", "\u2193", 1]].forEach(function (spec) {
        var button = document.createElement("button");
        button.type = "button";
        button.className = "checklist-button";
        button.textContent = spec[1];
        button.setAttribute("aria-label", spec[0] + ": " + nameOf(row));
        button.setAttribute("data-move", String(spec[2]));
        tools.appendChild(button);
      });
      row.appendChild(tools);
    });

    // sync writes the page order into the position selects and shows the
    // move buttons of checked rows only; the first and last checked row
    // cannot move further out.
    function sync() {
      var all = rows();
      var on = all.filter(isOn);
      all.forEach(function (row, index) {
        row.querySelector("select").value = String(index + 1);
        var tools = row.querySelector(".checklist-move");
        var place = on.indexOf(row);
        tools.hidden = place < 0;
        tools.querySelector("[data-move='-1']").disabled = place <= 0;
        tools.querySelector("[data-move='1']").disabled = place < 0 || place === on.length - 1;
      });
    }

    list.addEventListener("click", function (event) {
      var button = event.target.closest("button[data-move]");
      if (!button || button.disabled) { return; }
      var row = button.closest(".checklist-row");
      var dir = Number(button.getAttribute("data-move"));
      var on = rows().filter(isOn);
      var target = on[on.indexOf(row) + dir];
      if (!target) { return; }
      list.insertBefore(row, dir < 0 ? target : target.nextSibling);
      sync();
      // The moved row keeps the keyboard focus, on the button just used or,
      // at the end of the list, on its twin.
      var wanted = row.querySelector("[data-move='" + dir + "']");
      (wanted.disabled ? row.querySelector("[data-move='" + (-dir) + "']") : wanted).focus();
      var after = rows().filter(isOn);
      live.textContent = nameOf(row) + ": position " + (after.indexOf(row) + 1) + " of " + after.length;
      refresh();
    });

    list.addEventListener("change", sync);
    sync();
  });

  // Model pickers: the "Other model name" input shows only while "Other..."
  // is chosen (without the script it is always shown).
  form.querySelectorAll("select[data-model-picker]").forEach(function (picker) {
    var box = picker.closest(".field").querySelector("[data-model-other]");
    if (!box) { return; }
    function sync() { box.hidden = picker.value !== "__other__"; }
    // The input is revealed, not focused: arrowing through a closed select
    // must not pull the keyboard out of it.
    picker.addEventListener("change", sync);
    sync();
  });

  refresh();
})();

// --- Table of contents scrollspy: the link of the section being read gets
// aria-current="true". The links work without this.
(function () {
  var links = Array.prototype.slice.call(document.querySelectorAll("[data-toc] a[href^='#']"));
  if (!links.length) { return; }

  var targets = [];
  links.forEach(function (link) {
    var el = document.getElementById(link.getAttribute("href").slice(1));
    if (el) { targets.push({ link: link, el: el }); }
  });
  if (!targets.length) { return; }

  var pending = false;
  // held is the target named by the URL fragment. Near the page bottom the
  // last sections cannot all scroll up to the top edge, so the one the reader
  // jumped to wins as long as it is on screen.
  var held = "";

  function hashTarget() {
    var id = window.location.hash.slice(1);
    try { id = decodeURIComponent(id); } catch (e) { return ""; }
    return targets.some(function (t) { return t.el.id === id; }) ? id : "";
  }

  function onScreen(el) {
    var rect = el.getBoundingClientRect();
    return rect.top >= 0 && rect.top < window.innerHeight;
  }

  function update() {
    pending = false;
    var current = targets[0].el.id;
    targets.forEach(function (t) {
      if (t.el.getBoundingClientRect().top <= 80) { current = t.el.id; }
    });
    var doc = document.documentElement;
    if (doc.scrollHeight > window.innerHeight && window.innerHeight + window.scrollY >= doc.scrollHeight - 2) {
      var last = targets[targets.length - 1].el;
      var wanted = held ? document.getElementById(held) : null;
      current = wanted && onScreen(wanted) ? held : last.id;
    }
    links.forEach(function (link) {
      if (link.getAttribute("href") === "#" + current) {
        link.setAttribute("aria-current", "true");
      } else {
        link.removeAttribute("aria-current");
      }
    });
  }

  window.addEventListener("scroll", function () {
    if (pending) { return; }
    pending = true;
    window.requestAnimationFrame(update);
  }, { passive: true });
  window.addEventListener("hashchange", function () {
    held = hashTarget();
    update();
  });
  held = hashTarget();
  update();
})();

// --- Profile editor: draggable threshold handles on the band bar. The number
// inputs stay the source of truth (and the keyboard control): dragging writes
// into them, editing them redraws the bar. Nothing is sent before Save.
(function () {
  var svg = document.querySelector("svg[data-profile-bands]");
  var form = document.querySelector("form[data-profile-editor]");
  if (!svg || !form) { return; }

  var SCALE = 1000;
  var HIT = 48;
  function field(name) { return form.querySelector("input[data-coefficient='" + name + "']"); }
  var react = field("reaction_threshold");
  var reply = field("reply_threshold");
  var relevance = field("relevance_weight");
  var allowReact = form.querySelector("input[data-allow='react']");
  var allowReply = form.querySelector("input[data-allow='reply']");
  var summary = document.querySelector("[data-band-summary]");
  var contribution = form.querySelector("[data-contribution]");
  if (!react || !reply || !allowReact || !allowReply) { return; }

  var lastReact = parseFloat(react.value) || 0;
  var lastReply = parseFloat(reply.value) || 0;
  var dragging = null;
  var startX = 0;

  // A number input's value in [0,1], or the fallback while it is not a number.
  function number(el, fallback) {
    var v = parseFloat(el.value);
    return isNaN(v) ? fallback : Math.min(1, Math.max(0, v));
  }

  function at(v) { return Math.round(v * SCALE); }

  function band(key, x, width) {
    var el = svg.querySelector("[data-band='" + key + "']");
    if (!el) { return; }
    el.setAttribute("x", x);
    el.setAttribute("width", Math.max(0, width));
  }

  function handle(name, v, off) {
    var g = svg.querySelector("[data-handle='" + name + "']");
    if (!g) { return; }
    var x = at(v);
    g.setAttribute("class", off ? "band-handle is-off" : "band-handle");
    g.querySelector(".band-hit").setAttribute("x", x - HIT / 2);
    g.querySelector(".band-pin").setAttribute("x1", x);
    g.querySelector(".band-pin").setAttribute("x2", x);
    g.querySelector(".band-knob").setAttribute("cx", x);
  }

  // The same words the server renders (bandSummary in profile_form.go).
  function words(onReact, onReply, r, p, ignoreEnd) {
    if (!onReact && !onReply) { return "Never acts: reactions and replies are both off."; }
    var parts = ["Ignore below " + ignoreEnd];
    if (onReact) { parts.push("React from " + r + (onReply ? " to below " + p : "")); }
    if (onReply) { parts.push("Reply from " + p); }
    return parts.join(". ") + ".";
  }

  function draw() {
    var r = lastReact = number(react, lastReact);
    var p = lastReply = number(reply, lastReply);
    var onReact = allowReact.checked;
    var onReply = allowReply.checked;
    var ignoreEnd = 1;
    var reactEnd = 1;
    if (onReact) { ignoreEnd = r; }
    if (onReply) { ignoreEnd = Math.min(ignoreEnd, p); reactEnd = p; }

    band("ignore", 0, at(ignoreEnd));
    band("react", at(r), onReact ? at(reactEnd) - at(r) : 0);
    band("reply", at(p), onReply ? SCALE - at(p) : 0);
    handle("reaction_threshold", r, !onReact);
    handle("reply_threshold", p, !onReply);

    var text = words(onReact, onReply, r, p, ignoreEnd);
    if (summary) { summary.textContent = text; }
    svg.setAttribute("aria-label", "Base score bands from 0 to 1. " + text);

    if (contribution && relevance) {
      var w = parseFloat(relevance.value);
      if (!isNaN(w) && w >= 0 && w <= 1) { contribution.textContent = String(Math.round((1 - w) * 1e9) / 1e9); }
    }
  }

  // Moves one threshold to v. The server requires the reaction threshold to be
  // at or below the reply threshold whenever reactions are on.
  function move(name, v) {
    if (allowReact.checked) {
      v = name === "reaction_threshold" ? Math.min(v, number(reply, v)) : Math.max(v, number(react, v));
    }
    var input = name === "reaction_threshold" ? react : reply;
    input.value = String(v);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  }

  function position(event) {
    var box = svg.getBoundingClientRect();
    return box.width ? Math.min(1, Math.max(0, (event.clientX - box.left) / box.width)) : null;
  }

  // When both handles are on and their drag areas overlap, the one nearer the
  // pointer is taken; handles on the same spot are told apart by the direction
  // of the first move (left: reaction, right: reply).
  svg.addEventListener("pointerdown", function (event) {
    var g = event.target.closest ? event.target.closest("[data-handle]") : null;
    if (!g || g.getAttribute("class").indexOf("is-off") >= 0) { return; }
    dragging = g.getAttribute("data-handle");
    startX = event.clientX;
    var at0 = position(event);
    if (allowReact.checked && allowReply.checked && at0 !== null) {
      var dReact = Math.abs(at0 - number(react, 0));
      var dReply = Math.abs(at0 - number(reply, 0));
      if (Math.abs(number(react, 0) - number(reply, 0)) * SCALE < HIT) {
        dragging = dReact === dReply ? "pending" : (dReact < dReply ? "reaction_threshold" : "reply_threshold");
      }
    }
    if (svg.setPointerCapture) { svg.setPointerCapture(event.pointerId); }
    event.preventDefault();
  });
  svg.addEventListener("pointermove", function (event) {
    if (!dragging) { return; }
    if (dragging === "pending") {
      if (Math.abs(event.clientX - startX) < 2) { return; }
      dragging = event.clientX < startX ? "reaction_threshold" : "reply_threshold";
    }
    var v = position(event);
    if (v !== null) { move(dragging, Math.round(v * 100) / 100); }
  });
  function stop() { dragging = null; }
  svg.addEventListener("pointerup", stop);
  svg.addEventListener("pointercancel", stop);

  form.addEventListener("input", draw);
  form.addEventListener("change", draw);
  svg.querySelectorAll("[data-handle]").forEach(function (g) { g.setAttribute("aria-hidden", "true"); });
})();
