(function () {
  "use strict";

  function pad2(n) {
    return n < 10 ? "0" + n : String(n);
  }

  function formatMMSS(totalSec) {
    var mins = Math.floor(totalSec / 60);
    var secs = totalSec % 60;
    return pad2(mins) + ":" + pad2(secs);
  }

  function updateTimers() {
    var nodes = document.querySelectorAll("[data-timer-since]");
    var nowMs = Date.now();
    for (var i = 0; i < nodes.length; i++) {
      var el = nodes[i];
      var sinceRaw = el.getAttribute("data-timer-since");
      if (!sinceRaw) continue;
      var sinceMs = Date.parse(sinceRaw);
      if (isNaN(sinceMs)) continue;

      var kind = el.getAttribute("data-timer-kind") || "";
      var cycleMins = parseInt(el.getAttribute("data-cycle-minutes") || "0", 10);
      var diffSec = Math.max(0, Math.floor((nowMs - sinceMs) / 1000));

      if (kind === "elapsed" && cycleMins > 0 && diffSec >= cycleMins * 60) {
        var overSec = diffSec - cycleMins * 60;
        el.textContent = formatMMSS(overSec);
        el.setAttribute("data-timer-kind", "overtime");
        el.setAttribute("data-timer-since", new Date(sinceMs + cycleMins * 60000).toISOString());
        var parent = el.parentElement;
        var label = parent ? parent.querySelector("[data-timer-label]") : null;
        if (label) {
          label.textContent = "Tiempo desde que terminó";
        }
        continue;
      }

      el.textContent = formatMMSS(diffSec);
    }
  }

  document.addEventListener("DOMContentLoaded", updateTimers);
  document.addEventListener("htmx:afterSwap", updateTimers);
  setInterval(updateTimers, 1000);

  document.addEventListener("htmx:beforeSwap", function (evt) {
    var xhr = evt.detail && evt.detail.xhr;
    if (!xhr) return;
    var s = xhr.status;
    if (s === 400 || s === 401 || s === 403 || s === 409 || s === 422 || s === 429) {
      evt.detail.shouldSwap = true;
      evt.detail.isError = false;
    }
  });
})();
