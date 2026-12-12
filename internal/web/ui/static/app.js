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
