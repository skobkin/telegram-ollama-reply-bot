// Progressive enhancement only: every page works without this script.
document.documentElement.classList.add("js");

// --- Settings forms: unsaved-changes bar, changed-field highlight, leave
// warning, list reordering. The forms work without any of this.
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
    var control = field.querySelector("[name^='f.']:not([type='hidden']), input[type='checkbox'][name^='f.']");
    if (!control) { return null; }
    if (control.type === "checkbox") { return control.checked ? "true" : "false"; }
    if (control.hasAttribute("data-list")) { return entries(control.value).join(","); }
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

  // Ordered lists: move buttons next to the textarea, which stays the source
  // of truth.
  form.querySelectorAll("textarea[data-list]").forEach(function (area) {
    var tools = document.createElement("div");
    tools.className = "list-tools";
    area.insertAdjacentElement("afterend", tools);

    // render rebuilds the move buttons; focus puts the keyboard focus back on
    // the moved item's button ({index, dir}).
    function render(focus) {
      var items = entries(area.value);
      tools.textContent = "";
      items.forEach(function (item, index) {
        var row = document.createElement("span");
        row.className = "item";
        var label = document.createElement("code");
        label.textContent = item;
        row.appendChild(label);
        [["Move up", "↑", -1], ["Move down", "↓", 1]].forEach(function (spec) {
          var button = document.createElement("button");
          button.type = "button";
          button.textContent = spec[1];
          button.setAttribute("aria-label", spec[0] + " " + item);
          button.disabled = index + spec[2] < 0 || index + spec[2] >= items.length;
          button.addEventListener("click", function () {
            var moved = items.splice(index, 1)[0];
            items.splice(index + spec[2], 0, moved);
            area.value = items.join("\n");
            area.dispatchEvent(new Event("input", { bubbles: true }));
            render({ index: index + spec[2], dir: spec[2] });
          });
          row.appendChild(button);
        });
        tools.appendChild(row);
      });
      if (focus) {
        var buttons = tools.children[focus.index].querySelectorAll("button");
        var wanted = buttons[focus.dir < 0 ? 0 : 1];
        (wanted.disabled ? buttons[focus.dir < 0 ? 1 : 0] : wanted).focus();
      }
    }

    area.addEventListener("input", function () { render(); });
    render();
  });

  refresh();
})();
