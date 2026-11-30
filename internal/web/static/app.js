// VPSMeoW 前端交互：站内快速导航、htmx 结果提示、弹框、深浅色、实时更新与补货规则选择器。
(function () {
  "use strict";

  // ---- 提示：服务端返回 <span data-flash="success|error">文字</span>，转成 Basecoat toast ----
  //
  // 模态弹框在浏览器的 top layer 里，普通定位的 toaster 会被它的 ::backdrop 盖住，弹框开着的
  // 时候提示等于看不见。所以 toaster 用 popover（top layer）承载，每次提示前重新 showPopover
  // 一次，让它排在当前所有弹框之上；不支持 popover 的浏览器退回原来的普通定位。
  function raiseToaster(t) {
    if (!t.showPopover || !t.hasAttribute("popover")) return;
    var open = t.matches(":popover-open");
    // 已经在上层、且没有弹框压在上面时不用重复提到顶层（避免打断正在播放的进出场动画）。
    if (open && !document.querySelector("dialog[open]")) return;
    try {
      if (open) t.hidePopover();
      t.showPopover();
    } catch (err) { /* popover 不可用时保持普通定位 */ }
  }
  function toast(category, title) {
    var t = document.getElementById("toaster");
    var text = String(title == null ? "" : title).trim();
    if (!t || !t.toast || !text) return;
    raiseToaster(t);
    // 长消息多留一会儿，短确认不打扰；错误本身留得更久。
    var base = category === "error" ? 6000 : 3000;
    t.toast({ category: category, title: text, duration: Math.min(12000, Math.max(base, text.length * 140)) });
  }

  document.addEventListener("htmx:afterRequest", function (e) {
    var xhr = e.detail.xhr;
    if (!xhr) return;
    // 任何修改操作之后，预取的页面可能已过期。
    if (e.detail.requestConfig && e.detail.requestConfig.verb !== "get") pageCache.clear();
    var m = /data-flash="(success|error)">([\s\S]*?)<\/span>/.exec(xhr.responseText || "");
    if (m) {
      var box = document.createElement("div");
      box.innerHTML = m[2];
      // 保存成功后关闭所在弹框、标记设置表单为已保存；带 data-keep-open 的弹框保持打开，
      // 结果用 toast 告知，用户自己关。
      if (m[1] === "success") {
        var dlg = e.detail.elt.closest && (e.detail.elt.closest("dialog") || (e.detail.elt.form && e.detail.elt.form.closest("dialog")));
        var form = e.detail.elt.closest && e.detail.elt.closest("form");
        if (dlg && form && e.detail.elt === form && !dlg.hasAttribute("data-keep-open")) {
          dlg.close();
          dlg.querySelectorAll('input[type="password"]').forEach(function (i) { i.value = ""; });
        }
      }
      toast(m[1], box.textContent);
    } else if (xhr.status >= 400) {
      // 按状态码判断：保存后的 HX-Redirect 由站内导航接管（取消了 htmx 的后续处理），
      // 此时 htmx 不会把请求标记为成功，不能用 e.detail.successful。
      toast("error", xhr.status === 404 ? "内容不存在或已被删除" : "请求失败（HTTP " + xhr.status + "）");
    }
  });
  document.addEventListener("htmx:sendError", function () { toast("error", "网络错误，请检查连接"); });

  // ---- 长任务：带 data-busy 的元素（生成简报、测试 AI 接口、测试推送）在请求期间挂一条常驻提示 ----
  //
  // 这些请求要等外部接口，几秒到一分钟不等；没有提示时用户会以为点漏了或者卡死。
  // 提示用 loading 分类（零时长＝不自动消失），请求结束、失败或超时后关掉。
  var busyEl = null;
  var busyToast = null;
  function closeBusy() {
    if (busyToast && busyToast.close) busyToast.close();
    busyToast = null;
    busyEl = null;
  }
  function busyBox(el) {
    if (!el || !el.closest) return null;
    return el.closest("[data-busy]") || (el.form && el.form.closest("[data-busy]"));
  }
  document.addEventListener("htmx:beforeRequest", function (e) {
    var box = busyBox(e.detail.elt);
    var t = document.getElementById("toaster");
    if (!box || !t || !t.toast) return;
    closeBusy();
    raiseToaster(t);
    busyEl = box;
    busyToast = t.toast({ category: "loading", title: box.getAttribute("data-busy") || "处理中…", duration: 0 });
  });
  ["htmx:afterRequest", "htmx:sendError", "htmx:timeout", "htmx:abort"].forEach(function (name) {
    document.addEventListener(name, function (e) {
      var el = e.detail && e.detail.elt;
      // 只关闭发起这条请求时挂上的提示，别被页面上其它请求的结束带掉。
      if (!busyEl || !el || el === busyEl || busyBox(el) === busyEl) closeBusy();
    });
  });

  // ---- 站内导航：链接悬停 / 按下时预取，点击后只替换 <main>，不重新加载样式与脚本 ----
  //
  // 服务器离得远时，一次往返就要几百毫秒；预取把等待挪到鼠标悬停或手指按下的那一刻，
  // 点击时多数已拿到响应。拿不到 <main>（如登录失效跳到登录页）或出错时退回普通跳转。
  var PREFETCH_TTL = 15000;
  var pageCache = new Map(); // url → { t: 时间, p: Promise<{ok, url, html}> }

  function navURL(a) {
    if (!a || a.hasAttribute("download") || (a.target && a.target !== "_self")) return null;
    if (a.closest("[data-no-nav]") || a.matches("[hx-get],[hx-post],[hx-boost]")) return null;
    var u = new URL(a.href, location.href);
    if (u.origin !== location.origin || !/^https?:$/.test(u.protocol)) return null;
    if (/^\/(static\/|events$|logout$)/.test(u.pathname)) return null;
    return u;
  }
  function cacheKey(url) { var u = new URL(url, location.href); u.hash = ""; return u.href; }

  function load(url, fresh) {
    var key = cacheKey(url);
    var hit = pageCache.get(key);
    if (!fresh && hit && Date.now() - hit.t < PREFETCH_TTL) return hit.p;
    var p = fetch(key, { credentials: "same-origin" }).then(function (r) {
      return r.text().then(function (html) { return { ok: r.ok, url: r.url, html: html }; });
    });
    p.catch(function () { pageCache.delete(key); });
    pageCache.set(key, { t: Date.now(), p: p });
    return p;
  }
  function prefetch(a) {
    var u = navURL(a);
    if (u && cacheKey(u.href) !== cacheKey(location.href)) load(u.href).catch(function () {});
  }

  var hoverTimer = null;
  document.addEventListener("mouseover", function (e) {
    var a = e.target.closest && e.target.closest("a[href]");
    if (!a) return;
    clearTimeout(hoverTimer);
    hoverTimer = setTimeout(function () { prefetch(a); }, 65);
  });
  document.addEventListener("mouseout", function () { clearTimeout(hoverTimer); });
  document.addEventListener("pointerdown", function (e) {
    var a = e.target.closest && e.target.closest("a[href]");
    if (a) prefetch(a);
  }, { passive: true });

  document.addEventListener("click", function (e) {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    var a = e.target.closest && e.target.closest("a[href]");
    var u = navURL(a);
    if (!u) return;
    if (u.hash && u.pathname === location.pathname && u.search === location.search) return; // 页内锚点
    e.preventDefault();
    navigate(u.href, { push: true });
  });

  var navSeq = 0;
  // navigate 取页面并替换 <main>。opts.push：新增历史记录；opts.replace：替换当前记录（原地刷新）；
  // opts.scroll：完成后滚动到的位置；opts.fresh：忽略预取缓存。
  function navigate(url, opts) {
    opts = opts || {};
    var seq = ++navSeq;
    var root = document.documentElement;
    var timer = setTimeout(function () { if (seq === navSeq) root.classList.add("nav-loading"); }, 120);
    var finish = function () { clearTimeout(timer); if (seq === navSeq) root.classList.remove("nav-loading"); };
    var hash = new URL(url, location.href).hash;
    load(url, opts.fresh).then(function (res) {
      pageCache.delete(cacheKey(url)); // 预取结果只用一次，回到该页时重新获取
      if (seq !== navSeq) return;
      finish();
      var doc = res.ok ? new DOMParser().parseFromString(res.html, "text/html") : null;
      var main = doc && doc.getElementById("main");
      if (!main || !document.getElementById("main")) { location.assign(res.url || url); return; }
      var target = res.url + hash;
      if (opts.push) {
        history.replaceState({ vpsnav: true, scroll: window.scrollY }, "", location.href);
        history.pushState({ vpsnav: true }, "", target);
      } else if (opts.replace || target !== location.href) {
        history.replaceState({ vpsnav: true }, "", target);
      }
      swapPage(doc, main);
      window.scrollTo(0, opts.scroll || 0);
    }).catch(function () { finish(); if (seq === navSeq) location.assign(url); });
  }

  function swapPage(doc, main) {
    document.getElementById("main").replaceWith(main);
    document.title = doc.title;
    var nav = document.querySelector('nav[aria-label="主导航"]');
    var next = doc.querySelector('nav[aria-label="主导航"]');
    if (nav && next) nav.innerHTML = next.innerHTML;
    if (window.htmx) htmx.process(main);
    initPage(main);
  }

  if (!history.state) history.replaceState({ vpsnav: true }, "", location.href);
  // 筛选时 htmx 用 HX-Replace-Url 改写地址，记录会被标成 htmx 的；统一改成站内导航的记录，
  // 前进 / 后退到这里时由 navigate 处理，而不是 htmx 找不到缓存后整页刷新。
  document.addEventListener("htmx:replacedInHistory", function () {
    history.replaceState({ vpsnav: true }, "", location.href);
  });
  document.addEventListener("htmx:pushedIntoHistory", function () {
    history.replaceState({ vpsnav: true }, "", location.href);
  });
  window.addEventListener("popstate", function (e) {
    if (e.state && e.state.vpsnav) navigate(location.href, { scroll: e.state.scroll || 0, fresh: true });
  });

  // 表单保存后的 HX-Redirect 同样走站内导航，不整页重载。
  document.addEventListener("htmx:beforeOnLoad", function (e) {
    var xhr = e.detail.xhr;
    var to = xhr && xhr.getResponseHeader("HX-Redirect");
    if (!to || xhr.getResponseHeader("HX-Refresh") === "true") return;
    var a = document.createElement("a");
    a.href = to;
    var u = navURL(a);
    if (!u) return;
    e.preventDefault();
    pageCache.clear();
    navigate(u.href, { push: true });
  });

  // ---- 弹框：带 data-open 的元素（用户菜单项）打开对应 dialog ----
  document.addEventListener("click", function (e) {
    var opener = e.target.closest("[data-open]");
    if (!opener) return;
    var dlg = document.getElementById(opener.dataset.open);
    if (!dlg || !dlg.showModal) return;
    dlg.showModal();
    // 弹出新弹框会盖在已有提示之上，把还在显示的提示重新提到最上层。
    var t = document.getElementById("toaster");
    if (t && t.querySelector('.toast:not([aria-hidden="true"])')) raiseToaster(t);
  });
  // 点击遮罩关闭（按下与松开都在遮罩上才算，避免拖选文字时误关）。
  // 用事件委托：页面内的弹框（如“立即生成”）随站内导航替换，逐个绑定会失效。
  document.addEventListener("pointerdown", function (e) {
    if (e.target.matches && e.target.matches("dialog.dialog")) e.target.dataset.backdropPress = "true";
    else { var d = e.target.closest && e.target.closest("dialog.dialog"); if (d) d.dataset.backdropPress = "false"; }
  });
  document.addEventListener("click", function (e) {
    var dlg = e.target;
    if (dlg.matches && dlg.matches("dialog.dialog") && dlg.dataset.backdropPress === "true") dlg.close();
  });

  // ---- 快捷填值：带 data-fill 的按钮把 data-value 填进目标输入框 ----
  document.addEventListener("click", function (e) {
    var btn = e.target.closest("[data-fill]");
    if (!btn) return;
    var input = document.querySelector(btn.dataset.fill);
    if (!input) return;
    input.value = btn.dataset.value;
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });

  // ---- 深浅色：localStorage.theme 为 light / dark，缺省跟随系统 ----
  //
  // 切换交给 theme-liquid.js 做液体揭示动画（新主题从按钮处流下并涨满视口后提交）；它自己会在
  // 浏览器不支持 SVG 裁剪或系统要求减少动态效果时直接提交。这里只负责偏好存储、aria-pressed
  // 和真正应用 html.dark，业务状态与布局都不动。
  var media = window.matchMedia("(prefers-color-scheme: dark)");
  var liquid = window.liquidTheme;
  function themePref() {
    try { return localStorage.getItem("theme") || "system"; } catch (err) { return "system"; }
  }
  function prefDark(t) { return t === "dark" || (t === "system" && media.matches); }
  function markTheme(t) {
    document.querySelectorAll("[data-theme-set]").forEach(function (el) {
      el.setAttribute("aria-pressed", el.dataset.themeSet === t ? "true" : "false");
    });
  }
  function applyTheme() {
    var t = themePref();
    if (liquid) liquid.finish(); // 有切换正在进行时先收尾，避免系统偏好变化与动画打架
    document.documentElement.classList.toggle("dark", prefDark(t));
    markTheme(t);
  }
  function commitTheme(dark) { document.documentElement.classList.toggle("dark", dark); }
  // 减少动态效果或不支持 SVG 裁剪时是瞬时切换，没有任何过程可看，这里补一点轻量反馈：
  // 按钮回弹一下，并用 aria-live 播报结果（不加动画浮层，免得又引入动效）。
  var themeLive = null;
  function announceTheme(text) {
    if (!themeLive) {
      themeLive = document.createElement("span");
      themeLive.setAttribute("aria-live", "polite");
      themeLive.style.cssText = "position:absolute;width:1px;height:1px;margin:-1px;overflow:hidden;clip:rect(0 0 0 0);white-space:nowrap";
      document.body.appendChild(themeLive);
    }
    themeLive.textContent = text;
  }
  function themeTap(el, dark) {
    if (el && el.animate) {
      try {
        el.animate([{ transform: "scale(0.92)" }, { transform: "scale(1)" }], { duration: 140, easing: "ease-out" });
      } catch (err) { /* 不支持 Web Animations 时只保留播报 */ }
    }
    announceTheme("已切换到" + (dark ? "深色" : "浅色") + "主题");
  }
  document.addEventListener("click", function (e) {
    var el = e.target.closest("[data-theme-set]");
    if (!el) return;
    var t = el.dataset.themeSet;
    try {
      if (t === "system") localStorage.removeItem("theme"); else localStorage.setItem("theme", t);
    } catch (err) { /* 隐私模式写不进去时，本次选择照样生效 */ }
    markTheme(t);
    var target = prefDark(t);
    var how = "instant";
    if (liquid) how = liquid.switchTo(target, el, commitTheme);
    else commitTheme(target);
    if (how === "instant") themeTap(el, target);
  });
  media.addEventListener("change", applyTheme);
  applyTheme();

  // ---- 用户菜单：Basecoat 打开时总会高亮第一项（方便键盘操作），鼠标点开时看起来像被选中，这里取消 ----
  // 派发 mouseleave 让 Basecoat 自己把高亮复位，内部状态保持一致；键盘打开（detail 为 0）时保留高亮。
  document.addEventListener("click", function (e) {
    var trigger = e.target.closest("#user-menu-trigger");
    if (!trigger || e.detail === 0 || trigger.getAttribute("aria-expanded") !== "true") return;
    var menu = document.getElementById("user-menu-menu");
    if (menu) menu.dispatchEvent(new MouseEvent("mouseleave"));
  });

  // ---- 设置表单“恢复默认”：只在有字段偏离默认值时显示；点击后把带 data-default 的字段填回默认值（需再点保存） ----
  // 按钮所属的表单：在表单内，或用 form 属性关联（弹框底栏的按钮在表单外面）。
  function resetForm(btn) {
    return btn.form || btn.closest("form") || (btn.getAttribute("form") && document.getElementById(btn.getAttribute("form")));
  }
  function isDefault(el) {
    return el.type === "checkbox" ? el.checked === (el.dataset.default === "on") : String(el.value).trim() === el.dataset.default;
  }
  function syncResetButtons(root) {
    (root || document).querySelectorAll("[data-reset-defaults]").forEach(function (btn) {
      var form = resetForm(btn);
      if (form) btn.hidden = Array.from(form.querySelectorAll("[data-default]")).every(isDefault);
    });
  }
  ["input", "change"].forEach(function (type) {
    document.addEventListener(type, function (e) {
      var form = e.target.closest && e.target.closest("form");
      if (!form) return;
      // 恢复默认按钮可能在表单内，也可能用 form 属性关联在表单外。
      var outside = form.id && document.querySelectorAll('[data-reset-defaults][form="' + form.id + '"]').length;
      if (form.querySelector("[data-reset-defaults]") || outside) syncResetButtons(outside ? document : form);
    });
  });
  document.addEventListener("click", function (e) {
    var btn = e.target.closest("[data-reset-defaults]");
    if (!btn) return;
    var form = resetForm(btn);
    if (!form) return;
    form.querySelectorAll("[data-default]").forEach(function (el) {
      if (el.type === "checkbox") el.checked = el.dataset.default === "on";
      else el.value = el.dataset.default;
    });
    syncResetButtons(document);
    // 弹框里的值只用于本次生成，不需要保存。
    if (!btn.closest("dialog")) toast("success", "已填入默认值，点“保存”后生效");
  });

  // ---- 工具栏：偏离默认值的筛选加主色描边，提示当前处于筛选状态（默认值见 data-default） ----
  function markFilters() {
    document.querySelectorAll(".toolbar select").forEach(function (s) {
      var def = s.hasAttribute("data-default") ? s.dataset.default : s.options[0].value;
      s.classList.toggle("border-primary/50", s.value !== def);
    });
  }
  document.addEventListener("change", function (e) { if (e.target.closest(".toolbar")) markFilters(); });

  // ---- 历史列表：多选、单条删除、批量删除、删除筛选结果、每页条数 ----
  //
  // 列表容器 .history 内有 .bulk-bar（批量操作栏）与若干 .history-row（每条记录，data-id 为提交的 id）。
  // 删除成功后服务端触发 history-changed，列表容器重新加载当前页。
  function syncBulk(box) {
    var bar = box.querySelector(".bulk-bar");
    if (!bar) return;
    var picks = box.querySelectorAll(".bulk-pick");
    var picked = box.querySelectorAll(".bulk-pick:checked");
    var all = bar.querySelector(".bulk-all");
    all.checked = picks.length > 0 && picked.length === picks.length;
    all.indeterminate = picked.length > 0 && picked.length < picks.length;
    var on = picked.length > 0;
    bar.querySelector(".bulk-picked").classList.toggle("hidden", !on);
    bar.querySelector(".bulk-picked").classList.toggle("inline-flex", on);
    bar.querySelector(".bulk-count").textContent = "已选 " + picked.length + " 条";
    var filter = bar.querySelector(".bulk-filter");
    if (filter) filter.hidden = on;
    box.querySelectorAll(".history-row").forEach(function (row) {
      var cb = row.querySelector(".bulk-pick");
      row.classList.toggle("is-picked", !!(cb && cb.checked));
    });
  }

  function postDelete(box, body, confirmText) {
    if (!confirm(confirmText)) return;
    var bar = box.querySelector(".bulk-bar");
    var action = bar ? bar.dataset.action : box.dataset.action;
    if (window.htmx) {
      htmx.ajax("POST", action, { values: body, swap: "none", source: box });
    }
  }

  document.addEventListener("change", function (e) {
    var box = e.target.closest(".history");
    if (!box) return;
    if (e.target.classList.contains("bulk-all")) {
      box.querySelectorAll(".bulk-pick").forEach(function (cb) { cb.checked = e.target.checked; });
    }
    if (e.target.classList.contains("bulk-all") || e.target.classList.contains("bulk-pick")) syncBulk(box);
    // 每页条数：回到第 1 页，保留筛选条件。
    if (e.target.classList.contains("pager-size")) {
      var s = e.target;
      var q = new URLSearchParams(s.dataset.query);
      q.set("size", s.value);
      var url = s.dataset.path + "?" + q.toString();
      document.querySelectorAll('.toolbar input[name="size"]').forEach(function (i) { i.value = s.value; });
      if (window.htmx) htmx.ajax("GET", url, { target: s.dataset.target, swap: "outerHTML" });
    }
  });

  document.addEventListener("click", function (e) {
    var box = e.target.closest(".history");
    if (!box) return;
    var row = e.target.closest(".history-row");
    if (e.target.closest(".row-delete") && row) {
      postDelete(box, { id: row.dataset.id }, "删除这条记录？");
      return;
    }
    var bar = e.target.closest(".bulk-bar");
    if (!bar) return;
    if (e.target.closest(".bulk-clear")) {
      box.querySelectorAll(".bulk-pick").forEach(function (cb) { cb.checked = false; });
      syncBulk(box);
    } else if (e.target.closest(".bulk-delete")) {
      var ids = Array.from(box.querySelectorAll(".bulk-pick:checked")).map(function (cb) { return cb.value; });
      if (ids.length) postDelete(box, { id: ids }, "删除选中的 " + ids.length + " 条记录？");
    } else if (e.target.closest(".bulk-filter")) {
      var total = e.target.closest(".bulk-filter").dataset.total;
      if (bar.hasAttribute("data-all")) {
        postDelete(box, { all: "1" }, "删除全部 " + total + " 条记录？此操作不可撤销。");
      } else {
        postDelete(box, { scope: "filter", query: bar.dataset.query }, "删除当前筛选条件下的全部 " + total + " 条记录（不只本页）？");
      }
    }
  });

  // ---- 简报卡片：长正文默认折叠（展开全文），复制正文 ----
  function initDigests(root) {
    root.querySelectorAll(".digest-body").forEach(function (body) {
      if (body.dataset.init) return;
      body.dataset.init = "1";
      var btn = body.parentElement.querySelector(".digest-expand");
      // 只有确实超出折叠高度时才折叠，避免短简报出现无意义的“展开”。
      body.classList.add("is-collapsed");
      if (body.scrollHeight - body.clientHeight > 40) {
        if (btn) btn.hidden = false;
      } else {
        body.classList.remove("is-collapsed");
      }
    });
  }
  document.addEventListener("click", function (e) {
    var exp = e.target.closest(".digest-expand");
    if (exp) {
      var body = exp.parentElement.querySelector(".digest-body");
      var open = body.classList.toggle("is-collapsed") === false;
      exp.firstChild.textContent = open ? "收起" : "展开全文";
      exp.querySelector("svg") && exp.querySelector("svg").classList.toggle("rotate-180", open);
      return;
    }
    var cp = e.target.closest(".digest-copy");
    if (!cp) return;
    var text = cp.closest("article").querySelector(".digest-body").innerText;
    var done = function () { toast("success", "已复制"); };
    if (navigator.clipboard && window.isSecureContext) {
      navigator.clipboard.writeText(text).then(done, function () { toast("error", "复制失败"); });
    } else {
      // 非 HTTPS 时没有 Clipboard API，退回到选区复制。
      var ta = document.createElement("textarea");
      ta.value = text; ta.style.position = "fixed"; ta.style.opacity = "0";
      document.body.appendChild(ta); ta.select();
      try { document.execCommand("copy"); done(); } catch (err) { toast("error", "复制失败"); }
      ta.remove();
    }
  });
  // 列表局部刷新（翻页、删除、生成后）也要初始化新插入的卡片。
  document.addEventListener("htmx:afterSettle", function (e) { initDigests(e.detail.elt.parentElement || document); });

  // ---- 文章历史：按 ID 拉取单条卡片；属于当前筛选分类时插入或替换，不再属于时移除 ----
  function fetchHTML(url) {
    return fetch(url, { headers: { "HX-Request": "true" }, credentials: "same-origin" })
      .then(function (r) { return r.ok ? r.text() : ""; });
  }
  function applyItem(html) {
    var t = document.createElement("template");
    t.innerHTML = html.trim();
    var el = t.content.firstElementChild;
    if (!el) return;
    document.querySelectorAll('[data-live="item"]').forEach(function (box) {
      var want = box.dataset.view; // all 为全部；其余与卡片的 data-view 一一对应
      var fits = want === "all" || want === el.dataset.view;
      var existing = box.querySelector("#" + CSS.escape(el.id));
      if (existing) {
        if (fits) existing.replaceWith(el.cloneNode(true)); else existing.remove();
        syncBulk(box);
        return;
      }
      if (!fits) return;
      // 列表原本为空时没有批量操作栏和分页信息，直接重新加载当前页最简单。
      var list = box.querySelector(".history-items");
      if (!list || !box.querySelector(".bulk-bar")) {
        if (window.htmx) htmx.trigger(document.body, "history-changed");
        return;
      }
      var node = el.cloneNode(true);
      node.classList.add("flash-new");
      list.prepend(node);
      syncBulk(box);
    });
    if (window.htmx) htmx.process(document.getElementById("main"));
  }

  // ---- SSE：只在用得到的页面保持连接，换页时按需建立或断开 ----
  var es = null;
  function isDigestPage() { return location.pathname === "/" || location.pathname === "/digests"; }
  function syncSSE() {
    var need = !!document.querySelector('[data-live="item"]') || isDigestPage();
    if (need && !es && window.EventSource) {
      es = new EventSource("/events");
      es.addEventListener("item", function (e) {
        pageCache.clear();
        if (document.querySelector('[data-live="item"]')) fetchHTML("/items/" + e.data).then(applyItem);
      });
      // 简报一天几次，原地刷新当前页足够简单。
      es.addEventListener("digest", function () {
        pageCache.clear();
        if (isDigestPage()) navigate(location.href, { replace: true, fresh: true, scroll: window.scrollY });
      });
      // 来源状态变化：总览页的接口状态表自己监听 status-changed 局部刷新（模板里限流 2 秒）。
      es.addEventListener("status", function () {
        if (document.getElementById("status-rows")) document.body.dispatchEvent(new CustomEvent("status-changed"));
      });
      // 断线重连后状态可能已变，补刷一次。
      es.addEventListener("open", function () {
        if (document.getElementById("status-rows")) document.body.dispatchEvent(new CustomEvent("status-changed"));
      });
    } else if (!need && es) {
      es.close();
      es = null;
    }
  }

  // ---- 每次显示新页面（首次加载或站内导航）时初始化页面内的交互 ----
  function initPage(root) {
    markFilters();
    syncResetButtons(root);
    syncSSE();
    // 文章规则表单：打开“全部接收”时隐藏条件区。
    var passAll = root.querySelector('input[name="pass_all"]');
    var conds = root.querySelector("#conds");
    if (passAll && conds) passAll.addEventListener("change", function () { conds.hidden = passAll.checked; });
    initPicker(root);
    initDigests(root);
  }

  // ---- 补货规则表单：商家 → 套餐两级选择 ----
  //
  // 页面只带商家行；套餐（两千多款）从 /stock/catalog 取 JSON，展开商家或搜索命中时才渲染。
  // 单款套餐的选择保存在 picked 里，同步成隐藏字段提交，因此未展开的商家也不会丢选择。
  function esc(s) {
    return String(s == null ? "" : s).replace(/[&<>"']/g, function (c) {
      return { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c];
    });
  }
  function statusBadge(status, inStock) {
    if (status === "preorder") return '<span class="badge" data-variant="success">预订</span>';
    if (inStock) return '<span class="badge" data-variant="success">有货</span>';
    if (status === "sold_out") return '<span class="badge" data-variant="secondary">售罄</span>';
    return '<span class="badge" data-variant="outline">未知</span>';
  }
  // 部分商家的产品线只是内部编号（如 "28"、"pr"），对人无意义，不展示。与服务端 lineLabel 一致。
  function lineLabel(line) { return Array.from(line || "").length > 4 ? line : ""; }

  function initPicker(root) {
    var picker = root.querySelector(".picker-list");
    if (!picker) return;
    var search = root.querySelector(".picker-search");
    var onlyInStock = root.querySelector(".picker-instock");
    var countEl = root.querySelector(".picker-count");
    var hidden = root.querySelector(".picker-hidden");
    var picked = new Set(JSON.parse(picker.dataset.picked || "[]"));
    var catalog = null; // 商家 ID → [[ID, 名称, 产品线, 配置, 价格, 状态, 有货, 搜索文本], ...]
    var byID = {};
    picker.querySelectorAll(".pm").forEach(function (m) { byID[m.dataset.merchant] = m; });
    var midOf = function (id) { return String(id).split(":")[0]; };
    var isWhole = function (m) { return !!m && m.querySelector(".pm-check").checked; };
    var filter = { q: "", stockOnly: false };

    function syncHidden() {
      var html = "";
      picked.forEach(function (id) {
        if (!isWhole(byID[midOf(id)])) html += '<input type="hidden" name="products" value="' + esc(id) + '">';
      });
      hidden.innerHTML = html;
    }

    // 汇总当前选择，并在每个商家行上标出“整家”或“已选 n 款”。
    function refresh() {
      var counts = {};
      picked.forEach(function (id) { var k = midOf(id); counts[k] = (counts[k] || 0) + 1; });
      var whole = 0, n = 0;
      Object.keys(byID).forEach(function (k) {
        var m = byID[k], all = isWhole(m), c = all ? 0 : (counts[k] || 0);
        m.querySelector(".pm-picked").textContent = all ? "整家" : (c ? "已选 " + c + " 款" : "");
        m.classList.toggle("has-pick", all || c > 0);
        if (all) whole++; else n += c;
      });
      countEl.textContent = (whole || n) ? "已选 " + whole + " 家整家、" + n + " 款套餐" : "";
    }

    function rowVisible(r, nameHit) {
      return (nameHit || r[7].indexOf(filter.q) >= 0) && (!filter.stockOnly || r[6]);
    }
    function nameHit(m) {
      var name = (m.querySelector(".pm-name").textContent + " " + m.dataset.merchant).toLowerCase();
      return filter.q === "" || name.indexOf(filter.q) >= 0;
    }
    // 只处理已渲染的套餐行，行顺序与目录数据一致。
    function applyRows(m) {
      var rows = catalog && catalog[m.dataset.merchant];
      if (!rows || !m.dataset.rendered) return;
      var hit = nameHit(m);
      var lis = m.querySelectorAll("li");
      rows.forEach(function (r, i) { if (lis[i]) lis[i].hidden = !rowVisible(r, hit); });
    }

    function renderList(m) {
      if (m.dataset.rendered) return;
      var ul = m.querySelector("ul");
      if (!catalog) {
        ul.innerHTML = '<li class="py-2 ps-9 pe-3 text-sm text-muted-foreground">加载中…</li>';
        return;
      }
      var whole = isWhole(m);
      var html = "";
      (catalog[m.dataset.merchant] || []).forEach(function (r) {
        var label = lineLabel(r[2]);
        html += '<li' + (r[6] ? " data-instock" : "") + '>' +
          '<label class="grid cursor-pointer grid-cols-[auto_1fr_auto_auto] items-center gap-x-3 gap-y-0.5 py-2 ps-9 pe-3 text-sm hover:bg-muted/50 sm:grid-cols-[auto_minmax(0,1fr)_14rem_6rem_3.5rem]">' +
          '<input type="checkbox" class="input pp-check max-sm:row-span-2" value="' + esc(r[0]) + '"' +
          (whole || picked.has(r[0]) ? " checked" : "") + (whole ? " disabled" : "") + '>' +
          '<span class="min-w-0 max-sm:col-span-3">' + esc(r[1]) + (label ? ' <span class="text-xs text-muted-foreground">' + esc(label) + "</span>" : "") + "</span>" +
          '<span class="truncate text-xs text-muted-foreground">' + esc(r[3]) + "</span>" +
          '<span class="text-end text-xs tabular-nums">' + esc(r[4]) + "</span>" +
          '<span class="justify-self-end">' + statusBadge(r[5], r[6]) + "</span>" +
          "</label></li>";
      });
      ul.innerHTML = html || '<li class="py-2 ps-9 pe-3 text-sm text-muted-foreground">没有套餐</li>';
      m.dataset.rendered = "1";
      applyRows(m);
    }

    // 搜索：商家名命中时显示整家；只命中套餐时展开该商家并只显示命中的套餐。
    function applyFilter() {
      filter.q = (search.value || "").trim().toLowerCase();
      filter.stockOnly = onlyInStock.checked;
      Object.keys(byID).forEach(function (k) {
        var m = byID[k], hit = nameHit(m);
        var rows = catalog ? catalog[k] || [] : null;
        var anyItem = rows ? rows.some(function (r) { return rowVisible(r, hit); }) : hit;
        m.hidden = !(anyItem || (hit && !filter.stockOnly));
        if (filter.q !== "" && !hit && anyItem) m.open = true;
        if (m.open) renderList(m);
        applyRows(m);
      });
    }

    // details 的 toggle 不冒泡，在捕获阶段统一处理。
    picker.addEventListener("toggle", function (e) {
      if (e.target.classList && e.target.classList.contains("pm") && e.target.open) renderList(e.target);
    }, true);

    // 勾选商家 = 整家：清掉该商家的单款选择，已渲染的套餐全部打勾并禁用；取消整家则全部取消。
    picker.addEventListener("change", function (e) {
      var m = e.target.closest(".pm");
      if (!m) return;
      if (e.target.classList.contains("pm-check")) {
        var mid = m.dataset.merchant;
        Array.from(picked).forEach(function (id) { if (midOf(id) === mid) picked.delete(id); });
        m.querySelectorAll(".pp-check").forEach(function (c) { c.checked = e.target.checked; c.disabled = e.target.checked; });
      } else if (e.target.classList.contains("pp-check")) {
        if (e.target.checked) picked.add(e.target.value); else picked.delete(e.target.value);
      }
      syncHidden();
      refresh();
    });
    // 点商家行上的复选框不要顺带展开 / 收起。
    picker.addEventListener("click", function (e) {
      if (e.target.classList.contains("pm-check")) e.stopPropagation();
    }, true);
    search.addEventListener("input", applyFilter);
    onlyInStock.addEventListener("change", applyFilter);

    // 已有部分选择的商家默认展开，方便核对。
    picked.forEach(function (id) {
      var m = byID[midOf(id)];
      if (m && !isWhole(m)) m.open = true;
    });
    syncHidden();
    refresh();

    fetch(picker.dataset.catalog, { credentials: "same-origin" })
      .then(function (r) { if (!r.ok) throw new Error("HTTP " + r.status); return r.json(); })
      .then(function (data) {
        Object.keys(data).forEach(function (k) {
          data[k].forEach(function (r) { r[7] = (r[1] + " " + r[2] + " " + r[3]).toLowerCase(); });
        });
        catalog = data;
        picker.querySelectorAll(".pm[open]").forEach(function (m) { delete m.dataset.rendered; renderList(m); });
        applyFilter();
      })
      .catch(function () {
        toast("error", "套餐列表加载失败，请刷新重试");
        picker.querySelectorAll(".pm[open] ul").forEach(function (ul) {
          ul.innerHTML = '<li class="py-2 ps-9 pe-3 text-sm text-destructive">加载失败，请刷新重试</li>';
        });
      });
  }

  initPage(document.getElementById("main") || document.body);
})();
