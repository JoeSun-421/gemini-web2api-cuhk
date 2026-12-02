# 本机维护

需要 Go 1.26.8+（编译时）、Google Chrome、Pi 和 Python 3.9+。
安装步骤见 [README](../README.md)。Python 只使用标准库，服务本身是 Go 程序。

## 常用命令

`install` 会在 `~/.local/bin/cuhk-gemini` 生成全局命令（也可单独执行 `python3 scripts/cuhk-local.py install-cli`）：

```sh
cuhk-gemini           # 一键自检网关 -> 检查/等待学校 SSO 登录 -> 同步 1M 模型 -> 启动 Pi
cuhk-gemini status    # 查看网关与学校 SSO 状态
cuhk-gemini login     # 打开专用 Chrome 登录
cuhk-gemini models    # 查看可用模型
cuhk-gemini sync      # 同步模型到 Pi (1M context)
cuhk-gemini restart   # 重启服务
cuhk-gemini stop      # 停止服务
```

或直接调用脚本：

```sh
python3 scripts/cuhk-local.py start
python3 scripts/cuhk-local.py status
python3 scripts/cuhk-local.py models
python3 scripts/cuhk-local.py sync-models --context-window 1000000
python3 scripts/cuhk-local.py login
python3 scripts/cuhk-local.py stop
```

`status` 的 `browser.ready=true` 才代表学校登录已就绪。
登录入口使用 [CUHK 官方公布](https://help.edtech.cuhk.edu.hk/docs/ai-services-for-teaching-and-learning)
的 `cuhklogin/cuhksts`；不要手动猜身份提供商。

## Pi 与会话

```sh
pi --provider cuhk-web --model cuhk-gemini-4-neon --thinking high
```

`/model` 重新加载模型列表，`Shift+Tab` 切换 Thinking 档位。
模型来自账号真实菜单；显式选择失败会报错，不回退到 Auto。

安装会开启 Pi 的 session-affinity headers：一个 Pi session ID 绑定一个 Google 会话。
第一轮发送完整上下文，之后只发送新增消息和工具结果。相同请求的重试复用上次结果。
会话链接和上下文游标保存在 `.local/sessions/`，服务重启后按原链接恢复；最多保留八个活动标签页。
Pi 新建 session 才创建新的 Google 会话；修改或压缩历史会在原会话发送上下文检查点。
压缩 Pi 历史不会删除 Google 已保存的旧消息。

其他 OpenAI 客户端可发送 `session_id` header 或 JSON 字段；不带 ID 的请求保持独立。
Pi 的 `cacheRetention=none` 会关闭其原生 session headers，使用会话复用时应保留默认缓存设置。

## Thinking 与容量

Thinking 档位使用 Google 原生的 `generationSpec.thinkingConfig.thinkingLevel`，
不是提示词模拟。门户接受 `LOW / MEDIUM / HIGH`；实测拒绝 `XHIGH`，因此 Pi 不提供该档位。
省略档位保留门户默认行为。Gemini 2.5 的推理预算机制尚未接入，原始思考链不对外输出。

1,000,000 是 Pi 客户端的上下文预算。代理允许 16 MiB prompt、32 MiB HTTP 请求，超时 600 秒。
实测通过约 180 万字节长输入的首、中、尾标记校验；尚未精确验证学校门户的 1M token 上限。
[Neon 官方规格](https://docs.cloud.google.com/gemini-enterprise-agent-platform/models/gemini/4-neon)
与学校网页的可用能力不同。`max_tokens`、采样参数及长解码没有可验证的网页映射。
工具调用通过结构化文本转译；SSE 发送稳定 Markdown 段落，token 用量是估算值。
当前支持文本与客户端工具结果，图片和文件输入会报错。

## 路径与隐私

`.local/` 集中存放二进制、私有配置、密钥、Chrome profile、数据库、日志、会话记录和配置备份。
该目录忽略提交；密钥、配置、会话文件为 `0600`，浏览器和会话目录为 `0700`。
仅在本机 loopback 提供服务，不导出 Cookie，不使用 consumer Gemini 匿名回退。
外部集成文件仅为 Pi 的 `models.json` 和 macOS 的 `local.pi.cuhk-gemini.plist`。
修改现有 Pi 配置前会在 `.local/backups/` 备份。

不要把真实应用 URL/CID、个人路径、密码、令牌、浏览器数据或运行记录写进源码、示例或公开日志。
移除集成时先 `stop`，再删除对应启动项和 Pi 的 `cuhk-web` provider，最后删除本项目 `.local/`。
不要清理其他 Chrome profile 或共享缓存。

## 验证

```sh
go test ./...
CUHK_TEST_CHROME='/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' \
  go test ./internal/app -run TestCUHK -count=1
```

本地测试覆盖会话增量、重试、隔离与恢复、工具协议、认证和真实 Chrome DOM。
安装后仍需验证实际学校登录、模型回复、工具往返，以及连续请求的 Google 会话链接不变。
网页更新可能改变选择器或请求结构，无法验证时返回错误。

沿用上游 MIT 许可证；Shadow DOM 提取器改编自
[lalalalahu/gemini-ent-web-proxy](https://github.com/lalalalahu/gemini-ent-web-proxy)，
版权声明保留在 `third_party/gemini-ent-web-proxy-LICENSE`。
