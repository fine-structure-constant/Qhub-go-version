# DSH 与中转站的 Token 对账

同一会话的最后一次输入为 **211,083**，61 次成功回复累计 **6,792,806** Token。其中 **6,561,536** 是缓存读取。两个数可以同时成立。

## 取数与结果

只读核对 DeepSeek Harness 0.4.0-rc.1 的本机 v4 会话日志和会话统计投影。取截至 2026-12-31 10:24:47（北京时间）的 `assistant/message` 用量记录，均为 `qoder-hub / DeepSeek-Flash`。逐次检查了 61 条记录的总数等式，并与投影的四项累计计数交叉核对，结果全部一致。未返回用量的失败步骤不纳入合计。

| 范围 | 成功回复 | 未命中输入 | 缓存读取 | 缓存写入 | 完整输入 | 输出 | 累计 Token |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 审计报告取数时的前 53 条 | 53 | 123,955 | 4,992,128 | 0 | 5,116,083 | 73,196 | 5,189,279 |
| 仅 12 月 31 日 | 59 | 118,599 | 6,548,864 | 0 | 6,667,463 | 99,837 | 6,767,300 |
| 完整会话快照 | 61 | 131,056 | 6,561,536 | 0 | 6,692,592 | 100,214 | 6,792,806 |
| 最后一次请求 | 1 | 139 | 210,944 | 0 | 211,083 | 203 | 211,286 |

各行的时间范围有重叠。前 53 条与审计报告中的未命中输入、命中输入、输出三项完全一致。之后又有 8 次回复，增加 1,603,527 Token。最后一次输入已经超过旧目录显示的 180,000，也超过 200,000。由此能确认当次调用成功，无法确定上游的硬上限或完整保留的历史长度。

## 怎样读这些数

- **窗口占用**反映下一次请求可用的空间。DSH 输入区读取 `projectedTokens`，缺失时使用 `pressureTokens`。保存的上下文压力值为 211,083，窗口 1,000,000，约占 21.1%。编辑输入、工具返回或压缩后界面估算可能变化。
- **累计输入**逐次加总历史、提示和工具结果。模型每次继续执行都会处理之前的对话，重复的前缀可以被缓存复用，仍计入本次输入。该会话输入命中率为 6,561,536 ÷ 6,692,592 ≈ 98.04%。参见 [DeepSeek 上下文缓存](https://api-docs.deepseek.com/zh-cn/guides/kv_cache/)。
- **未命中输入 + 输出**为 131,056 + 100,214 = 231,270。它适合观察剔除缓存读写后的处理量，不能据此计算唯一文本长度或实际积分。思考 Token 已包含在输出内。
- **积分**只按 Qoder 回传的 `credits` 或 `credit` 结算。仅从 DSH 的 Token 计数无法推出 Qoder 对缓存的扣费方式。

DSH 的 OpenAI 适配器从完整输入中分离缓存项，保存为 `inputTokens`、`cacheReadTokens`、`cacheWriteTokens`。该会话的 `totalTokens` 等于三项输入加 `outputTokens`。在 Chat Completions 的原始响应中，`prompt_tokens` 已包含缓存，不能再次加上 `prompt_tokens_details.cached_tokens`。Messages 的 `input_tokens` 则与缓存读写分列。

本次核对能从 DSH 本身复现 600 多万的量级。未获取线上控制台同一时间段的逐请求记录，无法将远端每一笔都归给这次会话。网关按进程运行期累计，可能还包含同一密钥的其他会话和独立探针。排查时先对齐时间、区域、模型、密钥和进程启动时间，再比较完整输入与输出。旧版进程未留存的缓存明细不能由升级补回。

## 本地复核

[只读脚本](../scripts/audit-dsh-usage.mjs) 使用带内置 Zstandard 支持的 Node.js。传入自己的 DSH v4 日志文件，可选传入对应会话的统计投影文件。只在本机读取指定文件，输出计数、日期、供应商和模型标识，不输出消息内容或凭据。

```sh
node scripts/audit-dsh-usage.mjs "<session.v4.jsonl.zstd>" "<projection.json>"
node scripts/audit-dsh-usage.mjs "<session.v4.jsonl.zstd>" --first=53
```

`projectionMatches` 检查四项累计计数是否一致，`inconsistent` 表示逐次总数等式不成立的条数。若日志仍在增长，投影可能暂时滞后。未提供投影时只验证逐次等式。脚本按上海时区分日。

## 对应实现

网关从 Qoder 的 `context_config` 读取窗口、从 `thinking_config` 读取档位。参考本地 `ref/qoder_proxy.py` 的 `model_entry`、`model_context_override`、`build_qoder_body` 和 `normalize_usage_for_client`，请求同时写入 `model_config.max_input_tokens` 和 `chat_context.extra.modelConfig.max_input_tokens`，强度写入 `parameters.reasoning_effort`。见 [档位解析](../internal/qoder/capabilities.go)、[模拟出站请求测试](../internal/qoder/capabilities_test.go) 和 [控制台设置说明](go-gateway.md#deepseek-harness-与思考强度)。

[计量器](../internal/qoder/usage.go) 合并流式响应中分段上报的累计字段，同义缓存字段只取一次。[汇总测试](../internal/gateway/dashboard_test.go) 检查重复上报、明细缺失与按密钥、账号、模型、时间的统计。模拟测试验证了网关发送的参数和历史内容。真实账号接近 1M 的可用上限仍需独立验证。
