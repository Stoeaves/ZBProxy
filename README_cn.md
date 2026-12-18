# ZBProxy
[![FOSSA Status](https://app.fossa.com/api/projects/git%2Bgithub.com%2Flayou233%2FZBProxy.svg?type=small)](https://app.fossa.com/projects/git%2Bgithub.com%2Flayou233%2FZBProxy?ref=badge_small)
[![Go Reference](https://pkg.go.dev/badge/github.com/layou233/zbproxy/v3.svg)](https://pkg.go.dev/github.com/layou233/zbproxy/v3)
[![Go Report Card](https://goreportcard.com/badge/github.com/layou233/zbproxy/v3)](https://goreportcard.com/report/github.com/layou233/zbproxy/v3)

[**English**](README.md) | **简体中文**

🚀 一个简单、快速、高性能的多用途 TCP 中继，主要为搭建 Hypixel 加速 IP 而开发。

一键搭建Minecraft加速IP软件，作者[B站@贴吧蜡油](https://space.bilibili.com/404017926 "点我前往空间")。

## Feature Highlights

- [x] ☝ 一键部署
- [x] 📋 高可自定义的配置
- [x] 🔌 在 Linux 上使用 `splice(2)` 进行零拷贝转发, 以及其它两种转发模式
- [x] 👮 在 IP 和 Minecraft 玩家名 上启用黑/白名单 (访问控制)
- [x] 🔄 配置文件热重载 列表 和 Minecraft MOTD
- [x] 📦 定制的轻量高性能 Minecraft 网络协议框架
- [x] 💻 干净且多彩的日志输出，易于跟踪每一个连接
- [x] 🔮 多平台和 CPU 架构支持
- 以及更多...

#### **[加入 Telegram 群](https://t.me/launium)** 
#### **[文档 (开发中)](https://launium.com/doc/ZBProxy)**

## 本程序可以做什么？
在大多数情况下，你可以使用Nginx的```proxy_pass```来中转Minecraft数据。 
完整代码如下:
```
stream {
    server {
        listen 25565;
        proxy_pass TARGET_SERVER_ADDRESS;
    }
}
```
但从2020年开始，Hypixel会验证玩家的登录地址.
如果你没有从Hypixel官方地址```mc.hypixel.net:25565```登录, 你将无法加入游戏.
最初的方法是通过修改```hosts```文件来欺骗服务器.  
但这对于很多玩家来说太复杂了. 
我们研究了它的工作原理, 在技术层面通过修改客户端发送的数据, 成功地绕过了检测.
这项研究的成果就是你现在看到的 ZBProxy.  
对于玩家来说,**直接**输入代理服务器地址便可以加入游戏.

**在最新版本，你甚至可以修改加速IP的图标和MOTD**

## 它安全吗?
完全不需要担心隐私问题，我们的代码是完全开源的，所以你可以自由检查是否有后门。

## 如何使用？
完整的文档已迁移至
https://launium.com/doc/ZBProxy

### 订阅接口令牌配置

当 `Minecraft.NameAccess.Mode` 为 `search` 时，ZBProxy 会在每次登录时调用订阅接口校验玩家身份，该接口需要 Bearer 令牌。令牌**不会编进二进制，也不会出现在发布包中**，请在部署时注入；环境变量 `UUID_SYSTEM_TOKEN` 优先于配置文件里的 `NameAccess.APIToken`：

```bash
UUID_SYSTEM_TOKEN="你的令牌" ./zbproxy
```

| 部署方式 | 注入方法 |
|---|---|
| systemd | `EnvironmentFile=/etc/zbproxy/zbproxy.env`（文件权限 `600`） |
| Docker | `docker run -e UUID_SYSTEM_TOKEN=...` 或 `--env-file` |
| Windows | 设置系统/用户环境变量，或使用 `NameAccess.APIToken` |

使用配置文件时，请确保该文件只有服务账户可读，并且不要提交到仓库。如果令牌曾经提交进 git 或出现在发布包中，请到服务端轮换。两种方式都没配置时，玩家登录会被拒绝，日志会提示缺少令牌。

### 套餐流量与带宽限制

订阅接口（`POST /api/v1/internal/uuid-system`）会在 `data.limits` 里返回当前生效套餐的限制。`NameAccess.PlanId` 可选：填写后请求会带上该 `planId`，只允许该套餐的玩家进入（适合每个套餐对应不同后端服务器的部署）；留空则由 API 按玩家 UUID 动态解析当前生效套餐：

```json
{
  "bandwidthMbps": 10,
  "trafficLimitBytes": 8053063680,
  "trafficUsedBytes": 1073741824,
  "cycleResetAt": 1767225600000
}
```

- 字段为 `0` 表示该项不限；流量周期为 30 天，由 API 计算并返回本期已用量与重置时间。
- 流量按**上行 + 下行合计**计数，并按 UUID 在同一 ZBProxy 进程内的所有连接间共享。
- 带宽限制通过按账号共享的令牌桶实现，`bandwidthMbps` 对上、下行合计生效。
- 套餐内流量用尽时，当前连接不会立刻断开，而是被限速到 `TrafficControl.OverQuotaBytesPerSec`（默认 `8192`，即 64 kbps）；玩家再次进入会在登录阶段被拒绝并提示流量已用尽。
- 使用量每 `TrafficControl.ReportIntervalSeconds`（默认 `60` 秒）以及断开连接时上报到 `POST /api/v1/internal/plan-usage`，请求体为 `{"uuid":"...","planId":"...","deltaBytes":123}`；上报失败会留到下一次重试。

```json
"Minecraft": {
  "NameAccess": {
    "Mode": "search",
    "SearchParam": "planId",
    "PlanId": "你的套餐ID"
  },
  "TrafficControl": {
    "OverQuotaBytesPerSec": 8192,
    "ReportIntervalSeconds": 60,
    "QuotaExceededMessage": "您的套餐流量已用尽"
  }
}
```

`TrafficControl` 整体可省略，三个字段都有上述默认值。`NameAccess.PlanId` 可选：填写后此出站只放行该套餐（`SearchParam` 仍需保持 `"planId"` 以启用订阅校验）；留空则按玩家 UUID 动态解析，适用于一条线路服务所有套餐的场景。

## 鸣谢
[![JetBrains logo.](https://resources.jetbrains.com/storage/products/company/brand/logos/jetbrains.svg)](https://jb.gg/OpenSource)  
使用 JetBrains IDE 开发。

## 许可证
[![FOSSA Status](https://app.fossa.com/api/projects/git%2Bgithub.com%2Flayou233%2FZBProxy.svg?type=large)](https://app.fossa.com/projects/git%2Bgithub.com%2Flayou233%2FZBProxy?ref=badge_large)