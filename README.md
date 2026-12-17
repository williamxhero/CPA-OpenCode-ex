# CPA-OpenCode-ex

<img align="right" src="./ex-badge.svg" alt="EX fork" width="76" />

基于 [opencode-go-cliproxyapi](https://github.com/massiveits/opencode-go-cliproxyapi) 的 OpenCode Go 凭证插件。Chat Completions、Messages 和 Responses 共用一个 `opencode-go` 提供商。你可以用同一组密钥调用不同协议的模型，分别查看每把密钥的滚动、周和月额度。

[上游使用说明（英文）](README-source.md) · [插件配置](internal/config/config.go) · [兼容性检查](docs/fork/REQUIREMENTS.md)

## 长请求与内部流式聚合

支持能力协商的 [CPA-Core-ex](https://github.com/williamxhero/CPA-Core-ex) 默认自动选择内部流式。插件选定模型、端点和协议后，先检查原始请求和转换结果，再向 Core 查询本次发送方式。对兼容的非流式 Chat 请求，插件按目录选定的 Responses、Chat Completions 和 Messages 协议接收事件，最后返回一份 JSON。新模型不需要逐个加入名单。

客户端使用 `stream: true` 时仍逐段接收原生流。托管工具、多模态和无法无损还原的请求沿用原路径。只有 Core 可以根据明确的上游拒绝证据、重放安全性和剩余预算决定是否改走原路径，插件不会自行补发。

旧配置仍可在 `plugins.configs.cpa-credential-opencode` 下限制聚合范围。例如

```yaml
aggregate-chat-models: [grok-4.7, kimi-k3.1-pro, minimax-m4]
request-timeout: 5m
```

- 删除 `aggregate-chat-models` 即交给 Core 自动选择。显式列表只允许其中的上游模型 ID，`[]` 关闭此插件的内部聚合。全局关闭或人工排除始终优先。
- 旧宿主没有能力协商时，仅处理明确列入名单的兼容请求。未配置名单、名单为空或新宿主协商失败时，保持原请求的传输方式。

原生流和内部聚合使用 Core 选定的空闲窗口。未设置全局窗口时沿用插件的 `request-timeout`，默认 5 分钟。新增推理、摘要、正文或工具参数片段会重新计时，心跳和状态通知不会。原生非流式上游在完整响应前无法报告进度。调用方取消或整笔截止优先。

构建时在临时 modfile 中将 `github.com/router-for-me/CLIProxyAPI/v8` 替换为同工作区含 `sdk/chatstream` 协商接口的 Core。


## 使用本库的改进

1. 在兼容的 [CPA-Core-ex](https://github.com/williamxhero/CPA-Core-ex) 中加载 `cpa-credential-opencode`。在 [CPA-Manager-Plus-ex](https://github.com/williamxhero/CPA-Manager-Plus-ex) 的「添加凭证」中选择 OpenCode Go，给不同用途的密钥分别设置别名。
2. 在「额度接入」选择具体凭证，点击「刷新额度」。检查滚动、周、月三个窗口和重置时间。推理与额度查询优先使用这条凭证的 `base_url`，没有单独指定时再使用插件配置的 `base-url`。
3. 客户端使用目录中发布的模型 ID 发起请求。若模型缺失，先查看目录刷新日志里的模型名和排除原因，再检查协议开关或路由覆盖。

默认服务地址为 `https://opencode.ai/inference/go/v1`。显式设置的旧地址仍会生效。排查地址不一致时，先检查凭证本身，再检查全局配置。凭证地址无效时插件会在发送前拒绝请求。

## 相对上游的主要改进

### 一次 429 会影响哪些密钥？

| 上游返回 | 插件如何处理 |
| --- | --- |
| 429 且明确指出 OpenCode Go 的滚动、周或月额度耗尽 | 仅将本次选用的凭证标记为额度耗尽。重置提示缺失或无效时不推测恢复时间，其他密钥仍可参与调度。 |
| 普通 429 | 保留常规限流处理，不推断整把密钥的订阅额度已经耗尽。 |
| 首字节前收到 408、500、502、503、504 或 520–526 | 将有效的 `Retry-After` 秒数或未来 HTTP 日期转换为 `retry_after_seconds` 交给 Core，由 Core 决定等待或换号。 |

例如，503 携带 `Retry-After: 60` 时，插件会传递 60 秒。配合默认换号阈值为 30 秒的新版 Core，若有另一把可立即使用的密钥，请求就能先走备用密钥。额度型 429 仍使用自己的窗口重置提示。

### 上游目录里有模型，客户端为什么看不到？

[模型目录](internal/catalog) 先应用用户在 `route-overrides` 中指定的路由，再读取目录里的 `api` 提示，缺少提示时按已知模型族选择协议。没有可用路由的模型会被排除，刷新日志会列出原因。需要指定独立目录时使用 `catalog-url`，要限制协议时检查 `protocols`。

### 多把密钥如何区分？

- 相同密钥和服务地址重复添加时返回 `409`。别名优先展示，没有别名时显示掩码，自动生成的文件名不含密钥片段。
- 兼容旧面板的 `OpenCode Go Quota` 页面复用原生额度查询。调用 `POST /v0/management/plugins/cpa-credential-opencode/quota-usage` 时，先用 `{}` 列出卡片，再用 `{"key_id":"<卡片 ID>"}` 查询选中卡片。未知 ID 返回 `404`，上游额度查询失败返回 `502`。
- 独立构建时，插件与宿主应使用兼容的 SDK。统一发布使用 [Manager 内的 OpenCode Go 模块](https://github.com/williamxhero/CPA-Manager-Plus-ex/tree/main/providers/opencode-go)，需核对该模块实际包含的版本。

<details>
<summary>功能记录与相关议题</summary>

- 瞬时错误等待提示 · [解析与转发规则](internal/plugin/executor.go)
- 动态模型目录 · [#2](https://github.com/williamxhero/CPA-OpenCode-ex/issues/2)

</details>
