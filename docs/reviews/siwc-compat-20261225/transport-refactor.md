# SIWC 传输与工具适配重构

本轮在 `fix/siwc-compat-review` 分支重审前两次 SIWC 改动。输入处理、客户端搜索转换和回程恢复按同一请求及连接状态贯通，保留本项目的调度、计费和连接租约边界。本文记录源码对应、取舍与本地测试，不代表生产成功率结论。

## 来源版本

[sources.json](sources.json) 分开保存固定审阅提交与本轮核查到的远程默认分支 HEAD。DeanZFC、Wei-Shaw 的两者相同；ranxi2001、kiss-kedaya、no2api 的远程 HEAD 已前进，指定 SIWC 核心文件与审阅提交之间无差异。这里的“无差异”仅指下列检查路径，不代表整仓没有变化。

| 来源 | 固定审阅提交 | 核查到的远程 HEAD | 核心检查路径 |
| --- | --- | --- | --- |
| DeanZFC/sub2api-custom | `9db5762d` | `9db5762d` | `backend/internal/service/openai_siwc_*.go` |
| ranxi2001/sub2api | `63fc7015` | `7a7f5227` | `openai_siwc_gateway.go`、`_headers.go`、`_errors.go` |
| kiss-kedaya/sub2api | `d9409483` | `bbf41499` | `openai_siwc_capability.go`、`openai_siwc_failover_test.go` |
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
| 第三轮把已删除 `max_tool_calls` 无法学习误判为缺陷，改用原始请求 mask | **该处理已撤回**：未发送的字段不构成学习或成功证据；dispatch 只从最终出站 body 提取能力 | 见下节实际出站快照回归 |
| 能力扫描把 Anthropic `document` 当 UnsupportedInput；参考实现对独立 `programmatic_tool_calling`、`apply_patch` 类型存在差异 | 只在 Messages 语义把 `document` 归 Multimodal，Responses input 保持 UnsupportedInput；没有真实 wire 证据时不扩大现有工具类型范围，普通 `function` + `allowed_callers` 保持中性 | Extract 回归覆盖 document、独立工具类型和 `allowed_callers` |
| duplicate-key 预检递归遍历 caller schema；第三轮又加入 128 层、32768 节点限制 | **全树扫描及任意节点门槛已撤回**：只检查本地解释的协议对象，schema、参数和对象型工具结果内部保持 opaque | 见下节合法大结果与深 schema 回归 |

第三轮没有重写此前未构成确定缺陷的 WS lease、window boundary、server-side tool_search，也没有引入全局 registry、默认有损摘录或多副本缓存。其中 mask 和全树预算的判断已在第四轮纠正，以第四轮为最终取舍。

上一轮冻结工作树曾以 `go test -tags=unit -p 2 ./internal/application/gateway -count=1 -timeout=240s` 通过；本轮改动后的完整网关命令曾因 Windows 链接阶段 `VirtualAlloc errno=1455` 内存不足失败，随后使用 `GOMAXPROCS=2 -p 1` 的 SIWC/Restore 定向测试通过。当前仍未验证真实模型成功率、未来 SIWC 上游变更和 race detector。

后续复核补充：曾以其他适配项目中的表达方式断言上述独立类型属于“伪类型”，该依据不足。Dean 工具规范化和 kiss 能力分类的白名单不同，不能据此反推统一的官方支持范围。本仓维持现有 `function`/`custom`/`namespace` 与网页搜索契约，不在本轮扩大工具范围。标准库 `json.Valid` 的前置语法和嵌套检查继续保留；节点预算则由下节的协议范围检查取代。

本轮最终验证：`GOMAXPROCS=2 go test -tags=unit -p 1 ./internal/application/gateway -count=1 -timeout=240s` 通过，185.259 秒；handler 定向回归通过，45.172 秒；`go vet -tags=unit -assign=false -p 1`、`gofmt -l`、`git diff --check` 均通过。此前 `-p 2` 链接阶段的 `VirtualAlloc errno=1455` 仅为环境内存不足，已用低并发完整重跑确认逻辑通过。

## 第四轮：纠正取舍依据与实际请求语义

本节针对 `911ee8c48` 再复核；以上第三轮通过结果不作为本节新改动的验收证据。

### 源码逐项对应

以下来源均固定为 Dean `9db5762d198fc08956948568743850b7d0dbd939`，来源文件位于 `backend/internal/service/`，目标文件位于 `backend/internal/application/gateway/`。

| 来源行为与位置 | 目标 | 取舍 |
| --- | --- | --- |
| `openai_siwc_input.go:25,168` 的输入、内容归一与工具配对 | `openai_siwc_input.go` | 采用规则；保留本仓原始 JSON、长 call ID、Chat 别名及结构化结果；duplicate 检查限于协议对象，不扫描调用方数据树 |
| `openai_siwc_agent.go` 的 agent 内容适配 | `openai_siwc_agent.go` | 纯文本与合法媒体按顺序保留；`encrypted_content` 始终视为原生 opaque payload，在原位置替换固定 truthful marker，不解密、不猜测、不透传；无可见文本/媒体的 opaque 历史明确拒绝 |
| `openai_siwc_tools.go:14` 的静态声明和搜索载体处理 | `openai_siwc_tools.go` | 采用函数迁移、additional_tools 合并、namespace 成员与冲突判定；保持错误脱敏、语义改写标记，不整体覆盖网关 |
| `openai_siwc_history_reduction.go:43,94` 的重复输出与回合边界 | `openai_siwc_history.go` | 采用显式 dedup 和完整旧回合判定；不默认开启 excerpt、不丢独特结果、不另建全局历史缓存 |

这四组未发现新的、能给出最小反例的来源规则缺失；不把“未发现”解释为完整生产兼容或成功率保证。

### 最新远端核验

`2026-12-25T22:30:33Z` 再次对五仓执行 `git ls-remote --symref origin HEAD`，全部成功；缺失的 ranxi/kiss 远端对象已 fetch 到参考仓，仅更新对象和引用，保留固定审阅工作树。`git diff PIN REMOTE -- ':(glob)**/*siwc*'` 均为空，不将旧 pin 冒充远端 HEAD。

另外检查相关共享管线：no2api `5ee4710c` 的 `openai_encrypted_content_lineage.go:20-82`、`openai_gateway_forward_http.go:227-257` 新增失效密文摘要缓存、定点剥离和重试；它没有 SIWC 专属兼容证明。本仓 `openai_gateway_forward_http.go:242` 则显式将 SIWC 排除在旧密文删除重试之外。本轮不照搬该通用恢复路径，保留 opaque 历史和不自动重放边界；该决定与“SIWC 命名文件没有增量”分开记录。

### 两处确定性纠正

1. **选前需求不等于出站证据。** handler 的原始 mask 只用于选号；规范化后的最终 body 才用于记录本次发送、学习和成功清除。已移除的 `max_tool_calls`、已转换成普通 message 的 `agent_message` 不再污染缓存；原始上下文为纯文本也不能遮蔽实际 wire 中的图片或网页搜索。
2. **协议检查不等于任意数据树检查。** 第三轮约 374 KB、11000 个文本内容块的合法工具结果，因为全树超过 32768 节点被报为 `ambiguous_input`。删除该任意门槛；仍在 map 解码前检查 root、输入项、内容块、工具声明、namespace 成员及被本地解释的选择器/配置对象重键，避免首值/末值解析差异。普通 schema、arguments 和对象型 output 内部不递归。

新增回归先在旧实现上执行：大工具结果在普通/透传、流式/非流式八组合全部复现失败；大 schema 同样失败。改动后重新执行通过，且新增四组合真实 Forward 成功回程，证明只清除最终 wire 实际包含的能力，不以 helper 自调用代替真实链路。

### 撤回没有来源支持的判断

- ranxi `openai_siwc_errors.go:17-42` 只包含 `403/502` 资格拒绝，不含 `424` 能力拒绝。
- kiss `openai_gateway_upstream_errors.go:719-725` 的能力拒绝限定 `400`；其 `openai_siwc_failover_test.go:33-35` 明确排除 `424 + unsupported_capability`。
- 因此本轮不改本仓 `424` 分类，不把旧代理报告当源码证据，也不新增自动换号或重放。

### 本轮冻结后验收

环境仍为 Windows、Go 1.26.12，测试子进程临时设置 `GOMAXPROCS=2`，使用 `-tags=unit -p 1`。只改两个生产文件、两个测试文件和本审查文档/来源台账，没有改 schema、repository、配置或依赖。

| 命令/检查 | 实际结果 |
| --- | --- |
| `go test -tags=unit -p 1 ./internal/application/gateway -run '^TestSIWC\|^TestRestoreSIWC\|^TestClearSIWC\|^TestExtractSIWC' -count=1 -timeout=120s` | 通过，2.692 秒 |
| `go test -tags=unit -p 1 ./internal/application/gateway -count=1 -timeout=240s` | 整包通过，186.416 秒 |
| `go test -tags=unit -p 1 ./internal/shared/apicompat ./internal/application/openaiws/... ./internal/domain ./internal/application/scheduler -count=1 -timeout=180s` | 五个包全部通过，分别 0.314、3.143、6.385、0.137、0.278 秒 |
| `go test -tags=unit -p 1 ./internal/transport/http/handler -run 'SIWC\|OpenAIResponses\|OpenAIChatCompletions\|OpenAIGatewayMessages\|OpenAIMessages\|WebSocket' -count=1 -timeout=180s` | 通过，44.779 秒 |
| `go vet -tags=unit -assign=false -p 1 ./internal/application/gateway ./internal/shared/apicompat ./internal/transport/http/handler` | 通过；沿用前轮对未改动自赋值测试的排除，不声称默认全检查通过 |
| `go run ./scripts/servicearch` | 通过：64/64 root files，无反向依赖 |
| docs、source-layout、`gofmt -l`、`git diff --check`、来源 JSON 解析 | 通过 |

独立 Standards/Spec 复核未发现本轮新的确定缺陷。Standards 提醒未来扩展协议类型时同步维护重键检查范围；当前没有相应可达反例，不为此再加表驱动框架。

未重跑 PostgreSQL 集成或 race detector；未调用真实账号或付费模型，未做成功率 A/B，未部署、未推送。本地测试证明上述确定性误伤和缓存语义回归已修正，不证明上游资格、额度或完整生产兼容。

## 第五轮：已交付长响应后的 WS 续接

本轮以 `239f752cd` 为冻结起点，分别审查成功终态、工具语义、多模态、能力路由与代码标准。首先复现一处前轮未覆盖的真实故障：

```text
上游 response.completed（长正文 / 较多内容块）
  -> 已成功写到当前客户端
  -> siwcUniqueSearchFrame 因 1 MiB / 4096 节点 / 12 层返回 false
  -> lastID 被清空
  -> 同一客户端携刚收到的 previous_response_id 续接
  -> 本地 unresolved_reference，第二轮没有发到上游
```

### 来源解剖与最小改法

- Dean 固定提交 `9db5762d` 的 `openai_siwc_transport.go:245-275` 用 `siwcContinuationResponseID` 检查终态身份，没有把完整响应正文放进文本摘要预算。
- 同提交 `openai_siwc_continuation.go:18-53` 的 `siwcUniqueFrame` 另有 1 MiB/节点/深度预算，用于可选文本历史和搜索证明。本仓此前将这个不同职责的函数复用到所有 WS 响应 ID 留存，这是移植范围错误。
- 改为 `siwcUnambiguousTerminalEnvelope`：保留标准 JSON/UTF-8、根对象与 response 对象重键检查；不遍历正文、参数和扩展数据树。搜索调用证明额外检查每个 output 项外壳的重键，并保留原有最多 64 个小 ID 的缓存边界。
- 不提高阈值，不新增全局缓存，不改变外部响应 ID、失败终态、写出失败与连接隔离规则，也不改传输帧大小配置。两个生产文件合计净减少 18 行。

### 已取得的红绿证据

- 新增 `openai_siwc_continuation_delivery_test.go`，大于 1 MiB 的正文、1400 个合法文本内容块，分别测试普通请求和客户端搜索。
- 在原实现上，四个连接状态用例均丢失 lastID；两个真实 WS 双轮用例均成功收到首轮终态，但第二轮被本地关闭、没有出站。
- 修改后上述六组合与既有搜索证明、重复字段、失败终态、写出失败和连接隔离用例通过，定向命令耗时 3.025 秒。另增加六种非法/重键终态外壳回归，待统一冻结后验证。

本节其余复核与完整验证待收口记录；不引用上一轮整包结果冒充本轮验收。

## 第五轮补充：能力边界、媒体和历史保护

- **owner 续接路径**：`resolveAccountByPreviousResponseIDForCapability` 在返回绑定账号前执行 SIWC capability veto。绑定不删除、不提前占用槽位；命中短期能力缓存时回到普通调度。legacy 与 advanced scheduler 均有真实回归，普通 OAuth 不改变。
- **规范化后的选前能力**：原始请求需求仍用于建立上下文，但 SIWC 账号真正做 veto 时按同一 transport 的 `prepareSIWCRequestPlan` 计算规范化 mask。这样已删除的 `max_tool_calls`、已转换的 `agent_message` 不会把账号错误挡掉；dispatch 仍以最终出站 body 为证据。
- **媒体**：Responses `function_call_output`/`custom_tool_call_output` 的数组媒体、Anthropic `tool_result` 直接 image/document，以及 Chat tool/function 结果中的 image/file 均有最小回归。对象型 tool output、参数、schema 和 tool-use 输入内部仍不递归，避免把调用方 opaque 数据误判为能力。
- **历史保护**：agent_message 标记不再依赖诊断 512 项上限；HTTP 预处理在完整原始 input 上设置保护标记，历史 dedup 不会因 agent_message 位于诊断窗口之后而跨回合修改工具结果。

上述改动均以固定源码和本地 mock 反例为依据；未调用真实账号，不宣称生产成功率或“完美”。

## 第六轮：删除确认冗余的防御代码

本轮只删除了两处能证明不改变协议语义的冗余：

1. `openai_siwc_response.go`：未知 MIME 已经完成一次前缀识别后，不再对同一回放 body 第二次 sniff；明确声明为 `application/json` 的响应仍会做一次 JSON-MIME→SSE 兼容识别。
2. `restoreSIWCJSONResponseBody`：JSON 已完整读取、恢复并重建 body 后，不再把 `Close()` 的非关键错误当成响应内容失败；读取/解析/大小错误仍然返回。

同时补上一个真实 SIWC 隔离漏点：WS ingress 的下一轮会重新调用 `setOpenAICodexRoutingHint`，该函数现明确跳过 SIWC，只删除残留 hint，不再合成 Codex routing header。

没有删除以下看似“防御”的代码：工具配对、previous-response owner 校验、能力版本保护、WS 写出后提交续接状态、协议 envelope 重键检查。这些都有可达错误或跨账号污染反例，删除会改变成功路径或安全边界。

### 第五轮冻结验证

| 命令 | 结果 |
| --- | --- |
| `go test -tags=unit -p 1 ./internal/application/gateway -count=1 -timeout=300s` | 通过 |
| `go test -tags=unit -p 1 ./internal/shared/apicompat ./internal/application/openaiws/... ./internal/domain ./internal/application/scheduler -count=1 -timeout=180s` | 全部通过 |
| `go test -tags=unit -p 1 ./internal/transport/http/handler -run 'SIWC\|OpenAIResponses\|OpenAIChatCompletions\|OpenAIGatewayMessages\|OpenAIMessages\|WebSocket' -count=1 -timeout=180s` | 通过，43.968 秒 |
| `go vet -tags=unit -assign=false -p 1 ./internal/application/gateway ./internal/shared/apicompat ./internal/transport/http/handler` | 通过 |
| `tools/check-docs.sh`、`backend/scripts/check-source-layout.sh`、`git diff --check` | 通过 |

全包回归中曾捕获并修正一处非 SIWC API-key WS 元数据回归：Codex projection 的 SIWC 排除不能改变 API-key 原有的 metadata staging；修正后完整网关包再次通过。未运行 race、PostgreSQL 集成、真实模型 A/B，未部署、未推送。

## 第七轮：闭合上游支持族漏项

用户反馈的上游错误明确列出 `compaction_trigger` 和 timing items。复核发现本仓
请求白名单和能力扫描漏掉了这两个真实 input item 类型，导致它们要么在本地被
提前拒绝，要么被能力层误标为 `UnsupportedInput`。本轮在
`openai_siwc_input.go`、`openai_siwc_capability.go` 和诊断类型表同步加入
`compaction_trigger`、`timing`；不放行 MCP、local shell 或泛化 `tool_call`。

新增回归覆盖 HTTP/WS compaction trigger、timing item 的最终 wire 保留，以及
既有不支持 item 的发送前拒绝。`GOMAXPROCS=2 go test -tags=unit -p 1
./internal/application/gateway -count=1 -timeout=240s` 通过（185.863 秒）。
这闭合了该错误文本对应的确定性协议缺口，但未替代真实 SIWC 账号的成功率 A/B。
