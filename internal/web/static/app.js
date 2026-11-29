// VPSMeoW 前端交互：htmx 结果提示、弹框、深浅色、实时更新与补货规则选择器。
(function () {
  "use strict";

  // ---- 提示：服务端返回 <span data-flash="success|error">文字</span>，转成 Basecoat toast ----
  function toast(category, title) {
    var t = document.getElementById("toaster");
    if (t && t.toast) t.toast({ category: category, title: title, duration: category === "error" ? 6000 : 3000 });
  }
  document.addEventListener("htmx:afterRequest", function (e) {
    var xhr = e.detail.xhr;
    if (!xhr) return;
    var m = /data-flash="(success|error)">([\s\S]*?)<\/span>/.exec(xhr.responseText || "");
    if (m) {
      var box = document.createElement("div");
      box.innerHTML = m[2];
      toast(m[1], box.textContent);
      // 保存成功后关闭所在弹框、标记设置表单为已保存。
      if (m[1] === "success") {
        var dlg = e.detail.elt.closest && (e.detail.elt.closest("dialog") || (e.detail.elt.form && e.detail.elt.form.closest("dialog")));
        var form = e.detail.elt.closest && e.detail.elt.closest("form");
        if (dlg && form && e.detail.elt === form) {
          dlg.close();
          dlg.querySelectorAll('input[type="password"]').forEach(function (i) { i.value = ""; });
        }
      }
    } else if (!e.detail.successful && xhr.status) {
      toast("error", xhr.status === 404 ? "内容不存在或已被删除" : "请求失败（HTTP " + xhr.status + "）");
    }
  });
  document.addEventListener("htmx:sendError", function () { toast("error", "网络错误，请检查连接"); });

  // ---- 弹框：带 data-open 的元素（用户菜单项）打开对应 dialog ----
  document.addEventListener("click", function (e) {
    var opener = e.target.closest("[data-open]");
    if (!opener) return;
    var dlg = document.getElementById(opener.dataset.open);
    if (dlg && dlg.showModal) dlg.showModal();
  });
  // 点击遮罩关闭（按下与松开都在遮罩上才算，避免拖选文字时误关）。
  document.querySelectorAll("dialog.dialog").forEach(function (dlg) {
    dlg.addEventListener("pointerdown", function (e) { dlg.dataset.backdropPress = e.target === dlg; });
    dlg.addEventListener("click", function (e) { if (e.target === dlg && dlg.dataset.backdropPress === "true") dlg.close(); });
  });

  // ---- 深浅色：localStorage.theme 为 light / dark，缺省跟随系统 ----
  var media = window.matchMedia("(prefers-color-scheme: dark)");
  function applyTheme() {
    var t = localStorage.getItem("theme") || "system";
    var dark = t === "dark" || (t === "system" && media.matches);
    document.documentElement.classList.toggle("dark", dark);
    document.querySelectorAll("[data-theme-set]").forEach(function (el) {
      el.setAttribute("aria-checked", el.dataset.themeSet === t ? "true" : "false");
    });
  }
  document.addEventListener("click", function (e) {
    var el = e.target.closest("[data-theme-set]");
    if (!el) return;
    if (el.dataset.themeSet === "system") localStorage.removeItem("theme"); else localStorage.setItem("theme", el.dataset.themeSet);
    applyTheme();
  });
  media.addEventListener("change", applyTheme);
  applyTheme();

  // ---- 工具栏：非默认筛选值加主色描边，提示当前处于筛选状态 ----
  function markFilters() {
    document.querySelectorAll(".toolbar select").forEach(function (s) {
      s.classList.toggle("border-primary/50", s.selectedIndex > 0);
    });
  }
  markFilters();
  document.addEventListener("change", function (e) { if (e.target.closest(".toolbar")) markFilters(); });

  // ---- 文章历史：按 ID 拉取单条卡片，已存在则替换，否则插入列表顶部 ----
  function fetchHTML(url) {
    return fetch(url, { headers: { "HX-Request": "true" }, credentials: "same-origin" })
      .then(function (r) { return r.ok ? r.text() : ""; });
  }
  function applyItem(html) {
    var t = document.createElement("template");
    t.innerHTML = html.trim();
    var el = t.content.firstElementChild;
    if (!el) return;
    var existing = document.getElementById(el.id);
    if (existing) {
      existing.replaceWith(el);
    } else {
      document.querySelectorAll('[data-live="item"]').forEach(function (box) {
        var node = el.cloneNode(true);
        node.classList.add("flash-new");
        box.prepend(node);
        box.querySelectorAll(".empty").forEach(function (x) { x.remove(); });
      });
    }
    if (window.htmx) htmx.process(document.body);
  }

  // ---- SSE：只在用得到的页面建立连接 ----
  var live = document.querySelector('[data-live="item"]');
  var digestPage = location.pathname === "/" || location.pathname === "/digests";
  if (window.EventSource && (live || digestPage)) {
    var es = new EventSource("/events");
    es.addEventListener("item", function (e) { fetchHTML("/items/" + e.data).then(applyItem); });
    // 简报一天几次，整页刷新足够简单。
    es.addEventListener("digest", function () { if (digestPage) location.reload(); });
  }

  // ---- 文章规则表单：打开“全部接收”时隐藏条件区 ----
  var passAll = document.querySelector('input[name="pass_all"]');
  var conds = document.getElementById("conds");
  if (passAll && conds) passAll.addEventListener("change", function () { conds.hidden = passAll.checked; });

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
        m.querySelector(".pm-picked").textContent = all ? "整家" : (n ? "已选 " + n + " 款" : "");
        m.classList.toggle("has-pick", all || n > 0);
        if (all) whole++; else picked += n;
      });
      countEl.textContent = (whole || picked) ? "已选 " + whole + " 家整家、" + picked + " 款套餐" : "";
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
        var name = m.querySelector("summary").textContent.toLowerCase() + " " + m.dataset.merchant;
        var nameHit = q === "" || name.indexOf(q) >= 0;
        var anyItem = false;
        m.querySelectorAll("li").forEach(function (li) {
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

    // 已有部分选择的商家默认展开，方便核对。
    picker.querySelectorAll(".pm").forEach(function (m) {
      if (!m.querySelector(".pm-check").checked && m.querySelector(".pp-check:checked")) m.open = true;
    });
    refresh();
  }
})();
