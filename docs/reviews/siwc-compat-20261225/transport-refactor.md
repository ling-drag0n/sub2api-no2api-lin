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
| Dean `openai_siwc_transport.go` | `openai_siwc_contract.go`、`openai_siwc_gateway.go` | 统一请求计划与实际出站 envelope，保留客户端流式偏好；输出预算省略与独立 compact 限制按官方契约纠正，不照搬 Dean 的差异 |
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
4. WS 续接证明属于当前已鉴权客户端连接。只有完整成功终态已写给客户端，才留存下一轮可用的响应 ID 与搜索调用 ID；失败或未成功写出的终态清除证明。显式响应 ID 必须等于该连接上一成功交付的 ID，普通工具结果也不能仅凭 `resp_*` 格式绕过配对。
5. 纯文本 agent 消息只做明确的文本转换，不从 `encrypted_content` 还原、推断或删除缺失历史。原始密文不会被当成可迁移文本。
6. 预处理与最终编码分开：预处理保留客户端 `stream`；HTTP/SSE 与原生 WS 的字段由实际出站编码器决定。官方 preview 不支持输出预算，因此省略 `max_output_tokens`、`max_completion_tokens`、`max_tokens`，不宣称可在 SIWC 上控制输出上限。

## 明确保留的取舍

- 保留本仓 Chat 和 Messages 转 Responses；SIWC 不支持独立 `/responses/compact`，选号与直接转发统一按不支持处理。Messages 的 Responses 文本摘要 fallback 不受此限制。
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

以下表格记录上一提交 `fb59589cb` 的验证，不作为再次复核后工作树的通过依据。环境：Windows、Go 1.26.12，所有后端测试从 `backend/` 执行并使用 `-tags=unit -p 2`。

| 命令或检查 | 实际结果 |
| --- | --- |
| `go test -tags=unit -p 2 ./internal/application/gateway -count=1 -timeout=240s` | 上一提交整包通过，187.175 秒 |
| `go test -tags=unit -p 2 ./internal/application/gateway -run '^TestSIWC\|^TestRestoreSIWC\|^TestClearSIWC\|^TestExtractSIWC' -count=1 -timeout=120s` | 通过，含真实 Forward 四格、原生 WS 双轮、WS→HTTP bridge、Messages、学习失败后下一次选号与成功清缓存 |
| `go test -tags=unit -p 2 ./internal/shared/apicompat ./internal/application/openaiws/... ./internal/application/upstream/openai ./internal/shared/openai -count=1 -timeout=180s` | 五个包全部通过 |
| `go test -tags=unit -p 2 ./internal/transport/http/handler -run 'SIWC\|OpenAIResponses\|OpenAIChatCompletions\|WebSocket' -count=1 -timeout=180s` | 通过，45.489 秒 |
| `go vet -tags=unit -assign=false -p 2 ./internal/application/gateway ./internal/shared/apicompat ./internal/transport/http/handler` | 通过；仓库已有 `gateway_accept_encoding_test.go` 自赋值检查不在本轮修改范围 |
| `tools/check-docs.sh`、`backend/scripts/check-source-layout.sh`、`backend/scripts/check-service-arch.sh` | 全部通过 |
| `gofmt -l`、`git diff --check`、来源 JSON 解析 | 通过 |

真实入口用例见 `openai_siwc_response_test.go`、`openai_siwc_search_ws_test.go`、`openai_siwc_messages_test.go`、`openai_siwc_routing_test.go`。这些测试使用本地模拟上游与本地 socket，未调用生产账号或付费模型。`CGO_ENABLED=0` 且本机未发现 C 编译器，本轮没有运行 Go race detector；互斥状态、交错失败/成功与连接隔离由行为测试覆盖，不等同于 race 验证。

能力缓存只减少已知重复能力失败；所有账号都缺同一能力时，缓存不会创造上游能力。本轮未部署、未推送，也未进行真实模型成功率 A/B。

## 再次复核的纠正

针对用户要求的“完整对应、减少补丁、不要给完美保证”，再次从比较基线审查到 `fb59589cb`，并交叉核对官方[preview 限制](https://developers.openai.com/siwc/token-sharing-open-source/preview-limitations)、[模型与推理端点](https://developers.openai.com/siwc/token-sharing-open-source/models-and-inference)。前次通过本地测试不代表适配完美，实际发现并修正以下问题：

| 确定问题 | 最终处理 | 行为证据 |
| --- | --- | --- |
| 保留 `max_output_tokens` 与官方 preview 限制冲突 | 统一出站删除该字段及两个旧别名；纠正文档原结论 | HTTP 普通/透传真实 Forward、Messages 转换、原生 WS socket 和 probe 的 wire 断言 |
| 原生 compact mock 成功被当成支持依据 | 依官方仅公布 Responses 的端点范围并采用 ranxi 的端点策略；领域能力固定已知不支持，出站再返回明确错误 | 高级/旧调度器混合账号选普通账号；SIWC-only 返回无 compact 账号；普通 Responses 仍可用；Messages 文本摘要 fallback 仍通过 |
| WS 只凭响应 ID 格式放行普通孤立回执 | 显式 ID 必须匹配当前连接成功交付的上一响应；自动推断也要求有该证明 | 未交付、foreign ID、显式匹配和池模式推断回归；旧测试补齐成功终态前置条件 |
| Codex continuation 全局/账号开关覆盖 SIWC | 在账号模式的统一开关处排除 SIWC，同时保留普通 OAuth 行为；数据库 SQL/Ent 的 429 豁免也保持同一账号边界；移除两个依赖 SIWC 误走 Codex prewarm 的旧测试 | 全局 force 和账号 override 均开启时，SIWC HTTP 不变成 Codex 上游 WS，外部锚点仍被拒绝；原生 WS 与 HTTP bridge 的错误码、用量测试保留 |
| Messages 能力失败已学习但选号前没有需求 | handler 在首次选号前注入需求；只在 `messages` 语义识别 Anthropic 图片与不透明工具块 | 图片、大工具结果、参数中伪造类型及 Responses 输入隔离测试；handler 注入位置经代码审阅，未新增该入口 HTTP 端到端 fixture |
| 缺失或错误 MIME 时搜索回程被跳过 | 有界增量识别 JSON/SSE，回放前缀并同步 Content-Type；不识别的协议返回错误 | 真实 Forward 四组合、JSON、`id:/retry:` SSE 首行、源关闭与未知协议错误回归 |
| 多值会话头只取首个别名 | `Session-Id/session_id` 所有大小写别名合计仅有一个值时才保留 | 不同别名、重复值、同名多值和大小写变体回归 |
| 搜索合并复制静态工具规范化 | 复用 `siwcToolDeclarations.explicit`，删除重复 helper 与 import，净删除 51 行 | 搜索/工具测试及整个 SIWC 专项回归 |

compact 限制是本项目依据已公布端点范围和参考实现作出的明确选择，不声称官方文档逐字列出了 `/responses/compact`。独立 Images API 也未获本轮真实授权验证，文档已移除其可用性保证。未从未列明的字段推测更多删除规则。

采用清单仍以本文模块对应表与 `sources.json` 的固定提交为准；没有移植默认有损摘录、纯文本 digest 自动续接、额外全局 socket registry 或多副本能力缓存。保留现有连接租约、完整独特工具结果和进程内能力缓存边界，不能将这些取舍说成“参考仓所有功能全部完成”。

再次复核后的真实验证：

| 范围与命令 | 结果 |
| --- | --- |
| gateway：`go test -json -tags=unit -p 2 ./internal/application/gateway -count=1 -timeout=240s` | 修正后的整包通过，183.473 秒；完整 JSON 日志在忽略的 `artifacts/siwc-recheck-20261225/gateway-after-isolation.jsonl` |
| SIWC 专项：`-run '^TestSIWC\|^TestRestoreSIWC\|^TestClearSIWC\|^TestExtractSIWC'` | 通过，3.380 秒 |
| domain、scheduler 两个整包：`go test -tags=unit -p 2 ./internal/domain ./internal/application/scheduler -count=1 -timeout=180s` | 通过，分别 0.158、0.852 秒 |
| handler：`-run 'SIWC\|OpenAIResponses\|OpenAIChatCompletions\|OpenAIGatewayMessages\|OpenAIMessages\|WebSocket'` | 通过，44.350 秒；不把未新增的 Messages handler 专项 fixture 说成已完成 |
| shared/apicompat、openaiws、openaiws/v2 整包 | 通过，分别 0.331、4.237、3.094 秒 |
| PostgreSQL/Redis 集成：`TESTCONTAINERS_RYUK_DISABLED=true go test -json -tags=integration -p 2 ./internal/infrastructure/repository -run 'TestAccountRepoSuite/TestCodexPrewarm429\|TestGroupRepoSuite/TestCodexPrewarm429' -count=1 -timeout=240s` | 通过，9.487 秒；包括新增 3 个 SIWC 用例及既有 2 个 429 回归，验证 SQL/Ent 与领域判断、分组容量和临时停调分类一致 |
| repository 单元回归：`go test -tags=unit -p 2 ./internal/infrastructure/repository -run 'SIWC\|CodexPrewarm\|Schedul' -count=1 -timeout=120s` | 通过，1.519 秒 |
| `go vet`、`gofmt -l`、`git diff --check`、docs/layout/servicearch 门禁 | 通过；gateway vet 沿用 `-assign=false` 排除未改动的已知自赋值检查，repository vet 使用默认检查 |

验收过程中出现过整包失败。JSON 复查明确定位到旧 SIWC Codex-prewarm 测试夹具：账号模式隔离后走 HTTP，但夹具没有 HTTP 上游；已移除该错误前提，并由独立的真实 Forward 隔离回归覆盖。最终整包在冻结后的网关代码上重新运行通过，失败日志没有作为成功依据。

PostgreSQL 集成首次因默认 Ryuk reaper 启动失败而未运行用例。仅在本次测试子进程临时设置 `TESTCONTAINERS_RYUK_DISABLED=true` 后，现有 Testcontainers 夹具完成建库、迁移和上述 5 个用例；JSON 日志在忽略的 `artifacts/siwc-recheck-20261225/repository-integration-no-reaper.jsonl`。主线程所创建的临时 Postgres/Redis 及失败夹具容器均按精确 ID 清理，没有改动现有业务服务。

数据库 auth_mode 使用 `LOWER(BTRIM(...))`，覆盖规范值及已测试的 ASCII 空格、大小写变体；不将它宣称为 Go `strings.TrimSpace` 对任意 Unicode 空白的完整等价实现。

仍未运行真实 SIWC 模型成功率 A/B、真实独立 Images API 或 Go race detector；未部署、未推送。以上本地模拟上游与 socket 验证不代表真实账号资格或额度。

## 第三轮根因复核

本轮没有把“没有绝对完美”包装成结论，而是继续对比 Dean/ranxi/kiss 固定源码并沿真实调用链复核。新增确定问题与处理如下：

| 根因 | 修复 | 复现/验证 |
| --- | --- | --- |
| 错误声明 `application/json` 但实际返回 SSE 时，回程按 JSON 解析并失败 | JSON MIME 也做有界前缀识别；识别为 SSE 后回放前缀并走同一工具恢复器 | `TestRestoreSIWCHTTPResponseSniffsSSEWithJSONMIME`、真实 tool_search Forward 回归 |
| legacy `previous_response_id` owner 直达路径没有经过 SIWC capability veto | 在 `selectLegacyAccountByPreviousResponse` 取得 owner 后先执行能力 veto，再回到普通选号 | `TestSIWCLegacyPreviousResponseVetoFallsBackToHealthyAccount` |
| 规范化先删 `max_tool_calls`，出站 dispatch 再从已改写 body 提取能力，导致拒绝无法学习 | dispatch 优先采用 handler/WS 上下文保存的原始能力 mask，body 仅作无上下文 fallback | `TestSIWCCapabilityDispatchUsesOriginalContextMaskAfterNormalization` |
| 能力扫描把 Anthropic `document` 当 UnsupportedInput；此前曾误把无依据的 `programmatic_tool_calling`、`apply_patch` 类型加入白名单 | 只在 Messages 语义把 `document` 归 Multimodal，Responses input 保持 UnsupportedInput；撤回伪造工具类型白名单，普通 `function` + `allowed_callers` 保持中性 | Extract 回归覆盖 document、伪造类型和 `allowed_callers` |
| duplicate-key 预检无深度/节点预算，递归遍历任意 caller schema | 增加 128 层、32768 节点硬预算；超限按 `ambiguous_input` 结束，不继续无界扫描 | `TestSIWCPlanRejectsOverDeepJSONBeforeUnboundedDuplicateScan` |

这轮没有把旧审查中已证明无反例的 WS lease、window boundary、server-side tool_search 取舍重新改写；专项链路复核仍通过。新增代码只处理确定反例，没有引入全局 registry、默认有损摘录或多副本缓存。

上一轮冻结工作树曾以 `go test -tags=unit -p 2 ./internal/application/gateway -count=1 -timeout=240s` 通过；本轮改动后的完整网关命令曾因 Windows 链接阶段 `VirtualAlloc errno=1455` 内存不足失败，随后使用 `GOMAXPROCS=2 -p 1` 的 SIWC/Restore 定向测试通过。当前仍未验证真实模型成功率、未来 SIWC 上游变更和 race detector。

后续复核补充：参考源码显示 `apply_patch` 是 `custom` 工具名、程序化调用通过普通工具的 `allowed_callers` 表达，不是独立 `tool.type`。因此不再把未知伪类型加入支持白名单；同时补充宽数组节点预算测试，并把前置 JSON 语法检查换为标准库 `json.Valid`，避免第三方解析器在业务预算之前承受无界嵌套递归。

本轮最终验证：`GOMAXPROCS=2 go test -tags=unit -p 1 ./internal/application/gateway -count=1 -timeout=240s` 通过，185.259 秒；handler 定向回归通过，45.172 秒；`go vet -tags=unit -assign=false -p 1`、`gofmt -l`、`git diff --check` 均通过。此前 `-p 2` 链接阶段的 `VirtualAlloc errno=1455` 仅为环境内存不足，已用低并发完整重跑确认逻辑通过。
