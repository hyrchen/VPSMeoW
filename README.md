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
| [StockPing](https://stockping.meowvps.com/) 补货 | 目录每 30 分钟拉取一次；事件只对订阅/关注涉及的商家长轮询 | 订阅商家全店或关注单个套餐；冷却防刷屏；不经过 AI |
| [NodeSeek](https://www.nodeseek.com/) | RSS | 规则集筛选（关键词 / 组合词 / 正则 / 作者 / 版块 / 屏蔽词），命中即推送 |
| [MeowVPS 博客](https://meowvps.com/) | RSS | 全部接收并推送 |
| [国外VPS测评](https://www.gwvpsceping.com/) | WordPress REST API | 全部接收，默认不单条推送、只进简报（广告较多） |

- **定时简报**（默认关闭）：开启后每天在设定的时间（默认 09:00、21:00）把上次简报以来命中的文章和补货事件交给 AI，按可自定义的提示词整理成一段文字，推送到 MeoW 并保存在“简报”页。没有新内容时跳过，不调用 AI。生成失败会在 1、5、15 分钟后重试，仍失败则推送一条系统通知（受设置里的失败告警开关控制）；推送失败的简报每 5 分钟补推一次。素材超过上限时保留最新的，并在素材里注明省略了多少。兼容 OpenAI Chat Completions 接口（DeepSeek、OpenAI 等）。
- **单条推送**：每个文章来源可单独开关；关闭后命中内容只进入信息流和简报。
- **MeoW 推送**：按“补货 / NodeSeek / MeowVPS / 国外VPS测评 / 简报 / 系统”六类分类（App 内可筛选），每类有独立图标。标题直接给出结论，不写时间和链接（点击通知即跳转原文或购买页）；补货通知的正文带配置和价格；同一商家一次补货 3 个以上套餐合并成一条。
- **启动与自检**：启动时推送各来源状态，之后默认每 24 小时自检一次，并提示 GitHub 上的新版本。
- **前端看板**：只有四页。总览（今日数据 + 各来源运行状态 + 简报）、信息流（新文章实时出现）、补货（商家卡片墙，点进商家看全部套餐并单独关注）、设置。运行日志不在网页上显示，用 `docker logs vpsmeow` 查看。
- **可靠性**：首次启动只建立基线不刷历史；推送失败自动重试；来源连续失败告警、恢复通知；StockPing 断点续传，过期事件只记录不推送。

## 🚀 部署

只支持 Docker，一行命令：

```bash
docker run -d --name vpsmeow --restart unless-stopped -p 8080:8080 -v vpsmeow-data:/data ghcr.io/hyrchen/vpsmeow:latest
```

打开 `http://服务器IP:8080`，首次访问会要求创建管理员账号。创建时需要填写初始化令牌，它在启动时打印在日志里（每次启动重新生成，账号创建后不再需要）：

```bash
docker logs vpsmeow 2>&1 | grep setup_token
```

之后在“设置”页填写 MeoW 昵称和 AI 接口即可。不需要任何环境变量，全部配置保存在 `/data/vpsmeow.db`。

- 更新：`docker pull ghcr.io/hyrchen/vpsmeow:latest`，删除旧容器后用同一命令重新创建，数据卷保留。
- 镜像约 7 MB（scratch + 静态二进制），支持 amd64 / arm64。
- 数据也可以放在宿主机目录：把 `-v vpsmeow-data:/data` 换成 `-v /opt/vpsmeow:/data`。容器默认以 root 运行以便写入此类目录；如需非 root，可加 `--user 1000:1000` 并让该目录属于对应用户。
- 页面本身不提供 HTTPS；需要公网访问时建议放在反向代理后面，或只监听 `127.0.0.1` 再通过 SSH 隧道访问。
- 忘记密码：`docker stop vpsmeow && docker run --rm -v vpsmeow-data:/data ghcr.io/hyrchen/vpsmeow:latest -reset-auth && docker start vpsmeow`，再次访问会进入初始化页，其他数据保留。
- 登录保护：同一来源 IP 前 5 次输错不锁定，第 6 次起锁定，从 1 分钟起逐次加倍，最长 1 小时。锁定记录只在内存里，`docker restart vpsmeow` 可立即解除。放在反向代理后面时所有访问共用代理的 IP，别人输错也会锁住你，这种情况建议在代理层再加一层访问限制。

## 🧠 规则说明

- **规则集**（NodeSeek 等文章来源）：关键词、组合词、正则、作者、版块推送之间是“或”关系；版块过滤与屏蔽词可否决所有命中。勾选“全部接收”时跳过正向规则，仍受屏蔽词约束。
- **补货推送**：订阅商家的任一套餐补货、或单独关注的套餐补货时推送；售罄默认不推送，可在设置里开启。
- **请求量**：商家与产品目录每 30 分钟各请求一次（约 70KB，缓存在数据库，重启不重新拉取）；事件接口只在有订阅或关注时才请求，且只带相关商家。订阅变化立即生效，新订阅的商家不回放历史。
- **数据保留**：文章与简报 30 天，库存事件 7 天（用于冷却判断和简报素材）。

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
  web/              登录、页面（html/template + htmx + Pico.css）、SSE
```

## 📄 许可证

[GPL-3.0](./LICENSE)
