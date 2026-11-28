// VPSMeoW 前端实时更新：订阅 /events，按 ID 拉取片段后原地替换或插入列表顶部。
(function () {
  "use strict";
  if (!window.EventSource) return;

  function fetchFragment(url) {
    return fetch(url, { headers: { "HX-Request": "true" }, credentials: "same-origin" })
      .then(function (r) { return r.ok ? r.text() : ""; })
      .then(function (html) {
        var t = document.createElement("template");
        t.innerHTML = html.trim();
        return t.content.firstElementChild;
      });
  }

  // 容器通过 data-live="item|stock" 声明接收实时插入；data-live-filter 进一步限定。
  function apply(kind, el) {
    if (!el) return;
    var existing = document.getElementById(el.id);
    if (existing) {
      existing.replaceWith(el);
    } else {
      document.querySelectorAll('[data-live="' + kind + '"]').forEach(function (box) {
        var f = box.dataset.liveFilter;
        if (f === "restock-matched" && !(el.dataset.type === "restock" && el.dataset.matched === "1")) return;
        // 总览每个产品只保留最新一行。
        if (f === "restock-matched") {
          box.querySelectorAll("tr[data-product]").forEach(function (r) {
            if (r.dataset.product === el.dataset.product) r.remove();
          });
        }
        var node = el.cloneNode(true);
        node.classList.add("flash-new");
        box.prepend(node);
        box.querySelectorAll(".empty").forEach(function (e) { e.remove(); });
      });
    }
    if (window.htmx) htmx.process(document.body);
  }

  var es = new EventSource("/events");
  es.addEventListener("item", function (e) {
    fetchFragment("/items/" + e.data).then(function (el) { apply("item", el); });
  });
  es.addEventListener("stock", function (e) {
    fetchFragment("/stock/events?seq=" + e.data).then(function (el) { apply("stock", el); });
  });
  var dot = document.getElementById("live-dot");
  es.onopen = function () { if (dot) dot.dataset.state = "on"; };
  es.onerror = function () { if (dot) dot.dataset.state = "off"; };

  // 设置页目录：高亮当前可见分区。
  var toc = document.querySelectorAll(".toc a");
  if (toc.length && window.IntersectionObserver) {
    var io = new IntersectionObserver(function (entries) {
      entries.forEach(function (en) {
        if (!en.isIntersecting) return;
        toc.forEach(function (a) {
          a.toggleAttribute("aria-current", a.getAttribute("href") === "#" + en.target.id);
        });
      });
    }, { rootMargin: "-80px 0px -60% 0px" });
    document.querySelectorAll(".settings-body > section").forEach(function (s) { io.observe(s); });
  }
})();
