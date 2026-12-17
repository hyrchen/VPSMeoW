// 目录只在商家页和我的订阅页加载；站内导航替换 main 后由 app.js 重新初始化。
(() => {
  'use strict';
  const labels = {merchant: '整家', series: '系列', product: '单款', keyword: '关键词'};
  const compare = new Intl.Collator('zh-CN', {numeric: true, sensitivity: 'base'});
  function el(tag, cls, ...children) {
    const node = document.createElement(tag);
    if (cls) node.className = cls;
    node.append(...children);
    return node;
  }
  function link(label, href, cls = 'sub-link') {
    const node = el('a', cls, label);
    node.href = href;
    return node;
  }
  function button(text, fn, variant = 'outline') {
    const node = el('button', 'btn', text);
    node.type = 'button';
    node.dataset.variant = variant;
    node.dataset.size = 'sm';
    node.addEventListener('click', fn);
    return node;
  }
  const small = text => el('span', 'sub-muted', text);
  const path = (id, line, product) => {
    const params = new URLSearchParams({merchant: id});
    if (line != null) params.set('line', line);
    if (product) params.set('product', product);
    return '/stock?' + params;
  };
  function normalize(s) {
    return {merchant: s.merchants || [], series: s.series || [], product: s.products || [], keyword: s.keywords || []};
  }
  // 目录以位置数组传输，只在此处解包。产品线按原始值订阅，展示名称不参与回传。
  function merchant({id, name, items}) {
    const series = new Map();
    const products = (items || []).map(([pid, title, line, spec, price, status, stock, url]) => {
      const p = {id: pid, title, line, spec, price, status, stock, url, merchant: id,
        search: [name, line, title, spec].join(' ').toLowerCase()};
      if (!series.has(line)) series.set(line, []);
      series.get(line).push(p);
      return p;
    });
    return {id, name, products, series, grouped: products.some(p => p.line)};
  }

  window.initSubscriptions = root => {
    const page = root.querySelector('[data-subscriptions]');
    if (!page || page.dataset.ready) return;
    page.dataset.ready = '1';
    const find = sel => page.querySelector(sel);
    const dialog = find('dialog');
    find('[data-subs-close]').onclick = () => dialog.close();
    dialog.addEventListener('close', () => {
      const input = dialog.querySelector('input[type=password]');
      if (input) input.value = '';
      const clear = dialog.querySelector('[name=clear_exchange_token]');
      if (clear) clear.checked = false;
    });
    if (page.dataset.subscriptions === 'exchange') return;
    const mine = page.dataset.subscriptions === 'mine';
    const results = find('[data-results]');
    const message = find('.sub-message');
    const params = new URLSearchParams(location.search);
    const search = find('[data-search]');
    const available = find('[data-stock]');
    const only = find('[data-subscribed]');
    const wordForm = find('.sub-keyword');
    const word = find('#sub-word');
    let merchants, products, selected, saving = false;
    let section = 'all';
    let timer;

    function feedback(text, error = false) {
      clearTimeout(timer);
      message.textContent = text;
      message.classList.toggle('sub-error', error);
      if (error || !saving) timer = setTimeout(() => { message.textContent = ''; }, error ? 7000 : 2500);
    }
    function has(kind, value, id) {
      return kind === 'series' ? selected.series.some(x => x.merchant === id && x.line === value) : selected[kind].includes(value);
    }
    function covers(p) {
      if (has('merchant', p.merchant)) return '整家';
      if (has('series', p.line, p.merchant)) return '系列';
      const fields = [p.merchant, merchants.get(p.merchant).name, p.line, p.title, p.spec];
      if (selected.keyword.some(k => fields.some(f => f.toLowerCase().includes(k.toLowerCase())))) return '关键词';
      return '';
    }
    function subscribed(p) { return has('product', p.id) || covers(p); }
    function setBusy(busy) {
      saving = busy;
      page.querySelectorAll('[data-toggle], .sub-keyword input, .sub-keyword button').forEach(n => { n.disabled = busy; });
    }
    async function save(kind, value, enabled, id) {
      if (saving || !selected) return;
      setBusy(true);
      feedback('正在保存…');
      const body = new URLSearchParams({kind, value, enabled});
      if (kind === 'series') body.set('merchant', id);
      try {
        const res = await fetch('/stock/subscription', {method: 'POST', body});
        if (res.redirected) throw new Error('登录已过期，请重新登录。');
        if (!res.ok) throw new Error((await res.text()).trim() || '保存失败，请重试。');
        selected = normalize(await res.json());
      } catch (e) {
        feedback(e instanceof TypeError || e instanceof SyntaxError ? '保存结果未知，请刷新核对。' : e.message, true);
        return;
      } finally {
        setBusy(false);
      }
      if (!page.isConnected) return;
      if (kind === 'keyword' && enabled) {
        wordForm.hidden = true;
        word.value = '';
        section = 'keyword';
      }
      render();
      feedback((enabled ? '已订阅' : '已取消订阅') + ' · ' + labels[kind]);
    }
    function toggle(kind, value, name, id) {
      const active = has(kind, value, id);
      const subscribe = {merchant:'订阅整家', series:'订阅整个系列', product:'单独订阅'};
      const text = active ? (mine ? '取消订阅' : `取消${labels[kind]}订阅`) : subscribe[kind];
      const btn = button(text, () => save(kind, value, !active, id), active ? 'secondary' : 'outline');
      btn.setAttribute('aria-label', `${text}：${name}`);
      btn.dataset.toggle = JSON.stringify([kind, value, id]);
      btn.disabled = saving;
      return btn;
    }
    function counts(rows) {
      const n = rows.filter(p => p.stock).length;
      return el('span', 'sub-tally', small(`${rows.length} 款`), el('span', n ? 'sub-green' : 'sub-muted', `${n} 有货`));
    }
    function productRow(p) {
      const title = el('div', 'sub-name', el('strong', '', p.title));
      const state = p.status === 'preorder' ? '预订' : p.stock ? '有货' : p.status === 'sold_out' ? '售罄' : '未知';
      const status = el('span', 'badge', state);
      status.dataset.variant = state === '预订' ? 'warning' : p.stock ? 'success' : 'secondary';
      title.append(status);
      const by = covers(p);
      if (by) title.append(small(`${by}已覆盖`));
      const actions = el('div', 'sub-actions');
      if (/^https?:\/\//i.test(p.url)) {
        const buy = link('购买 ↗', p.url);
        buy.target = '_blank';
        buy.rel = 'noopener noreferrer';
        actions.append(buy);
      }
      actions.append(toggle('product', p.id, p.title));
      const row = el('div', 'sub-product', title, small(p.spec || '暂无配置'), el('strong', '', p.price || '—'), actions);
      if (p.id === params.get('product')) row.classList.add('sub-highlight');
      return row;
    }
    function empty(text, action) {
      const box = el('div', 'sub-empty', text);
      if (action) box.append(action);
      results.append(box);
    }
    function catalog() {
      const q = search.value.trim().toLowerCase();
      const matches = p => (!q || p.search.includes(q)) && (!available.checked || p.stock) && (!only.checked || subscribed(p));
      const id = params.get('merchant');
      if (!id) {
        const grid = el('div', 'sub-grid');
        for (const m of merchants.values()) {
          const whole = has('merchant', m.id);
          const partial = m.products.some(subscribed) || selected.series.some(s => s.merchant === m.id);
          if (!m.products.some(matches) && (available.checked || !m.name.toLowerCase().includes(q) || (only.checked && !whole && !partial))) continue;
          const tile = link(el('strong', '', m.name), path(m.id), 'sub-tile');
          tile.append(counts(m.products));
          if (whole || partial) tile.append(el('span', 'sub-mark', whole ? '已订阅整家' : '部分订阅'));
          grid.append(tile);
        }
        if (grid.childElementCount) results.append(grid);
        else if (!merchants.size) empty('尚未获取商家目录，请点击“立即更新”。');
        else noMatches();
        return;
      }
      const m = merchants.get(id);
      if (!m) return empty('该商家已不在目录中。', link('返回商家订阅', '/stock'));
      const line = m.grouped ? params.get('line') : null;
      const rows = line == null ? m.products : m.series.get(line);
      const crumbs = el('div', 'sub-crumbs', link('全部商家', '/stock'), ' / ');
      if (line != null) crumbs.append(link(m.name, path(id)), ' / ', line || '其他套餐');
      else crumbs.append(m.name);
      results.append(crumbs);
      if (!rows) return empty('该系列已不在目录中。', link('返回商家', path(id)));
      const group = line == null && m.grouped;
      const summary = el('div', 'sub-meta', el('h2', '', line == null ? m.name : line || '其他套餐'));
      if (group) summary.append(small(`${m.series.size} 个系列`));
      summary.append(counts(rows));
      if (line != null && has('merchant', id)) summary.append(small('整家已覆盖'));
      const head = el('div', 'sub-bar', summary);
      if (line == null) head.append(toggle('merchant', id, m.name));
      else if (line) head.append(toggle('series', line, line, id));
      results.append(head);
      const list = el('div', 'sub-list');
      if (group) {
        for (const [key, items] of m.series) {
          if (!items.some(matches)) continue;
          const a = link(el('strong', '', key || '其他套餐'), path(id, key), 'sub-series');
          if (has('series', key, id)) a.append(small('已订阅系列'));
          else if (has('merchant', id)) a.append(small('整家已覆盖'));
          else if (items.some(subscribed)) a.append(small('部分订阅'));
          a.append(counts(items), el('span', 'sub-arrow', '›'));
          list.append(a);
        }
      } else {
        for (const p of rows.filter(matches)) list.append(productRow(p));
      }
      if (list.childElementCount) results.append(list);
      else if (!rows.length) empty('该商家暂无套餐。');
      else noMatches();
    }
    function noMatches() {
      empty('没有符合筛选条件的结果。', button('清除筛选', () => {
        search.value = '';
        available.checked = only.checked = false;
        render();
      }));
    }
    function subscriptionRow(kind, entry) {
      let value = entry, id, label = entry, href, detail;
      if (kind === 'merchant') {
        const m = merchants.get(value);
        label = m?.name || value;
        if (m) href = path(value);
      } else if (kind === 'series') {
        id = entry.merchant;
        value = entry.line;
        const m = merchants.get(id);
        label = `${m?.name || id} / ${value}`;
        if (m?.series.has(value)) href = path(id, value);
        if (has('merchant', id)) detail = '整家已覆盖';
      } else if (kind === 'product') {
        const p = products.get(value);
        if (p) {
          const m = merchants.get(p.merchant);
          label = `${m.name} / ${p.title}`;
          href = path(m.id, m.grouped ? p.line : null, p.id);
          detail = [p.price, covers(p) && `${covers(p)}已覆盖`].filter(Boolean).join(' · ');
        }
      }
      const info = el('div', 'sub-name', href ? link(label, href) : label);
      if (kind !== 'keyword' && !href) info.append(small('目录中未找到'));
      if (detail) info.append(small(detail));
      return el('div', 'sub-entry', info, toggle(kind, value, label, id));
    }
    function mySubscriptions() {
      const filters = find('[data-filters]');
      filters.replaceChildren();
      for (const [kind, label] of Object.entries({all:'全部', ...labels})) {
        const btn = button(kind === 'all' ? label : `${label} ${selected[kind].length}`, () => {
          section = kind;
          render();
          filters.querySelector('[aria-pressed=true]').focus();
        }, section === kind ? 'secondary' : 'ghost');
        btn.setAttribute('aria-pressed', section === kind);
        filters.append(btn);
        if (kind === 'all' || (section !== 'all' && section !== kind) || !selected[kind].length) continue;
        const list = el('div', 'sub-list');
        for (const entry of selected[kind]) list.append(subscriptionRow(kind, entry));
        results.append(el('h2', 'sub-section', `${label}订阅`), list);
      }
      if (!results.childElementCount) empty(section === 'keyword' ? '还没有关键词，请点击“添加关键词”。' : '这里还没有订阅。', section === 'keyword' ? null : link('浏览商家', '/stock'));
    }
    function render() {
      if (!selected) return;
      results.replaceChildren();
      find('[data-counts]').textContent = Object.keys(labels).map(k => `${labels[k]} ${selected[k].length}`).join(' · ');
      if (mine) mySubscriptions();
      else catalog();
    }
    if (mine) {
      find('[data-add-keyword]').onclick = () => { wordForm.hidden = false; word.focus(); };
      find('[data-cancel]').onclick = () => { wordForm.hidden = true; find('[data-add-keyword]').focus(); };
      wordForm.onsubmit = e => {
        e.preventDefault();
        const value = word.value.trim();
        if (!value) return feedback('请输入关键词。', true);
        if (!selected) return feedback('请先加载订阅。', true);
        if (selected.keyword.some(k => k.toLowerCase() === value.toLowerCase())) return feedback('该关键词已订阅。', true);
        save('keyword', value, true);
      };
    } else {
      search.oninput = available.onchange = only.onchange = render;
    }
    async function load() {
      results.setAttribute('aria-busy', 'true');
      results.textContent = '正在加载订阅与商家目录…';
      try {
        const res = await fetch('/stock/catalog', {cache:'no-store'});
        if (res.redirected || !res.ok) throw new Error();
        const data = await res.json();
        const sorted = (data.merchants || []).map(merchant).sort((a,b) => compare.compare(a.name, b.name));
        merchants = new Map(sorted.map(m => [m.id, m]));
        products = new Map(sorted.flatMap(m => m.products.map(p => [p.id, p])));
        selected = normalize(data.subscription);
        render();
        find('.sub-highlight')?.scrollIntoView({block:'center'});
      } catch {
        results.replaceChildren();
        empty('目录加载失败，请检查连接和登录状态。', button('重新加载', load));
      } finally {
        results.setAttribute('aria-busy', 'false');
      }
    }
    load();
  };
})();
