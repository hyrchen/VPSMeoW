<div align="center">
  <img src="internal/web/static/favicon.svg" width="64" height="64" alt="">
  <h1>VPSMeoW</h1>
  <p>VPS 补货、商家公告与博主文章的个人监控看板，AI 甄别后推送到 MeoW</p>
</div>

<p align="center">
  <a href="https://github.com/hyrchen/VPSMeoW/releases"><img src="https://img.shields.io/github/v/release/hyrchen/VPSMeoW?label=Release&color=3b82f6" alt="Release"></a>
  <a href="https://github.com/hyrchen/VPSMeoW/blob/main/LICENSE"><img src="https://img.shields.io/github/license/hyrchen/VPSMeoW?color=10b981" alt="License"></a>
</p>

---

## ✨ 能做什么

VPSMeoW 是 [SeedMeow](https://github.com/hyrchen/SeedMeow) 的延续：把“盯论坛关键词”扩展成“盯 VPS 圈子里值得关注的一切”，并用 AI 过滤噪音。

| 来源 | 获取方式 | 处理 |
| --- | --- | --- |
| [StockPing](https://stockping.meowvps.com/) 补货 | 目录每 30 分钟拉取一次；事件只对订阅/关注涉及的商家长轮询 | 订阅商家全店或关注单个套餐；冷却防刷屏；不经过 AI |
| [NodeSeek](https://www.nodeseek.com/) | RSS | 规则集粗筛（关键词 / 组合词 / 正则 / 作者 / 版块 / 屏蔽词）→ AI 甄别 |
| [MeowVPS 博客](https://meowvps.com/) | RSS | 全部接收，AI 生成摘要 |
| [国外VPS测评](https://www.gwvpsceping.com/) | WordPress REST API | 全部接收，AI 甄别；默认权重低、不降级推送（广告较多） |

- **AI 甄别**：兼容 OpenAI Chat Completions 接口（DeepSeek、OpenAI 等）。每篇输出是否相关、类型、商家、一句话摘要和 0–1 价值分；`价值分 × 来源权重 ≥ 推送阈值` 才推送。
- **降级**：AI 未配置、超出每日上限或调用失败时，按来源设置降级推送，标题带〔未甄别〕。
- **前端看板**：总览、信息流、补货（商家卡片墙 + 商家详情 + 我的关注 + 补货记录）、设置、运行状态，新内容通过 SSE 实时出现。同一商家 10 分钟内的补货/售罄折叠为一组，可展开查看每个产品的最新状态。
- **可靠性**：首次启动只建立基线不刷历史；推送失败自动重试；来源连续失败告警、恢复通知；StockPing 断点续传，过期事件只记录不推送。

## 🚀 部署

只支持 Docker，一行命令：

```bash
docker run -d --name vpsmeow --restart unless-stopped -p 8080:8080 -v vpsmeow-data:/data ghcr.io/hyrchen/vpsmeow:latest
```

打开 `http://服务器IP:8080`，首次访问会要求创建管理员账号，之后在“设置”页填写 MeoW 昵称和 AI 接口即可。不需要任何环境变量，全部配置保存在 `/data/vpsmeow.db`。

- 更新：`docker pull ghcr.io/hyrchen/vpsmeow:latest`，删除旧容器后用同一命令重新创建，数据卷保留。
- 镜像约 7 MB（scratch + 静态二进制），支持 amd64 / arm64。
- 数据也可以放在宿主机目录：把 `-v vpsmeow-data:/data` 换成 `-v /opt/vpsmeow:/data`。容器默认以 root 运行以便写入此类目录；如需非 root，可加 `--user 1000:1000` 并让该目录属于对应用户。
- 页面本身不提供 HTTPS；需要公网访问时建议放在反向代理后面，或只监听 `127.0.0.1` 再通过 SSH 隧道访问。
- 忘记密码：`docker stop vpsmeow && docker run --rm -v vpsmeow-data:/data ghcr.io/hyrchen/vpsmeow:latest -reset-auth && docker start vpsmeow`，再次访问会进入初始化页，其他数据保留。

## 🧠 规则说明

- **规则集**（NodeSeek 等文章来源）：关键词、组合词、正则、作者、版块推送之间是“或”关系；版块过滤与屏蔽词可否决所有命中。勾选“全部接收”时跳过正向规则，仍受屏蔽词约束。
- **补货推送**：订阅商家的任一套餐补货、或单独关注的套餐补货时推送；售罄默认不推送，可在设置里开启。
- **请求量**：商家与产品目录每 30 分钟各请求一次（约 70KB，缓存在数据库，重启不重新拉取）；事件接口只在有订阅或关注时才请求，且只带相关商家。订阅变化立即生效，新订阅的商家不回放历史。
- **数据保留**：文章 30 天，库存事件与日志 7 天。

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
  ai/               OpenAI 兼容接口甄别
  notify/           MeoW 推送
  app/              采集调度、去重、推送重试、告警、SSE 广播
  web/              登录、页面（html/template + htmx + Pico.css）、SSE
```

## 📄 许可证

[GPL-3.0](./LICENSE)
