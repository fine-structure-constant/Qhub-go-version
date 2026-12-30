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
| `http://127.0.0.1:8790/dashboard/` | 路由预览、运行状态和账号管理 |
| `http://127.0.0.1:8790/livez` | 进程探活 |

安装、配置和隧道接入见 [Portable Go 部署指南](docs/go-gateway.md)。[网关示例配置](deploy/hub.example.json) 和 [Cloudflare Tunnel 示例](deploy/cloudflared.example.yml) 可作为部署模板。

## 开发与测试

```sh
go test ./...
go vet ./...
```

`cmd/qoder-hub` 是程序入口，`internal/gateway` 管理鉴权、路由和看板，`internal/qoder` 负责上游协议及账号。模型目录快照随 Go 二进制编译。

Python 旧版源码、配套文档和工作流归档在本地 `ref/`，该目录由 Git 忽略。Go 项目源自 [原版 Qoder2API-Hub](https://github.com/shuishuipingan/qoder2api-hub)。安全问题请参考 [安全报告方式](SECURITY.md)。
