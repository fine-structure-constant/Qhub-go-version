# Qoder2API-Hub

面向个人部署的 Qoder Go 网关。单个二进制内置账号授权与调度、OpenAI 和 Anthropic 兼容接口，以及管理看板。

## 本机启动

需要 Go 1.23 或更新版本。构建并运行以下命令。

```sh
go build -o ./qoder-hub ./cmd/qoder-hub
./qoder-hub -init
./qoder-hub
```

配置和密钥文件默认生成在二进制旁，可用 `-config` 指定其他配置路径。已有账号 JSON 可放入同级 `accounts/`。

| 地址 | 用途 |
| --- | --- |
| `http://127.0.0.1:8790/v1` | 模型列表和推理 API |
| `http://127.0.0.1:8790/dashboard/` | 网关概览、账号、密钥、调用模板、模型用量与路由预览 |
| `http://127.0.0.1:8790/livez` | 进程探活 |

安装、配置和隧道接入见 [Portable Go 部署指南](docs/go-gateway.md)。[网关示例配置](deploy/hub.example.json) 和 [Cloudflare Tunnel 示例](deploy/cloudflared.example.yml) 可作为部署模板。

## 从控制台接入

1. 使用用户名 `admin` 和管理密钥 `HUB_ADMIN_KEY` 的值登录。在「网关概览」添加 Qoder 账号，展开「运行与配置」可查看配置来源或重读配置。
2. 在「API 管理」创建密钥，可选填累计积分上限。完整密钥只显示一次，复制后将它设为客户端环境变量 `QODER_API_KEY`。在「账号管理」查看 Qoder 账号已用、总额度和剩余积分。
3. 在「模型与用量」选择区域，点击模型旁的齿轮设置上下文窗口和思考强度，保存后立即生效。点击「填入模板」可为单次调用选择其他档位，复制 cURL、PowerShell 或 Python 示例。
4. 在概览、账号、模型或密钥的用量中查看缓存读取和未命中输入。累计 Token 包含多轮重复使用的历史。详见 [DSH 会话对账方法](docs/dsh-usage.md)。

升级时原始 `HUB_PERSONAL_KEY` 停用。仍使用它的客户端请换成控制台签发的新密钥。以前在控制台创建的密钥继续有效。迁移时保留 `hub.json.keys.local.json`、`hub.json.credits.local.json` 和已有的 `hub.json.models.local.json`，配置目录需可写。参见[密钥与用量](docs/go-gateway.md#控制台密钥与用量)、[DeepSeek Harness 接入](docs/go-gateway.md#deepseek-harness-与思考强度)与[界面验证记录](design/index.html)。

如需[校园网 IP 直连](docs/go-gateway.md#校园网-ip-直连)，在 `hub.json` 中设置 `"listen": "0.0.0.0:8790"`，省略 `admin_listen` 并重启。访问 `http://服务器内网IP:8790/dashboard/`。请限制允许访问的来源，默认仍只监听本机。

## 开发与测试

```sh
go test ./...
go vet ./...
```

`cmd/qoder-hub` 是程序入口，`internal/gateway` 管理鉴权、路由和看板，`internal/qoder` 负责上游协议及账号。模型目录快照随 Go 二进制编译。

可选的浏览器检查使用 Node.js、Playwright 和本机 Chrome。安装好测试依赖后，执行 `node scripts/test-ui.mjs ./qoder-hub`，Windows 使用实际的 EXE 路径。脚本在 `_shots/` 下创建隔离配置和截图，使用本地模拟上游。生产运行无需 Node.js。

Python 旧版源码、配套文档和工作流归档在本地 `ref/`，该目录由 Git 忽略。Go 项目源自 [原版 Qoder2API-Hub](https://github.com/shuishuipingan/qoder2api-hub)。安全问题请参考 [安全报告方式](SECURITY.md)。
