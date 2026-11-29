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

  // ---- SSE：文章历史实时插入新文章；新简报生成后刷新总览与简报页 ----
  // 只在用得到的页面建立连接，避免每个页面都占一条长连接。
  var live = document.querySelector('[data-live="item"]');
  var digestPage = location.pathname === "/" || location.pathname === "/digests";
  if (window.EventSource && (live || digestPage)) {
    var es = new EventSource("/events");
    es.addEventListener("item", function (e) {
      fetchHTML("/items/" + e.data).then(function (html) { applyItem(toElement(html)); });
    });
    // 简报一天几次，整页刷新足够简单。
    es.addEventListener("digest", function () {
      if (digestPage) location.reload();
    });
  }

  // ---- 用户胶囊：点外面或按 Esc 收起菜单；菜单项打开对应弹框 ----
  var menu = document.querySelector(".user-menu");
  if (menu) {
    document.addEventListener("click", function (e) {
      if (menu.open && !menu.contains(e.target)) menu.open = false;
    });
    document.addEventListener("keydown", function (e) {
      if (e.key === "Escape" && menu.open) { menu.open = false; menu.querySelector("summary").focus(); }
    });
  }
  document.addEventListener("click", function (e) {
    var opener = e.target.closest("[data-open]");
    if (opener) {
      var dlg = document.getElementById(opener.dataset.open);
      if (menu) menu.open = false;
      if (dlg && dlg.showModal) {
        dlg.querySelectorAll(".result").forEach(function (r) { r.innerHTML = ""; });
        dlg.showModal();
      }
      return;
    }
    if (e.target.closest(".close-dlg")) { e.target.closest("dialog").close(); return; }
    // 点击弹框外的遮罩关闭。
    if (e.target.tagName === "DIALOG") e.target.close();
  });
  // 改密成功后清空密码框，避免再次打开时残留。
  document.addEventListener("htmx:afterRequest", function (e) {
    var dlg = e.detail.elt.closest && e.detail.elt.closest("#dlg-account");
    if (dlg && e.detail.successful && e.detail.xhr.responseText.indexOf("flash ok") >= 0) {
      dlg.querySelectorAll('input[type="password"]').forEach(function (i) { i.value = ""; });
    }
  });

  // ---- 文章规则表单：勾选“全部接收”时隐藏条件区 ----
  document.addEventListener("change", function (e) {
    var t = e.target.closest("[data-toggle-hide]");
    if (!t) return;
    var box = document.querySelector(t.dataset.toggleHide);
    if (box) box.hidden = t.checked;
  });

  // ---- 补货规则表单：商家 → 套餐两级选择 ----
  var picker = document.querySelector(".picker-list");
  if (picker) {
    var search = document.querySelector(".picker-search");
    var onlyInStock = document.querySelector(".picker-instock");
    var countEl = document.querySelector(".picker-count");

    // 汇总当前选择，并在每个商家行上标出“整家”或“已选 n 款”。
    var refresh = function () {
      var whole = 0, picked = 0;
      picker.querySelectorAll(".pm").forEach(function (m) {
        var all = m.querySelector(".pm-check").checked;
        var n = all ? 0 : m.querySelectorAll(".pp-check:checked").length;
        var tag = m.querySelector(".pm-picked");
        tag.textContent = all ? "整家" : (n ? "已选 " + n + " 款" : "");
        m.classList.toggle("has-pick", all || n > 0);
        if (all) whole++; else picked += n;
      });
      countEl.textContent = (whole || picked) ? "已选 " + whole + " 家整家、" + picked + " 款套餐" : "还没有选择";
    };

    // 勾选商家 = 整家：套餐全部打勾并禁用（禁用的不随表单提交，后端也会去重）。
    picker.addEventListener("change", function (e) {
      var m = e.target.closest(".pm");
      if (!m) return;
      if (e.target.classList.contains("pm-check")) {
        m.querySelectorAll(".pp-check").forEach(function (c) { c.checked = e.target.checked; c.disabled = e.target.checked; });
      }
      refresh();
    });
    // 点商家行上的复选框不要顺带展开 / 收起。
    picker.addEventListener("click", function (e) {
      if (e.target.classList.contains("pm-check")) e.stopPropagation();
    }, true);

    // 搜索：商家名命中时显示整家；只命中套餐时展开该商家并只显示命中的套餐。
    var filter = function () {
      var q = (search.value || "").trim().toLowerCase();
      var stockOnly = onlyInStock.checked;
      picker.querySelectorAll(".pm").forEach(function (m) {
        var name = m.querySelector(".pm-name").textContent.toLowerCase() + " " + m.dataset.merchant;
        var nameHit = q === "" || name.indexOf(q) >= 0;
        var anyItem = false;
        m.querySelectorAll(".pm-items li").forEach(function (li) {
          var show = (nameHit || li.dataset.q.toLowerCase().indexOf(q) >= 0) && (!stockOnly || li.hasAttribute("data-instock"));
          li.hidden = !show;
          if (show) anyItem = true;
        });
        m.hidden = !(anyItem || (nameHit && !stockOnly));
        if (q !== "" && !nameHit && anyItem) m.open = true;
      });
    };
    search.addEventListener("input", filter);
    onlyInStock.addEventListener("change", filter);

    // 已有选择的商家默认展开，方便核对。
    picker.querySelectorAll(".pm").forEach(function (m) {
      if (!m.querySelector(".pm-check").checked && m.querySelector(".pp-check:checked")) m.open = true;
    });
    refresh();
  }
})();
