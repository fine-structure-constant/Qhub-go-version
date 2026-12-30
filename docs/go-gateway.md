# Portable Go 网关

Qoder 的上游适配、设备授权、PAT、令牌刷新、账号调度与管理看板都编译进 Go 二进制。原 Python 服务可作为已有 HTTP 上游继续使用。示例配置直接使用 Go 原生 Qoder 上游。

## 在 Rocky Linux 上启动

在 Linux amd64 上使用对应的二进制。自行编译时可使用 Go 1.23 以上版本。

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o qoder-hub ./cmd/qoder-hub
```

把二进制放入你选择的目录，例如 `/home/rocky/data/qoder-hub/`，再执行以下命令。

```sh
./qoder-hub -init
./qoder-hub -check
./qoder-hub
```

`-init` 在配置旁生成 `hub.json` 与 `hub-secrets.json`。后者包含用于调用 API 的 `HUB_PERSONAL_KEY` 和用于看板的 `HUB_ADMIN_KEY`。启动时可用 `-config /path/to/custom.json` 自定义配置文件。配置里的相对路径以配置文件所在目录为基准。进程环境变量可覆盖同名密钥。

默认布局如下。

```text
qoder-hub/
├── qoder-hub
├── hub.json
├── hub-secrets.json
└── accounts/
```

已有账号时，将原服务的 `accounts/` 复制到这里，或在 `qoder.accounts_dir` 指向你的账号目录。迁移时先停止旧写入者，保证刷新令牌只由一个进程写回。账号 JSON 的旧字段会保留，失败或异常文件计入看板的未载入数量。可在看板添加浏览器授权、PAT，或启停账号和手动刷新令牌。

## 同端口路径与 Nginx

| 本机地址 | 用途 |
| --- | --- |
| `http://127.0.0.1:8790/v1` | OpenAI Chat Completions、Responses、Anthropic Messages 和模型列表 |
| `http://127.0.0.1:8790/dashboard/` | 管理看板和它的管理 API |
| `http://127.0.0.1:8790/livez` | 进程探活 |

`admin_path` 可改为 `/ops/` 对应的配置值 `"/ops"`。配置独立的 `admin_listen` 时，管理看板使用独立端口的根路径。

**Cloudflare Tunnel 可以直接转发到 Go。** 默认两个入口同端口，分别校验推理 Key 和管理 Key。推荐让 [Tunnel 示例](../deploy/cloudflared.example.yml) 只将 `/v1/` 与 `/livez` 转发到 `127.0.0.1:8790`。管理操作可从电脑用 SSH 转发同一个端口，打开本地的 `/dashboard/`。

```sh
ssh -N -L 8790:127.0.0.1:8790 USER@VM
```

如需在同一域名远程打开看板，在 Tunnel 增加与管理前缀匹配的 ingress，并为该路径配置 Cloudflare Access。Go 看板仍校验自己的管理 Key。Cloudflared 在 VM 上独立运行。Nginx 适合已有的多站点、统一 TLS 或额外入口策略，本项目的路径分流本身由 Go 和 Cloudflared 完成。[Cloudflare 路径匹配文档](https://developers.cloudflare.com/tunnel/features/locally-managed-tunnels/configuration-file/)

OpenAI 客户端通过隧道使用 `https://api.example.com/v1`，Claude Code 使用 `https://api.example.com`。长生成使用流式模式，边缘超时仍由 Cloudflare 配置决定。[Cloudflare 连接限制](https://developers.cloudflare.com/fundamentals/reference/connection-limits/)

## 路由与账号

Go 的 `routes` 按文件顺序匹配模型、Key ID 和端点，并支持固定国内或国际区域。管理页的预览和实际请求共用这个规则解析器。修改路由文件后，使用「重读配置」原子切换。监听地址、看板路径和 Qoder 账号目录变更后重启。

原生 Qoder 上游读取账号目录的 `admin/routing.json`，识别已有优先层、规则的账号与分组范围、会话亲和，以及轮询、加权轮询、额度加权和优先填满策略。额度加权使用账号文件中的最近余额。Go 路由预览显示匹配的上游和区域，账号层的实际资格仍受授权和冷却状态影响。

看板提供运行环境、生效配置及版本、路由预览、最近请求、Qoder 授权与账号状态。已有模型快照随二进制嵌入，有可用账号时尝试刷新 Qoder v3 目录。旧面板的签到与福利、积分历史图表、本机桌面凭证扫描仍属于旧服务。

设备授权使用 Qoder 的浏览器流程。若浏览器需要在服务器外打开链接，复制看板生成的授权 URL 即可。也可用 Qoder 官方账户页颁发的 PAT。[Qoder 登录文档](https://docs.qoder.com/cli/authentication)

## 常驻和验证

`deploy/qoder-hub.service` 是可选的 systemd 模板，默认工作目录为 `/opt/qoder-hub`。把模板中的用户、工作目录和二进制路径改成你的实际布局，保证服务用户能写账号目录。若本机到 Qoder 需要出站代理，可通过进程环境设置 `HTTPS_PROXY`。Tunnel 的来向与这条出站代理相互独立。

```sh
go test ./...
go vet ./...
cloudflared tunnel --config /etc/cloudflared/config.yml ingress validate
```

Go 测试使用模拟 Qoder 服务核对授权、刷新、账号迁移和推理协议。上线前使用你自己的授权账户在 VM 内做一条短推理验证，再通过隧道重复检查。
