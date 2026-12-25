# SIWC 传输与工具适配重构

本轮在 `fix/siwc-compat-review` 分支重审前两次 SIWC 改动。输入处理、客户端搜索转换和回程恢复按同一请求及连接状态贯通，保留本项目的调度、计费和连接租约边界。本文记录源码对应、取舍与本地测试，不代表生产成功率结论。

## 来源版本

[sources.json](sources.json) 分开保存固定审阅提交与本轮核查到的远程默认分支 HEAD。DeanZFC、Wei-Shaw 的两者相同；ranxi2001、kiss-kedaya、no2api 的远程 HEAD 已前进，指定 SIWC 核心文件与审阅提交之间无差异。这里的“无差异”仅指下列检查路径，不代表整仓没有变化。

| 来源 | 固定审阅提交 | 核查到的远程 HEAD | 核心检查路径 |
| --- | --- | --- | --- |
| DeanZFC/sub2api-custom | `9db5762d` | `9db5762d` | `backend/internal/service/openai_siwc_*.go` |
| ranxi2001/sub2api | `63fc7015` | `47e2e158` | `openai_siwc_gateway.go`、`_headers.go`、`_errors.go` |
| kiss-kedaya/sub2api | `d9409483` | `a17eac8f` | `openai_siwc_capability.go`、`openai_siwc_failover_test.go` |
| DR-lin-eng/sub2api-no2api | `05ac3004` | `5ee4710c` | 网关 `openai_siwc_gateway.go`、upstream/openai 的 `openai_siwc.go` |
| Wei-Shaw/sub2api | `5669c0e6` | `5669c0e6` | 本次检查未发现原生 SIWC 适配模块 |

## 模块对应与本项目边界

以下目标文件均位于 `backend/internal/application/gateway/`。

| 参考模块 | 本项目对应 | 保留和适配 |
| --- | --- | --- |
| Dean `openai_siwc_transport.go` | `openai_siwc_contract.go`、`openai_siwc_gateway.go` | 统一请求计划与实际出站 envelope；保留客户端流式偏好、`max_output_tokens` 和原有各协议入口 |
| Dean `openai_siwc_input.go`、`_agent.go` | `openai_siwc_input.go`、`openai_siwc_agent.go` | 明确输入类型、内容和工具配对；复用本仓原始 JSON、别名和长 ID 处理 |
| Dean `openai_siwc_tools.go` | `openai_siwc_tools.go` | 处理静态工具声明、additional_tools、namespace 与发现声明冲突，不把所有工具一并降级 |
| Dean `openai_siwc_search.go`、`_search_continuation.go` | `openai_siwc_search.go`、`_search_wire.go`、`_search_continuation.go` | 只转换客户端搜索，检查完整调用/结果及发现工具来源，返回本仓可识别的映射 |
| Dean `openai_siwc_search_ws.go` 与 `siwcWSHistory` 的搜索部分 | `openai_siwc_search_ws.go` | 状态按已鉴权客户端连接保存；原有连接池继续拥有物理连接及租约 |
| Dean 的共享工具回程恢复 | `openai_siwc_response.go` 与本仓 `shared/apicompat/responses_client_tools.go` | 使用现有恢复器处理 HTTP JSON/SSE；原生 WS 在下行 writer 恢复，不重复改写内部用量或回放原件 |
| Dean `openai_siwc_diagnostics.go` | `openai_siwc_diagnostics.go` | 除包名外原样移植，复用已解码请求，不扫描或复制附件正文 |
| Dean `openai_siwc_history_reduction.go` | `openai_siwc_history.go` | 延续显式 dedup，保留首份原文，只替换已结束旧轮次的完全重复纯文本 |
| ranxi `openai_siwc_headers.go` 与字段规范化 | `openai_siwc_gateway.go` | 校验隔离会话头，请求 ID 独立于会话 ID；字段清理采用本项目传输契约 |
| ranxi 资格错误与 kiss 能力错误分类 | `openai_siwc_rejection.go` | 固定脱敏消息与结构化错误码；资格和能力错误的重试决策分别验收 |
| kiss `openai_siwc_capability.go` | `openai_siwc_capability.go`、`openai_siwc_outcome.go`、共享 eligibility 与 scheduler | 采用能力分类、4096 项/1 小时有界缓存、选前过滤及耗尽兜底；实际发送快照、模型/传输/凭据/出口隔离、单项证据与成功清除版本保护按本仓适配 |

## 请求与续接规则

1. HTTP 请求需要完整输入。不能在缺少上下文时静默删除 `previous_response_id` 作为新请求发送；未解析锚点返回明确错误。
2. WS→HTTP bridge 先合并完整本地历史，再执行独立请求预检，确保工具结果仍带有原始调用。
3. 客户端搜索只转换 `execution=client`。旧搜索发现、重复声明、调用/结果不匹配和同名冲突须在发送前判定，服务端搜索不会被伪装成客户端搜索。
4. WS 搜索证明属于当前已鉴权客户端连接。只有完整成功终态已写给客户端，才留存下一轮可用的响应 ID 与搜索调用 ID；失败或未成功写出的终态清除证明。
5. 纯文本 agent 消息只做明确的文本转换，不从 `encrypted_content` 还原、推断或删除缺失历史。原始密文不会被当成可迁移文本。
6. 预处理与最终编码分开：预处理保留客户端 `stream`；HTTP/SSE、原生 WS 和 compact 的字段由实际出站编码器决定。保留用户输出预算 `max_output_tokens`。

## 明确保留的取舍

- 保留本仓 Chat 转 Responses 和 compact 入口，分别验证协议契约；没有照搬参考仓关闭这些入口的策略。
- 保留原有账号刷新、代理、槽位、计费和连接池，不另建全局 socket registry。
- 没有移植 Dean 的纯文本历史 digest 自动压缩为 response anchor，也没有默认启用 excerpt 或丢弃独特的工具结果。
- 诊断最多详细列出 32 项、检查 512 项输入、4096 个节点和 12 层。超出仅将统计标记为不完整，不用作请求大小或 token 上限。
- 能力学习依赖真实出站快照；错误同时涉及多项、缺少明确归因、字段已在规范化中移除时不学习。失败请求原样结束，后续请求选号才使用缓存；不增加发送后的自动换号重放。缓存进程内有效，不提供多副本共享。
- `HostedTools` 是类别级缓存，网页搜索属于该类；同类不同工具不作独立探测。纯文本或图片不会因 hosted tool 错误被合并标记。新凭据、模型、传输或出口使用不同键。
- SIWC 在 Responses、Chat 与 Messages 转换后使用独立契约，跳过 Codex 默认模板、todo guard 和 Messages 的后置 Codex 身份恢复。现有普通 OAuth 回归单独验证。
- HTTP 200、存在输出 token、提前返回本地 400 都不单独算最终成功。生产成功率需要按完整终态与每次尝试关联统计，本轮未执行生产 A/B。

## 来源与许可记录

移植来源为 [DeanZFC/sub2api-custom 的固定提交](https://github.com/DeanZFC/sub2api-custom/tree/9db5762d198fc08956948568743850b7d0dbd939)。原模块文件未包含独立作者版权头，本记录保留仓库、提交、原文件和目标文件对应。

读取来源仓根 `LICENSE` 后，确认其标题为 `GNU LESSER GENERAL PUBLIC LICENSE`、版本为 `Version 3, 29 June 2007`。来源许可文件与本仓[完整 LICENSE](../../../LICENSE)在统一换行符后逐字相同，未改写许可正文。来源文件原始 SHA-256 为 `f831e7eed577481687a9bc0b48024e5e40b6f655fcde073ede964b50be5d55d9`。保留其版权及许可复制条款原文如下：

```text
                   GNU LESSER GENERAL PUBLIC LICENSE
                       Version 3, 29 June 2007

 Copyright (C) 2007 Free Software Foundation, Inc. <https://fsf.org/>
 Everyone is permitted to copy and distribute verbatim copies
 of this license document, but changing it is not allowed.
```

ranxi2001 与 kiss-kedaya 本地固定提交的根 `LICENSE` 与上述来源文件原始 SHA-256 相同。以上仅记录读取到的源码和许可文本，不替代任何发布流程的现有要求。

## 验证记录

环境：Windows、Go 1.26.12，所有后端测试从 `backend/` 执行并使用 `-tags=unit -p 2`。

| 命令或检查 | 实际结果 |
| --- | --- |
| `go test -tags=unit -p 2 ./internal/application/gateway -count=1 -timeout=240s` | 最终工作树整包通过，187.175 秒 |
| `go test -tags=unit -p 2 ./internal/application/gateway -run '^TestSIWC\|^TestRestoreSIWC\|^TestClearSIWC\|^TestExtractSIWC' -count=1 -timeout=120s` | 通过，含真实 Forward 四格、原生 WS 双轮、WS→HTTP bridge、Messages、学习失败后下一次选号与成功清缓存 |
| `go test -tags=unit -p 2 ./internal/shared/apicompat ./internal/application/openaiws/... ./internal/application/upstream/openai ./internal/shared/openai -count=1 -timeout=180s` | 五个包全部通过 |
| `go test -tags=unit -p 2 ./internal/transport/http/handler -run 'SIWC\|OpenAIResponses\|OpenAIChatCompletions\|WebSocket' -count=1 -timeout=180s` | 通过，45.489 秒 |
| `go vet -tags=unit -assign=false -p 2 ./internal/application/gateway ./internal/shared/apicompat ./internal/transport/http/handler` | 通过；仓库已有 `gateway_accept_encoding_test.go` 自赋值检查不在本轮修改范围 |
| `tools/check-docs.sh`、`backend/scripts/check-source-layout.sh`、`backend/scripts/check-service-arch.sh` | 全部通过 |
| `gofmt -l`、`git diff --check`、来源 JSON 解析 | 通过 |

真实入口用例见 `openai_siwc_response_test.go`、`openai_siwc_search_ws_test.go`、`openai_siwc_messages_test.go`、`openai_siwc_routing_test.go`。这些测试使用本地模拟上游与本地 socket，未调用生产账号或付费模型。`CGO_ENABLED=0` 且本机未发现 C 编译器，本轮没有运行 Go race detector；互斥状态、交错失败/成功与连接隔离由行为测试覆盖，不等同于 race 验证。

能力缓存只减少已知重复能力失败；所有账号都缺同一能力时，缓存不会创造上游能力。本轮未部署、未推送，也未进行真实模型成功率 A/B。
