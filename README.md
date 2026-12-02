# CUHK Gemini → Pi

基于 [gemini-web2api-go](https://github.com/zexadev/gemini-web2api-go) 的 CUHK 网页适配器。
支持高级模型、Thinking 档位、1M 客户端上下文预算，以及一个 Pi session 对应一个 Google 会话。
学校门户目前接受 `low / medium / high`，不接受 `xhigh`；1M 实际容量仍受门户限制。

## 复制给 agent 安装

```text
请安装 https://github.com/JoeSun-421/gemini-web2api-cuhk 并接入本机 Pi。

1. 在干净的工作目录克隆仓库。检查 Go、Google Chrome、Pi 和 Python 3.9+；只补齐缺少的依赖。
2. 阅读 docs/CUHK.md，编译：go build -o .local/bin/gemini-web2api-cuhk .
3. 使用我提供的 CUHK 应用网址；如果上下文里没有，再向我索取。运行：
   python3 scripts/cuhk-local.py install --portal-url '应用网址'
   python3 scripts/cuhk-local.py start
4. 如需登录，让我在专用 Chrome 完成学校 SSO。不要索取、打印或导出密码、Cookie、令牌。
5. 确认 status 中 browser.ready=true，然后运行：
   python3 scripts/cuhk-local.py sync-models --context-window 1000000
6. 安装会自动在 ~/.local/bin/cuhk-gemini 写入全局命令（确保 ~/.local/bin 在 PATH 中）。
   直接用 cuhk-gemini（或从真实模型列表选择 Neon，用 --thinking high 启动 Pi）。
   验证工具调用，以及同一 Pi session 连续两轮沿用同一个 Google 会话。
7. 私有网址、应用 ID、个人路径、密钥、浏览器资料及运行文件只放在忽略提交的 .local/。
   不要写进 README、示例配置、提交或公开日志。清理临时安装文件，保留现有 Pi 配置。

完成后告诉我启动命令和验证结果；不要输出任何凭据。
```

```sh
cuhk-gemini
# 等价于自动检查服务/登录/同步模型后执行：
pi --provider cuhk-web --model cuhk-gemini-4-neon --thinking high
```

Pi 内用 `/model` 选模型、`Shift+Tab` 切换 Thinking。[维护说明](docs/CUHK.md)。
沿用上游 MIT 许可；提取器来源及许可见 [third_party](third_party/)。
