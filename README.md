<div align="center">
  <img src="internal/web/static/favicon.svg" alt="VPSMeoW Logo" width="120" />
  <h1>VPSMeoW</h1>
  <p>监控 VPS 补货、NodeSeek 论坛新帖与博主文章，筛选后推送到 MeoW，并由 AI 定时生成简报</p>
</div>

<p align="center">
  <img src="https://img.shields.io/badge/Go-1.27-00ADD8?style=flat-square&amp;logo=go&amp;logoColor=white" alt="Go 1.27" />
  <img src="https://img.shields.io/badge/SQLite-3-003B57?style=flat-square&amp;logo=sqlite&amp;logoColor=white" alt="SQLite 3" />
  <img src="https://img.shields.io/badge/htmx-2-3366CC?style=flat-square&amp;logo=htmx&amp;logoColor=white" alt="htmx 2" />
  <img src="https://img.shields.io/badge/Tailwind_CSS-4-06B6D4?style=flat-square&amp;logo=tailwindcss&amp;logoColor=white" alt="Tailwind CSS 4" />
  <img src="https://img.shields.io/badge/Docker-amd64%20%7C%20arm64-2496ED?style=flat-square&amp;logo=docker&amp;logoColor=white" alt="Docker amd64 | arm64" />
</p>

<p align="center">
  <a href="https://github.com/hyrchen/VPSMeoW/releases"><img src="https://img.shields.io/github/v/release/hyrchen/VPSMeoW?label=Release&amp;color=3b82f6" alt="Release" /></a>
  <a href="https://github.com/hyrchen/VPSMeoW/blob/main/LICENSE"><img src="https://img.shields.io/github/license/hyrchen/VPSMeoW?color=10b981" alt="License" /></a>
  <a href="https://github.com/hyrchen/VPSMeoW/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/hyrchen/VPSMeoW/ci.yml?branch=main&amp;label=CI" alt="CI" /></a>
</p>

---

## ✨ 为什么做这个项目

好价 VPS 往往几分钟内就会售罄，消息又散落在补货站、论坛和测评博客里。逐个刷新既费时间又容易错过，单纯订阅关键词又会被大量无关帖子淹没。VPSMeoW 把这些渠道汇总到一个自托管的看板，用规则决定哪些消息即时推送到手机，再让 AI 定时挑出真正值得买的机器。

- 蹲守某家商家或某几款套餐的补货，有货立即收到通知
- 跟踪 NodeSeek 上的优惠帖和 MeowVPS 等博客的新文章
- 每天早晚各看一份简报，30 秒内判断有没有值得出手的机器

## 📸 截图预览

![VPSMeoW 总览页](assets/screenshot.png)

## 🚀 核心能力

- 补货监控：对接 StockPing，按商家或单款套餐推送补货、售罄、新上架与同一套餐的改价，支持冷却和过期事件过滤
- 交易所监控：把 DataWave 交易所的二手挂单当成一家商家的套餐一起盯，新挂单、挂单改价同样进补货历史并推送，不需要单独页面
- 文章规则：覆盖 NodeSeek、MeowVPS 博客和国外VPS测评，支持关键词、组合词、正则、作者、版块与屏蔽词
- AI 简报：按设定时间把命中的文章和补货事件交给 OpenAI 兼容接口生成简报，并按你设置的规则决定详略——开了单条推送的渠道展开写，只进简报的渠道做概括，新品测评这类没有好价的内容也会单独体现
- MeoW 推送：按来源分类推送，同一商家的批量补货自动合并，失败自动重试
- 前端看板：总览、文章、补货、简报四个页面，新内容通过 SSE 实时出现，手机、平板与桌面自适应
- 主题切换：深浅色切换是液体揭示动画——新主题从切换按钮流出、落到底部积成波浪并涨满视口后才提交，液体经过哪里就切换到哪里；系统要求减少动态效果时直接切换
- 自检告警：启动和定时推送各来源状态，来源持续失败时告警，恢复后通知

## ⚡ 快速开始

### 📋 前置要求

- 可运行 Docker 的 Linux 服务器（amd64 或 arm64）
- MeoW App 账号，用于接收推送
- 可选：OpenAI 兼容接口的 API Key（如 DeepSeek），用于生成简报

### 📦 安装与运行

#### 🐳 Docker 部署

```bash
docker run -d --name vpsmeow -p 8080:8080 -v vpsmeow-data:/data --restart unless-stopped ghcr.io/hyrchen/vpsmeow:latest
```

也可以使用 Docker Compose：根目录已提供 `compose.yaml`，执行以下命令即可启动：

```bash
docker compose up -d
```

容器起来后打开 `http://服务器IP:8080`，会直接进入初始化页：填入初始化令牌、用户名和密码即可创建管理员账号并进入看板。令牌打印在容器启动日志里：

```bash
docker logs vpsmeow 2>&1 | grep setup_token
```

容器名按你启动时的 `--name` 或 compose 里的 `container_name`，本文与 `compose.yaml` 用的都是 `vpsmeow`；如果你自己改了名，把命令里的 `vpsmeow` 换成你的容器名。令牌每次启动重新生成，账号创建后不再需要。全部配置保存在 `/data/vpsmeow.db`（敏感项的加密密钥在同目录的 `secret.key`），无需任何环境变量。

## 📖 使用说明

新安装不预置任何规则，文章规则和补货规则都是空的：没有文章规则就什么都不会命中，没有补货规则就不会去轮询 StockPing 的事件接口（总览的接口状态会显示“未配置启用的补货规则”）。两块都从页面上的“新建规则”开始。

### 🔔 配置推送与 AI

1. 点击右上角账号菜单，打开“推送设置”，填写 MeoW 昵称并发送测试推送。
2. 进入“简报 → 接口与生成设置”，填写 AI 接口地址、模型和 API Key，开启定时简报并设置生成时间。提示词可以按自己的习惯改，清空保存会恢复默认。

### 📦 添加补货规则

在“补货”页新建规则，选择整家商家，或展开商家只勾选其中几款套餐。可按需开启“售罄也推送”“新上架也推送”和“价格变动也推送”。页面底部的“补货设置”可调整总开关、冷却、时效、保存天数，以及 DataWave 交易所监控（开关、令牌、刷新间隔）。启用的补货规则同时决定是否轮询 StockPing，并会作为“盯着的机器”写进简报的关注侧重。

交易所令牌就是登录 datawave.sh 后浏览器 Cookie 里的 `DataWave_token`：勾选“监控 DataWave 交易所”后填入即可，规则选择器里随后会出现“DataWave 交易所”这家商家。

### 📰 调整文章规则

在“文章”页编辑规则：选择作用的来源，填写条件，并决定是否单条推送。命中的文章都会进入历史和简报；未开启单条推送的规则只用于简报。是否单条推送同时决定简报里的详略：会推送到手机的规则属于你重点关注的渠道，简报里会展开写。

规则名称留空会按来源自动命名（如“NodeSeek 规则”），改来源后自动跟着变；自己填的名称保持不变。

## 🧠 功能细节

### 📚 数据来源

- StockPing：商家与套餐目录每 30 分钟预取一次并缓存；启用补货规则涉及的商家另外每 5 分钟按商家过滤快刷一次产品列表，新上架与改价最迟 5 分钟发现。事件接口只在有启用的补货规则时长轮询，且只请求相关商家，一条规则都没有时完全不请求。
- DataWave 交易所：datawave.sh 的用户间二手挂单市场，接口需要登录令牌（`DataWave_token`），默认每 3 分钟拉一次在售挂单。挂单在目录里就是“DataWave 交易所”这家商家的套餐，因此和补货共用规则、历史和推送，没有单独的页面。首次接入只建立目录与价格基线，不会把当时在售的挂单都当成新上架推一遍。
- NodeSeek 与 MeowVPS 博客：通过 RSS 获取。
- 国外VPS测评：通过 WordPress REST API 获取，默认只用于历史和简报，不单条推送。

### 🎯 规则语义

- 默认规则：新安装不预置任何规则；已有规则以保存的内容为准，删空后不会再被默认值补回来。
- 文章规则：关键词、组合词、正则、作者、版块之间是“或”关系；屏蔽词与“只看这些版块”只否决当前规则的命中。勾选“全部接收”时跳过正向条件。
- 补货规则：任一启用规则覆盖到的套餐补货时推送；售罄仅在覆盖它的规则开启“售罄也推送”时推送。整家选中的商家会自动包含之后新增的套餐。
- 价格变动：同一套餐改价会记入补货历史（原价 → 现价与幅度），规则开启“价格变动也推送”时才推送到手机，默认关闭。StockPing 没有改价事件，价格变化靠本地目录快照前后对比得出，因此只在金额、币种与计费周期都一致时才算改价——月付改年付这类换周期不会误报成涨价。
- 交易所挂单：在规则里选“DataWave 交易所”这家商家即可，新挂单按“新上架”、挂单改价按“价格变动”、挂单被买走或撤单按“售罄”处理（接口只给在售列表，买走与撤单区分不了），推送分别看规则里对应的开关。挂单价是买断价，续费价、到期时间与卖家写在配置说明里。每轮必须把全部分页取全才更新，取不全就跳过这一轮，避免把没取到的挂单误报成售罄。
- 新商家：StockPing 收录新商家时，按补货设置中的“有新商家时推送”决定是否通知。

### 📰 简报生成

- 定时简报取“上次定时简报以来”的命中内容，停机较久后最多回溯 48 小时；没有新内容时跳过，不调用 AI。
- 文章与补货的素材上限分开设置，超出时保留最新内容并注明省略数量；同标题帖子会合并。
- 生成时按你当前启用的规则追加一段“用户关注侧重”作为系统提示词的补充：开了单条推送的渠道要求展开写，只进简报的渠道做概括，补货规则对应的机器按挑选标准处理。简报设置页会直接预览这段内容，改规则或改推送开关后下次生成自动生效。
- 每份简报保存交给 AI 的素材原文、模型、token 用量与耗时；“立即生成”可临时选择时间范围和条数，不影响定时区间，默认不推送，也可以勾选生成完直接推送到 MeoW。
- 生成失败在 1、5、15 分钟后重试，仍失败时推送系统通知；推送失败的简报每 5 分钟补推一次。

### 🛡️ 可靠性与安全

- 首次启动只建立基线，不推送历史内容；超过 24 小时的“新”文章直接记为基线。
- 来源连续失败 3 次且持续 10 分钟以上才告警；StockPing 断线后按游标续传。
- 交易所令牌失效时，总览的接口状态会显示认证失败并给出提示，按告警规则通知；持续轮询会自动续期，只有服务停超过闲置时限才需要重新填令牌。
- 同一 IP 前 5 次登录失败不锁定，之后从 1 分钟起逐次加倍锁定，最长 1 小时；锁定记录只在内存中，重启容器即解除。
- 页面本身不提供 HTTPS，公网访问建议放在反向代理后，或只监听 `127.0.0.1` 并通过 SSH 隧道访问。
- AI API Key 与交易所令牌用 AES-256-GCM 加密后存进数据库，密钥是数据目录里自动生成的 `secret.key`；页面不回显已保存的值，留空表示不修改。只拷走数据库看不到明文；`secret.key` 丢失后需要重新填写这两项，备份时请连同它一起备份。
- 记录事件与发送推送是分开的：监控循环只把要推送的事件写成“待推送”，由单独的推送协程发送与重试，MeoW 变慢或不可用不会拖住补货监控。

### 🗑️ 数据保留

文章与简报默认保存 30 天，补货历史默认保存 7 天，0 为永久保存。文章与补货的删除只从列表隐藏，记录仍用于去重和冷却判断，到期后随清理一起删除。

## 🧱 技术栈

- Go：后端服务、采集调度与推送，编译为单个静态二进制
- SQLite（modernc.org/sqlite）：纯 Go 实现的嵌入式数据库，保存配置与全部历史
- html/template + htmx：服务端渲染页面与局部刷新，SSE 推送实时更新
- Tailwind CSS v4 + Basecoat：界面样式与组件
- Docker：scratch 基础镜像，支持 amd64 与 arm64

## 🗂️ 项目结构

```text
VPSMeoW/
├── assets/           # MeoW 推送图标、生成脚本与 README 截图
├── cmd/vpsmeow/       # 程序入口
├── internal/
│   ├── ai/            # OpenAI 兼容接口客户端
│   ├── app/           # 采集调度、去重、推送重试、告警、简报与 SSE 广播
│   ├── config/        # 配置模型、默认值与校验
│   ├── filter/        # 文章规则与补货规则匹配
│   ├── notify/        # MeoW 推送
│   ├── secret/        # 敏感配置加密（AES-256-GCM）
│   ├── source/        # RSS、WordPress、StockPing 与 DataWave 交易所客户端
│   ├── store/         # SQLite 持久化
│   └── web/           # 登录、页面模板、静态资源（含主题切换脚本）与样式源文件
├── compose.yaml       # Docker Compose 部署配置
└── Dockerfile         # 多架构镜像构建
```

## 👨‍💻 本地开发

### 🧰 环境

- Go：1.27 及以上
- Tailwind CSS 独立版 CLI：v4，仅修改样式或模板 class 时需要

### 🧪 测试与运行

```bash
go test ./...
go run ./cmd/vpsmeow -addr 127.0.0.1:8080 -data ./data
```

### 🎨 生成样式

```bash
tailwindcss -i internal/web/ui/app.css -o internal/web/static/app.css --minify
```

### 🐳 构建镜像

```bash
docker build -t vpsmeow:local .
```

`VERSION` 由 CD 按 Release 标签传入，本地构建默认是 `dev`；想让它显示具体版本就加 `--build-arg VERSION=x.y.z`。

## 🔐 安全报告

如果发现安全问题，请不要公开披露细节。请优先参考仓库中的 [SECURITY.md](./SECURITY.md) 提交安全报告。

## 📄 许可证

本项目基于 [GPL-3.0](./LICENSE) 开源。

<div align="center">
  <sub>Built with ❤️ by Sunny</sub>
</div>
