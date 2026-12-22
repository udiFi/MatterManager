/* Theme bootstrap, loaded before the stylesheet so the saved theme paints on
   the first frame. Kept as a separate file because the CSP forbids inline
   scripts. Icons come from the Lucide sprite in index.html. */
(function () {
  var THEMES = [
    { id: "dark", name: "Тёмная", icon: "moon" },
    { id: "dim", name: "Сумерки", icon: "contrast" },
    { id: "light", name: "Светлая", icon: "sun" }
  ];

  function known(id) {
    for (var i = 0; i < THEMES.length; i++) {
      if (THEMES[i].id === id) return THEMES[i];
    }
    return null;
  }

  function current() {
    var id = document.documentElement.getAttribute("data-theme");
    return known(id) ? id : "dark";
  }

  function apply(id, persist) {
    var theme = known(id) || THEMES[0];
    document.documentElement.setAttribute("data-theme", theme.id);
    if (persist !== false) {
      try { localStorage.setItem("rm-theme", theme.id); } catch (e) {}
    }
    var btn = document.getElementById("theme-btn");
    if (btn) {
      var icon = document.getElementById("theme-icon");
      if (icon) icon.setAttribute("href", "#i-" + theme.icon);
      var label = document.getElementById("theme-label");
      if (label) label.textContent = theme.name;
      btn.title = "Тема: " + theme.name.toLowerCase() + " — нажмите, чтобы сменить";
      btn.setAttribute("aria-label", "Текущая тема: " + theme.name.toLowerCase() + ". Нажмите, чтобы сменить");
    }
  }

  function cycle() {
    var idx = 0;
    for (var i = 0; i < THEMES.length; i++) {
      if (THEMES[i].id === current()) idx = i;
    }
    apply(THEMES[(idx + 1) % THEMES.length].id);
  }

  var saved = null;
  try { saved = localStorage.getItem("rm-theme"); } catch (e) {}
  apply(saved, false);

  window.RMTheme = { THEMES: THEMES, apply: apply, cycle: cycle, current: current, find: known };
})();
