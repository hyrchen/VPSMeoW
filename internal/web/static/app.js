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

  // ---- SSE：信息流实时插入新文章；新简报生成后刷新总览 ----
  // 只在用得到的页面建立连接，避免每个页面都占一条长连接。
  var live = document.querySelector('[data-live="item"]');
  var onDashboard = location.pathname === "/";
  if (window.EventSource && (live || onDashboard)) {
    var es = new EventSource("/events");
    es.addEventListener("item", function (e) {
      fetchHTML("/items/" + e.data).then(function (html) { applyItem(toElement(html)); });
    });
    // 简报一天几次，整页刷新足够简单。
    es.addEventListener("digest", function () {
      if (onDashboard) location.reload();
    });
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
