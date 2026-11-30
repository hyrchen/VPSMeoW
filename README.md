<div align="center">
  <img src="internal/web/static/favicon.svg" width="64" height="64" alt="">
  <h1>VPSMeoW</h1>
  <p>VPS 补货、商家公告与博主文章的个人监控看板，推送到 MeoW，并由 AI 定时汇总成简报</p>
</div>

<p align="center">
  <a href="https://github.com/hyrchen/VPSMeoW/releases"><img src="https://img.shields.io/github/v/release/hyrchen/VPSMeoW?label=Release&color=3b82f6" alt="Release"></a>
  <a href="https://github.com/hyrchen/VPSMeoW/blob/main/LICENSE"><img src="https://img.shields.io/github/license/hyrchen/VPSMeoW?color=10b981" alt="License"></a>
</p>

---

## ✨ 能做什么

VPSMeoW 是 [SeedMeow](https://github.com/hyrchen/SeedMeow) 的延续：把“盯论坛关键词”扩展成“盯 VPS 圈子里值得关注的一切”，并由 AI 定时把各渠道的信息整理成一份简报。

| 来源 | 获取方式 | 处理 |
| --- | --- | --- |
| [StockPing](https://stockping.meowvps.com/) 补货 | 商家与套餐目录每 30 分钟预取一次；事件只对启用的补货规则涉及的商家长轮询 | 补货规则：选整家商家或其中几款套餐；可选冷却防刷屏；不经过 AI |
| [NodeSeek](https://www.nodeseek.com/) | RSS | 文章规则（关键词 / 组合词 / 正则 / 作者 / 版块 / 屏蔽词） |
| [MeowVPS 博客](https://meowvps.com/) | RSS | 默认规则：全部接收并推送 |
| [国外VPS测评](https://www.gwvpsceping.com/) | WordPress REST API | 默认规则：全部接收、不单条推送，只用于历史和简报（广告较多） |

- **规则**：推送条件统一是一条条规则，每条都能随时启用或停用。
  - 文章规则：选作用的来源，写条件，可选是否单条推送到 MeoW。一篇文章命中任意一条启用的规则就会进入文章历史和简报；命中的规则里有一条开启了单条推送，还会推送到 MeoW。
  - 补货规则：选一整家商家，或展开商家只勾其中几款套餐；可单独设置售罄是否推送。新建时的商家与套餐列表来自预取的目录，带搜索和“只看有货”。
  - 从旧版升级时自动迁移：每个来源原来的规则集变成一条文章规则，订阅的商家变成整家规则，关注的套餐按商家合并成规则，推送行为不变。
- **定时简报**（默认关闭）：开启后每天在设定的时间（默认 09:00、21:00）把上次简报以来命中的文章和补货事件交给 AI，按可自定义的提示词整理成一段文字，推送到 MeoW 并保存在“简报”页。没有新内容时跳过，不调用 AI。生成失败会在 1、5、15 分钟后重试，仍失败则推送一条系统通知（受失败告警开关控制）；推送失败的简报每 5 分钟补推一次。默认提示词只挑“值得买”的机器，一句话结论在前，全文约 300 字；素材里同标题的帖子会合并，并注明每篇命中的规则条件。文章与补货的素材上限分开设置（默认 80 篇、40 个套餐，0 为不取该类），超过上限时保留最新的，并注明省略了多少；定时简报取“上次定时简报以来”的内容，停机很久后最多往前取 48 小时（可设置）。每份简报都保存交给 AI 的素材原文，以及所用模型、token 用量和耗时，可在卡片上“查看素材”；设置页可以预览下一次的素材，方便调提示词。“立即生成”可以临时选时间范围（默认最近 24 小时，可设置）和条数，先预览素材再生成；不推送也不影响定时简报的区间，需要时点卡片上的推送按钮。兼容 OpenAI Chat Completions 接口（DeepSeek、OpenAI 等）。
- **MeoW 推送**：按“补货 / NodeSeek / MeowVPS / 国外VPS测评 / 简报 / 系统”六类分类（App 内可筛选），每类有独立图标。标题直接给出结论，不写时间和链接（点击通知即跳转原文或购买页）；补货通知的正文带配置和价格；同一商家一次补货 3 个以上套餐合并成一条，规则里单独勾选的套餐始终单独推送。
- **启动与自检**：启动时推送各来源状态，之后默认每 24 小时自检一次，并提示 GitHub 上的新版本。
- **前端看板**：
  - 总览：今日数据、各来源与 AI 接口状态、最新一条简报。
  - 简报：历史（长简报折叠显示，可复制、推送或重新推送、查看素材）；接口与生成设置（AI 接口、生成时间、提示词、素材预览）。
  - 文章：规则（含来源开关与轮询间隔）；历史（新文章实时出现）。
  - 补货：规则（含总开关、新商家提醒、冷却与时效）；历史（补货、售罄与新上架；范围分全部事件、已推送（默认）、未推送、规则外，可按商家、类型、关键词筛选）。
  - 右上角账号胶囊：推送设置（MeoW 昵称、告警、自检）、修改账号密码（需验证当前密码）、退出。
  - 运行日志不在网页上显示，用 `docker logs vpsmeow` 查看。
- **可靠性**：首次启动只建立基线不刷历史；推送失败自动重试；来源连续失败 3 次且持续 10 分钟以上才告警，恢复后通知；StockPing 断点续传，可设时效让过期事件只记录不推送。

## 🚀 部署

只支持 Docker，一行命令：

```bash
docker run -d --name vpsmeow --restart unless-stopped -p 8080:8080 -v vpsmeow-data:/data ghcr.io/hyrchen/vpsmeow:latest
```

打开 `http://服务器IP:8080`，首次访问会要求创建管理员账号。创建时需要填写初始化令牌，它在启动时打印在日志里（每次启动重新生成，账号创建后不再需要）：

```bash
docker logs vpsmeow 2>&1 | grep setup_token
```

之后点右上角的账号胶囊打开“推送设置”填写 MeoW 昵称，在“简报 → 接口与生成设置”填写 AI 接口即可。不需要任何环境变量，全部配置保存在 `/data/vpsmeow.db`。

- 更新：`docker pull ghcr.io/hyrchen/vpsmeow:latest`，删除旧容器后用同一命令重新创建，数据卷保留。
- 镜像约 7 MB（scratch + 静态二进制），支持 amd64 / arm64。
- 数据也可以放在宿主机目录：把 `-v vpsmeow-data:/data` 换成 `-v /opt/vpsmeow:/data`。容器默认以 root 运行以便写入此类目录；如需非 root，可加 `--user 1000:1000` 并让该目录属于对应用户。
- 页面本身不提供 HTTPS；需要公网访问时建议放在反向代理后面，或只监听 `127.0.0.1` 再通过 SSH 隧道访问。
- 忘记密码：`docker stop vpsmeow && docker run --rm -v vpsmeow-data:/data ghcr.io/hyrchen/vpsmeow:latest -reset-auth && docker start vpsmeow`，再次访问会进入初始化页，其他数据保留。
- 登录保护：同一来源 IP 前 5 次输错不锁定，第 6 次起锁定，从 1 分钟起逐次加倍，最长 1 小时。锁定记录只在内存里，`docker restart vpsmeow` 可立即解除。放在反向代理后面时所有访问共用代理的 IP，别人输错也会锁住你，这种情况建议在代理层再加一层访问限制。

## 🧠 规则说明

- **文章规则的条件**：关键词、组合词、正则、作者、版块之间是“或”关系；规则里的屏蔽词与“只看这些版块”可否决这条规则的命中，不影响其他规则。勾选“全部接收”时跳过条件，仍受屏蔽词约束。
- **补货规则**：任一启用的规则覆盖到的套餐补货时推送；售罄默认不推送，在规则里开启“售罄也推送”。整家选中的商家会自动包含之后新增的套餐。目录刷新时，规则涉及的商家（整家或其中几款）上架新套餐，且规则开启了“新上架也推送”（新建默认开启）时推送；StockPing 新收录商家时，按补货设置里的“有新商家时推送”决定（默认开启）。两类都记入补货历史，推送失败会重试。补货监控总开关、冷却与时效在补货规则页底部的“补货设置”里；冷却与时效默认关闭（0），可一键恢复默认。
- **请求量**：商家与套餐目录每 30 分钟各请求一次（约 70KB，缓存在数据库，重启不重新拉取，补货监控停用时也照常预取，供新建规则时选择）；事件接口只在有启用的补货规则时才请求，且只带相关商家。规则变化立即生效，新加入的商家不回放历史。
- **数据保留**：默认文章与简报 30 天、补货历史 7 天，分别在来源设置、简报设置、补货设置里修改（0 为永久）。历史列表支持分页、单条删除、多选删除和删除筛选结果；文章与补货的删除只是从列表隐藏，记录仍用于去重和冷却判断，到期随清理一起删除，避免同一篇文章被重新处理或重复推送。

## 👨‍💻 本地开发

需要 Go 1.27+。

```bash
go test ./...
go run ./cmd/vpsmeow -addr 127.0.0.1:8080 -data ./data
```

```text
cmd/vpsmeow/        入口
internal/
  config/           配置模型与校验（存于 SQLite）
  store/            SQLite 持久化（modernc.org/sqlite，纯 Go）
  source/           NodeSeek / MeowVPS RSS、gwvps WordPress API、StockPing 客户端
  filter/           文章规则集与库存条件
  ai/               OpenAI 兼容接口（生成简报）
  notify/           MeoW 推送
  app/              采集调度、去重、推送重试、告警、SSE 广播
  web/              登录、页面（html/template + htmx + Basecoat）、SSE
    ui/             样式源文件（Tailwind CSS v4 + Basecoat），生成 static/app.css
```

修改 `internal/web/ui/` 或模板里的 class 后，用 [Tailwind 独立版 CLI](https://github.com/tailwindlabs/tailwindcss/releases)（无需 Node）重新生成样式：

```bash
tailwindcss -i internal/web/ui/app.css -o internal/web/static/app.css --minify
```

## 📄 许可证

[GPL-3.0](./LICENSE)
