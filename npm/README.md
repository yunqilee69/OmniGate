# @cloudomni/omnigate

[OmniGate](https://github.com/yunqilee69/OmniGate) 的 npm 发行包 —— OpenAI 兼容的本地 AI 网关,单二进制、零外部依赖。

> ⚠️ 本包**不内嵌 Go 二进制**。安装时(`postinstall`)会从 GitHub Releases 下载对应平台的二进制,因此安装期需要联网。

## 安装

```bash
npm install -g @cloudomni/omnigate
omnigate
```

**中国大陆用户推荐**(加速安装)：

```bash
OMNIGATE_USE_CDN=1 npm install -g @cloudomni/omnigate
```

首次运行会在 `~/.omnigate/` 下自动创建数据目录(SQLite、配置、日志),浏览器打开 <http://127.0.0.1:17777/manage> 进入内嵌管理台。

## 安装时发生了什么

`postinstall` 会依次:

1. 识别操作系统与 CPU 架构
2. **双源下载**(自动回退)：
   - 默认从 **GitHub Release**(全球可用)下载
   - 失败则回退备用源(R2 CDN 或 GitHub 镜像)
   - **中国大陆用户**：设置 `OMNIGATE_USE_CDN=1` 优先走 **Cloudflare R2 CDN**(`cdn.yunke.icu`,秒级完成)
3. 下载对应平台的 `omnigate-<版本>-<os>-<arch>.tar.gz` 与 `omnigate_<版本>_checksums.txt`
4. 校验 tarball 的 sha256(不匹配或缺少条目则中止安装——fail closed)
5. 解压到 `node_modules/@cloudomni/omnigate/vendor/`
6. 为二进制添加可执行权限

## 使用

### 基本命令

```bash
omnigate                   # 后台启动服务（默认）
omnigate start             # 后台启动服务
omnigate stop              # 停止服务
omnigate restart           # 重启服务（先停止，再用相同参数启动）
omnigate status            # 查看服务状态
omnigate help              # 显示帮助信息
```

### 启动选项

```bash
omnigate start --foreground          # 前台运行（按 Ctrl+C 停止）
omnigate start --host 0.0.0.0 --port 8080 # 自定义监听地址/端口
omnigate start --db ~/work/og.db     # 覆盖 db 路径（支持 ~ 展开）
omnigate start --log stdout          # 仅输出到 stdout
omnigate start --config ~/my.yaml    # 指定配置文件
```

首次运行会在 `~/.omnigate/` 下自动创建数据目录（SQLite、配置、日志），浏览器打开 <http://127.0.0.1:17777/manage> 进入内嵌管理台。

### 守护进程管理

服务默认以**后台模式**运行，关闭终端窗口不影响服务：

```bash
# 启动服务
omnigate start
# ✓ 服务已在后台启动 (PID: 12345)

# 查看状态
omnigate status
# 状态: 运行中 ✓
# PID: 12345

# 停止服务
omnigate stop
# ✓ 服务已停止

# 重启服务（先停止再用相同参数启动，适用于改完配置需要生效）
omnigate restart
# ✓ 服务已在后台启动 (PID: 12346)
```

核心能力(详见[主项目 README](https://github.com/yunqilee69/OmniGate)):

- **OpenAI 兼容端点**:`/v1/chat/completions`(SSE 流式)、`/v1/embeddings`、`/v1/rerank`、`/v1/images/generations`
- **原生协议直通**:`/v1/messages`(Anthropic)、`/v1/responses`(OpenAI Responses)
- **MCP 工具网关**:`/v1/mcp/<路由>` 聚合多后端 MCP Server,工具自动注入对话
- **两级路由 + 阶梯熔断**:加权负载均衡、密钥轮询、模型×密钥粒度熔断
- **虚拟密钥**:每小时请求数/并发限流、日/月美元限额、按路由授权、独立用量统计
- **内嵌管理台**:多维统计、请求日志、内容捕获(成功默认关闭,失败默认记录),对话测试页支持流式 Markdown 渲染与思考过程展示

## 支持平台

| 系统 | 架构 |
|---|---|
| Linux | amd64、arm64 |
| macOS | amd64(Intel)、arm64(Apple Silicon) |
| Windows | amd64、arm64 |

## 卸载

```bash
npm uninstall -g @cloudomni/omnigate
rm -rf ~/.omnigate   # 可选:一并清理运行数据
```

## 故障排查

**大多数情况下直接 `npm install` 即可**——双源回退 + 自动重试已覆盖常见网络问题。

**中国大陆 / 受限网络**

优先使用 R2 CDN(比 GitHub 快 10 倍+)：

```bash
OMNIGATE_USE_CDN=1 npm install -g @cloudomni/omnigate
```

如果 CDN 也慢，组合使用 GitHub 镜像：

```bash
OMNIGATE_GH_PROXY=https://ghproxy.com npm install -g @cloudomni/omnigate
# 镜像可选:ghfast.top / gh-proxy.com 等
```

极慢网络,放宽超时(秒,默认 30)：

```bash
OMNIGATE_DOWNLOAD_TIMEOUT=120 OMNIGATE_USE_CDN=1 npm install -g @cloudomni/omnigate
```

**手动下载(离线环境 / 企业内网)**

```bash
# 1. 从 cdn.yunke.icu/omnigate/v版本号/ 或 GitHub Release 页面手动下载对应平台 tarball
# 2. 解压出 vendor/omnigate(Windows 为 vendor/omnigate.exe)后:
OMNIGATE_SKIP_POSTINSTALL=1 npm install -g @cloudomni/omnigate
```

**跳过 postinstall(CI / 测试)**

```bash
OMNIGATE_SKIP_POSTINSTALL=1 npm install ...
```

**macOS Gatekeeper 拦截未签名二进制**

```bash
xattr -d com.apple.quarantine "$(npm root -g)/@cloudomni/omnigate/vendor/omnigate"
```

## 相关链接

- 主项目:<https://github.com/yunqilee69/OmniGate>
- 发布产物:<https://github.com/yunqilee69/OmniGate/releases>
- 协议:[MIT](./LICENSE)
