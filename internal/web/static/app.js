// VPSMeoW 前端实时更新与少量交互。
(function () {
  "use strict";

  function fetchHTML(url) {
    return fetch(url, { headers: { "HX-Request": "true" }, credentials: "same-origin" })
      .then(function (r) { return r.ok ? r.text() : ""; });
  }

  function toElement(html) {
    var t = document.createElement("template");
    t.innerHTML = html.trim();
    return t.content.firstElementChild;
  }

  // ---- 文章：按 ID 拉取单条卡片，已存在则替换，否则插入 data-live="item" 列表顶部 ----
  function applyItem(el) {
    if (!el) return;
    var existing = document.getElementById(el.id);
    if (existing) {
      existing.replaceWith(el);
    } else {
      document.querySelectorAll('[data-live="item"]').forEach(function (box) {
        var node = el.cloneNode(true);
        node.classList.add("flash-new");
        box.prepend(node);
        box.querySelectorAll(".empty").forEach(function (e) { e.remove(); });
      });
    }
    if (window.htmx) htmx.process(document.body);
  }

  // ---- 库存：事件会改变分组，直接整体刷新带 data-refresh 的容器 ----
  // 已经“加载更多”过的列表不刷新，避免丢失用户翻到的位置；展开状态按组 ID 恢复。
  var refreshTimer = null;
  function refreshStock() {
    clearTimeout(refreshTimer);
    // 商家批量放货时 1 秒内会有十几个事件，合并成一次刷新。
    refreshTimer = setTimeout(function () {
      document.querySelectorAll("[data-refresh]").forEach(function (box) {
        if (box.dataset.paged === "1") return;
        var open = {};
        var counts = {};
        box.querySelectorAll(".sg").forEach(function (g) { counts[g.dataset.group] = g.dataset.count; });
        box.querySelectorAll(".sg-toggle[aria-expanded=true]").forEach(function (b) {
          open[b.closest(".sg").dataset.group] = true;
        });
        fetchHTML(box.dataset.refresh).then(function (html) {
          var el = toElement(html);
          if (!el || !box.isConnected) return;
          el.querySelectorAll(".sg").forEach(function (g) {
            var id = g.dataset.group;
            if (counts[id] !== g.dataset.count) g.classList.add("flash-new");
            if (open[id]) setExpanded(g.querySelector(".sg-toggle"), true);
          });
          box.replaceWith(el);
          if (window.htmx) htmx.process(el);
        });
      });
    }, 800);
  }

  // 明细 tbody 紧跟在汇总 tbody 之后；按相对位置查找，替换前的游离节点里也能用。
  function setExpanded(btn, on) {
    if (!btn) return;
    btn.setAttribute("aria-expanded", on ? "true" : "false");
    var items = btn.closest(".sg").nextElementSibling;
    if (items && items.classList.contains("sg-items")) items.hidden = !on;
  }

  document.addEventListener("click", function (e) {
    var btn = e.target.closest(".sg-toggle");
    if (btn) setExpanded(btn, btn.getAttribute("aria-expanded") !== "true");
    if (e.target.closest(".more")) {
      var box = e.target.closest("[data-refresh]");
      if (box) box.dataset.paged = "1";
    }
  });

  // ---- 工具栏：非默认筛选值加浅底，提示当前处于筛选状态 ----
  function markFilters() {
    document.querySelectorAll(".toolbar select").forEach(function (s) {
      s.classList.toggle("active", s.selectedIndex > 0);
    });
  }
  markFilters();
  document.addEventListener("change", function (e) {
    if (e.target.closest(".toolbar")) markFilters();
  });

  // ---- 标签页 ----
  document.addEventListener("click", function (e) {
    var t = e.target.closest(".tab");
    if (!t) return;
    document.querySelectorAll(".tab").forEach(function (x) { x.setAttribute("aria-selected", x === t); });
    document.querySelectorAll(".tab-panel").forEach(function (p) { p.hidden = p.id !== "tab-" + t.dataset.tab; });
  });

  // ---- SSE ----
  if (window.EventSource) {
    var es = new EventSource("/events");
    es.addEventListener("item", function (e) {
      fetchHTML("/items/" + e.data).then(function (html) { applyItem(toElement(html)); });
    });
    es.addEventListener("stock", refreshStock);
    // 新简报生成后，在总览和简报页直接刷新显示（简报一天几次，整页刷新足够简单）。
    es.addEventListener("digest", function () {
      if (location.pathname === "/" || location.pathname === "/digests") location.reload();
    });
    var dot = document.getElementById("live-dot");
    es.onopen = function () { if (dot) { dot.dataset.state = "on"; dot.title = "实时连接正常"; } };
    es.onerror = function () { if (dot) { dot.dataset.state = "off"; dot.title = "实时连接断开，正在重连"; } };
  }

  // ---- 设置页：每个分区独立保存，标记未保存的修改，离开页面前提醒 ----
  var forms = document.querySelectorAll(".settings-body form");
  if (forms.length) {
    var mark = function (form, dirty) {
      form.classList.toggle("dirty", dirty);
      var sec = form.closest("section");
      var link = sec && document.querySelector('.toc a[href="#' + sec.id + '"]');
      if (link) link.classList.toggle("dirty", dirty);
    };
    forms.forEach(function (f) {
      var touch = function (e) {
        mark(f, true);
        // 旧的“已保存”提示已不代表当前状态，清掉以显示“有未保存的修改”。
        var r = f.querySelector(".actions .result");
        if (r && e.target.closest("form") === f) r.innerHTML = "";
      };
      f.addEventListener("input", touch);
      f.addEventListener("change", touch);
      // 只有保存成功（返回 .flash.ok）才清除标记；按钮类动作（测试推送等）不影响。
      f.addEventListener("htmx:afterRequest", function (e) {
        if (e.detail.requestConfig.elt === f && e.detail.successful &&
            e.detail.xhr.responseText.indexOf("flash ok") >= 0) mark(f, false);
      });
    });
    window.addEventListener("beforeunload", function (e) {
      if (document.querySelector(".settings-body form.dirty")) { e.preventDefault(); e.returnValue = ""; }
    });
  }

  // ---- 设置页目录：高亮当前可见分区 ----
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
