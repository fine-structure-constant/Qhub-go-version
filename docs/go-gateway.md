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

`-init` 在配置旁生成 `hub.json` 与 `hub-secrets.json`。后者只生成看板管理密钥 `HUB_ADMIN_KEY`，推理密钥在「API 管理」中创建。启动时可用 `-config /path/to/custom.json` 自定义配置文件。配置里的相对路径以配置文件所在目录为基准。进程环境变量可覆盖同名密钥。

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

## 校园网 IP 直连

修改现有 `hub.json` 的监听字段并重启网关。保留其他配置项。以下是三种可选的监听方式。

| 用途 | `listen` | `admin_listen` | 管理台地址 |
| --- | --- | --- | --- |
| 本机默认 | `127.0.0.1:8790` | 省略 | `http://127.0.0.1:8790/dashboard/` |
| 校园网可访问 API 和管理台 | `0.0.0.0:8790` | 省略，跟随 listen | `http://服务器内网IP:8790/dashboard/` |
| 仅向校园网开放 API | `0.0.0.0:8790` | `127.0.0.1:8791` | `http://127.0.0.1:8791/` |

在客户端的 Base URL 使用 `http://服务器内网IP:8790/v1`。若自定义了 `admin_path`，同端口管理台地址也要调整。监听变更需要重启，单独「重读配置」不会切换端口。

`0.0.0.0` 绑定所有 IPv4 网卡，也可能包括公网接口。请在服务器防火墙或安全组仅允许需要的来源访问端口。直接 HTTP 连接不会加密登录密钥、会话或推理内容。共享网络建议使用 HTTPS 反向代理或 SSH 转发。反向代理需保留浏览器的 Host（含非默认端口），并转发管理路径和 Cookie。

## 控制台密钥与用量

现有部署升级时，用新二进制替换程序并重启一次，保留原有配置、密钥及账号目录。登录管理台后即可创建、撤销推理密钥。配置密钥和管理密钥仍由文件或环境变量管理。

登录表单预填用户名 `admin`，密码填写管理密钥的值。默认在 `hub-secrets.json` 中查找 `HUB_ADMIN_KEY`。表单使用浏览器的用户名与当前密码自动填充字段，由密码管理器决定是否提示保存。登录成功后使用 HttpOnly 会话 Cookie，刷新页面可以继续操作。会话最长有效 12 小时，退出、网关进程重启或切换管理密钥后需重新登录。原有管理脚本仍可通过 Bearer 传入管理密钥。

### 创建和撤销

在「API 管理」点击「创建密钥」，输入名称，可选填积分上限。新安装默认没有任何可用于推理的 Key。配置了自定义静态 Key 时，可以选择它们作为权限模板。托管密钥继承路由和 Qoder 账号调度范围，拥有独立的 ID、会话、限额和统计。

升级后，旧版自动生成的 `personal` 和 `HUB_PERSONAL_KEY` 组合不再参与鉴权。仅保留已有的权限引用，避免老的托管密钥丢失权限或扩大访问范围。服务不会改写历史服务器的配置或删除凭证文件。仍使用原始密钥的客户端需要更换密钥。没有自定义策略的旧安装可以把 `hub.json` 的 `keys` 改成空数组，移除默认路由中的 `keys` 字段及密钥文件里的旧值。自定义路由中的限制应保留。

仅创建成功时显示完整密钥。遗失后可以创建替代密钥、切换客户端，再撤销原密钥。撤销后新请求立即失效，已经通过鉴权的请求会继续执行。

服务在配置文件名后附加 `.keys.local.json`，例如 `hub.json.keys.local.json`。该文件最多保存 256 个托管密钥的 SHA-256 摘要、名称、末四位、创建时间、ID 和模板引用。配置目录需允许服务用户创建临时文件并执行重命名。单个配置目录由一个网关进程管理，迁移时请一起复制此文件并限制写入权限。若文件在进程外发生变化，请先核对内容并重读配置。

### 账号额度与 Key 积分上限

「账号管理」和概览中的账号行展示 Qoder 账号的已用、总额度和剩余积分。套餐、资源包与专属积分相加，团队共享池单列。进入概览或账号页后，控制台会检查已启用且可调度账号的额度时间，超过五分钟时通过网关向该账号的 Qoder 区域查询 `/api/v2/quota/usage`。也可点「同步额度」立即查询。网关优先显示本次进程已同步的数据，尚未成功查询时读取账号文件里已有的 `credits`。同步失败保留上次结果。未提供的数据标为「—」。页面顶部与用量概览统计的是本次网关运行的消耗。

「API 管理 → 限额」可编辑每个 Key 的累计积分上限，留空不限，0 暂停推理。按 Key ID 独立累计上游返回的 `usage.credits` 或 `usage.credit`。从升级后开始计数，修改上限保留消耗，勾选清零并保存才会重置。这个操作不影响 Qoder 账号额度。限额与累计消耗保存在配置旁的 `.credits.local.json`，例如 `hub.json.credits.local.json`。重启后自动加载。请与密钥文件一起备份和迁移，丢失该文件会丢失已有的限额及消耗。

- 有上限的 Key 同时只允许一次推理。每次请求结束后结算，最后一笔可能超出剩余积分。达到上限或上一笔仍在结算时，后续推理返回 HTTP 429。查询模型和计算 Token 不受该限额影响。
- 成功推理未返回积分、客户端中途断开且缺失积分，或进程在结算前停止时，受限 Key 会暂停推理并显示待核对。请核实实际消耗后重置计数并调整剩余额度。明确回传的 0 按零计。没有积分字段的 HTTP 上游建议使用不限额 Key。
- 积分文件损坏时暂停推理，防止限额失效。请先检查文件和目录权限，必要时从备份恢复后重启服务。

### 测试请求

在「模型与用量」筛选国内或国际目录，点击「填入模板」。确认 Base URL 指向推理服务，使用独立管理端口或隧道时可改为你的实际 API 地址。模板在客户端读取 `QODER_API_KEY`。可先选 Models 测试鉴权和模型列表，再选 Chat Completions、Responses、Messages 或 Count Tokens。以 Bash 为例，以下命令通过隐藏输入读取推理密钥。

```bash
read -rs -p 'API key: ' QODER_API_KEY
export QODER_API_KEY
curl -sS http://127.0.0.1:8790/v1/models -H "Authorization: Bearer $QODER_API_KEY"
```

若返回 403，可从模板下方进入路由预览，确认当前选中的密钥、端点、模型和区域。路由预览只计算网关规则。模型页显示原生 Qoder 目录中已启用的模型，具体账号授权范围和可用性还会影响调用结果。仅使用 HTTP 上游时可通过 Models 模板查询上游目录，在测试请求中手填模型 ID。

### DeepSeek Harness 与思考强度

「模型与用量」中，选择区域并点击模型旁的齿轮即可修改原生 Qoder 的默认值。点击保存后，新请求立即生效。设置以区域和模型 key 为单位，影响所有使用该模型的密钥，保存在配置文件旁的 `hub.json.models.local.json`。点击「恢复默认」后还需保存。HTTP 转发上游沿用原来的透传方式。

- **窗口**按单次请求头 `X-QD-Context`、网关已保存设置、目录最大可选档位的顺序取值。没有可选档位时沿用原始输入值。窗口是发给上游的参数，网关不会据此估算并截断历史。客户端仍要自行控制历史和压缩时机。
- **思考**优先采用请求明确指定的档位，其次用网关已保存设置。两者都没指定时省略该字段。Chat Completions 用 `"reasoning_effort":"high"`，Responses 用 `"reasoning":{"effort":"high"}`，Messages 用 `"output_config":{"effort":"high"}`。关闭可传 `none`。若请求同时声明关闭开关与强度，以关闭为准。未声明档位的客户端也可以通过控制台设置，例如实时目录里的 Qwen4-Max。
- **兼容**请求的标准档位在目录中缺失时，选择邻近的可用强度，同距时优先靠近目录默认值。DeepSeek 的 `medium`、`xhigh` 在缺档时按 `high` 处理，`ultra` 对应 `max`。参见 [DeepSeek 思考模式](https://api-docs.deepseek.com/zh-cn/guides/thinking_mode/)。只有开关的模型不发送虚构的强度。未知档位、不支持的显式关闭和不支持的窗口返回 HTTP 400。

在「API 管理 → 测试请求」选择模型和窗口，默认选项会省略对应字段。以下命令显示单次调用的响应头。

```bash
curl -si http://127.0.0.1:8790/v1/chat/completions \
  -H "Authorization: Bearer $QODER_API_KEY" \
  -H 'Content-Type: application/json' -H 'X-Realm: cn' -H 'X-QD-Context: 400K' \
  --data '{"model":"DeepSeek-Flash","messages":[{"role":"user","content":"只回复 OK"}],"reasoning_effort":"high","max_tokens":1024}'
```

成功响应的 `X-QD-Context` 为发送的窗口 Token 数。示例对应 `400000`。`X-Qoder-Reasoning-Effort` 中 `requested` 和 `sent` 分别显示请求和发送的档位，未指定以 `absent` 表示。也可在「请求记录」查看。它们用于核对网关出站参数，不能证明上游实际保留了多少历史或生成了多少思考内容。

原生 `GET /v1/models` 和控制台使用同一份区域目录。实时目录优先，同区域、同 key 且名称匹配的内置快照补足缺失字段。若已保存的档位从目录移除，网关忽略该项。

| 字段 | 含义 |
| --- | --- |
| `max_input_tokens`、`context_length` | 省略请求头时网关会发送的有效窗口 |
| `catalog_max_input_tokens` | 目录原始输入值。国内快照中 DeepSeek-Flash 为 180000，DeepSeek-V4-Pro 为 96000 |
| `context_windows`、`context_window_labels`、`context_window_default` | 可选 Token 数、同序档位名、Qoder 标注的默认档。两个 DeepSeek 模型均为 200K、400K、1M，目录默认 200K，网关自动选 1M。请求头可用数字或档位名 |
| `reasoning_efforts`、`reasoning_default_effort` | 可选强度及上游目录标出的默认强度 |
| `gateway_defaults` | 当前生效的手动设置。空对象表示自动选择 |
| `max_output_tokens` | 仅在 Qoder 明确提供时返回，并限制出站输出预算。缺失时不推断 384K。输入窗口与输出预算分开设置 |

#### 可选的 DSH 本地菜单

网关设置无需改动 DSH。DeepSeek Harness 桌面版 0.4.0-rc.1 的自定义 `openai-completions` 供应商拉取模型时不会自动导入这些档位，也不会同步调整本地压缩阈值。以下辅助脚本仅用于用户希望在 DSH 本地显示菜单的情况，会在 `--apply` 时修改工作区外的 DSH 配置。需已在 DSH 配好供应商、带 `/v1` 的地址、推理密钥和模型列表，退出 DSH 后从本项目根目录运行。脚本需要 Python 3 和 PyYAML。

```powershell
python scripts/configure-dsh.py
python scripts/configure-dsh.py --apply
```

脚本默认使用国内目录，为 `~/.dsh/profiles/desktop/cordis.patch.yml` 中的 `qoder-hub` 补充缺失的兼容项和逐模型 `reasoningEfforts`。其他供应商名、国际目录或不同文件可用 `--provider 名称`、`--realm intl` 和 `--profile 路径`。已有档位保留，只有开关或目录中缺失的模型不添加强度菜单。默认只预览，写入时在同目录备份原文件。如需回退，退出 DSH，使用脚本打印的备份文件还原原路径。若重新导入模型后档位消失，可重新运行脚本。

重启 DSH 并新建对话。国内目录的 `DeepSeek-Flash` 提供 Off、Low、High、Max，`DeepSeek-V4-Pro` 提供 Off、High、Max。DSH 默认选 Off，会发送 `none`，需要思考时请主动选档。DSH 通过 `requiresNonNullAssistantContent` 为纯工具调用发送空字符串。网关也会处理缺失或为 null 的工具正文，保留并行调用的 ID、顺序及已有的 `reasoning_content`。客户端需要原样回传含工具调用的推理历史，网关无法恢复丢失的推理内容。详见 [DSH 适配器说明](https://github.com/deepseek-ai/deepseek-harness/blob/master/packages/llm/llm-pi-ai/README.md#run-with-reasoning-and-wire-compatibility) 和 [DeepSeek 工具调用文档](https://api-docs.deepseek.com/guides/thinking_mode/#tool-calls)。

### 如何读用量

- 概览按进程启动以来已结束的请求统计，包含已鉴权且进入并发槽的模型查询及失败请求。最近记录保留 100 条，累计数独立计算。概览在前台每 30 秒刷新，跨过首个分钟边界后可切换最近 15 分钟或 1 小时的趋势。重启会清空运行统计。
- 输入、输出和积分仅汇总上游回传值。未回传的指标显示为「—」，明确回传的零值显示为 0。分次上报的流式用量按每个字段的最后一个累计值计入。原生 Qoder 还按账号、区域及目录模型汇总。
- 输入含缓存读取和写入，输出含思考。点击密钥、账号或模型的累计 Token 查看明细。若仅部分请求上报缓存，命中率只计算这部分输入。对账实例见 [为什么上下文约 21 万而累计约 679 万](dsh-usage.md)。
- 原生 Qoder 在 HTTP 200 后返回的推理流错误计入失败。请求记录以 `SSE 400` 等标记显示网关解析的错误码，详情保留 HTTP 状态。上游错误可能包含敏感内容，客户端只会收到固定的字段提示或状态信息。
- 「消耗倍率」取自模型目录的 `price_factor`，不能直接换算实际扣费。账号已用积分可能还包含其他客户端的调用，因此与网关本次运行的消耗不同。
- HTTP 上游仅识别未压缩的标准 JSON 响应或单行 SSE 数据中的 usage 字段，单个 JSON 或单行上限 1 MiB。缺失或超限时仍转发响应，统计可能不完整。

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
