# Admin Account Quality

账号质量巡检独立管理质量探测策略、自动处置、手动运行和结果快照。

- `data/dtos/accountQualityDtos.ts`: 质量设置、运行摘要和结果协议。
- `data/datasources/accountQualityDatasource.ts`: `/admin/account-quality` 请求 owner。
- `presentation/pages/AccountQualityPage.vue`: 加载及保存、运行摘要和结果分页。
- `presentation/widgets/AccountQualityResults.vue`: 巡检结果、阶段判定与行详情。窄屏按账号分行，展开查看完整错误、代码匹配及采集与注入的 Turn State。
- 结果表可按账号名或 ID 查询，用 `#123` 精确匹配。状态、文字题结果和处置可组合筛选。运行摘要和推理 Token 分布始终统计整轮。查询和轮询保留未保存的设置，列表筛选不影响手动巡检范围。
- `presentation/widgets/AccountQualitySettingsForm.vue`: 配置草稿、题目选择、范围与处置校验。

### 答题与自动处置

质量设置使用 `account_quality_settings`，运行状态使用 `account_quality_state`。检测范围 `account_scope` 默认保留 OpenAI/Gemini OAuth（可限定源分组）。管理员也可选所有支持答题的账号、指定分组，或提交最多 1000 个去重的账号 ID。范围内支持答题、状态为 `active` 且未过期的账号即使关闭调度也会复测。账号或本次模型冷却期间暂缓，过期后下一轮复测。排队后跳过与未启用的阶段分开显示。

检测模型可搜索内置建议、填写别名或留空使用账号默认值。建议从概览 `probe_platforms` 按 OAuth 范围及所选分组过滤，不查询各账号的授权清单。文字题和 SVG 共用模型及强度。`default` 表示跟随模型默认值，旧设置缺少强度时仍为 `medium`。选择不支持独立强度的平台时，表单展示并保存 `default`；切回支持的平台时保留未提交的档位草稿。

文字题可从概览接口的 `question_presets` 选糖果题（默认答案 21）或 Tibo，也可使用自定义题。题目和答案均可编辑，Tibo 预置的 True/False 答案支持布尔短答；其他答案去掉首尾空白后精确匹配。`quality_answer_outcome` 只反映答题对错，与 reasoning token 阈值、绘图判定和账号当前调度状态分开。

`action_mode` 三选一：

- `record`：仅记录答题结果，不按答案改变调度或分组。上游授权异常、限流和过载仍由独立的[健康处理](../../../../docs/REQUEST_LIFECYCLES.md#账号级质量监控与降智分组切换)接管。
- `switch_group` 按启用阶段的综合结果切组与恢复。已切入降智分组的账号继续复测，优先恢复原绑定，无标记且仅绑定降智分组时回到配置的源分组，保留人工改组。停调期间不切组也不恢复原绑定。
- `auto_pause` 强制开启文字题。连续答错达到阈值后尝试停调。任一启用分组缺少同平台可用替补时，处置列显示 `kept_last_account` 对应的说明，保留调度。连续答对达到阈值后默认只恢复探针停调的账号。异常或待确认不累计也不中断计数。换题、改答案、换模型或手动开关调度后重新计数，历史点保留。

「自动恢复手动停调的账号」对应 `auto_resume_manual`，默认关闭，只在 `auto_pause` 模式生效。开启后，明确手动停调的账号从下一轮开始按相同的恢复阈值计数。旧版没有记录停调来源，可选中原先手动停调的账号，再点一次「批量停止调度」。其他策略停调的账号仍只记录结果。保存为其他处置方式会关闭此选项。

### 运行与展示

手动巡检使用已保存的设置。运行期间页面每 5 秒更新进度、阶段和耗时，轮询不覆盖编辑草稿。`max_concurrent` 默认 4，上限 200。正在运行时新触发的轮次合并为一个待执行任务，当前轮次不中断。账号健康巡检使用独立的设置、状态和调度器。

文字题与 SVG 鹈鹕骑自行车画图题可分别配置。文字题等待和画图无输出等待默认 120 秒（可设 30–300 秒），画图开始流式输出后不再触发短超时。画图按 9 项 HTML/SVG 特征匹配 Model A，支持阈值和命中规则；浏览器使用 sandboxed iframe 预览，历史保留 WebP 回退。输出被中断时保留代码匹配结果并提示，账号总结果以文字题为准。完全为空的失败记录不进入 `/monitor/quality/public` 公开面板。

结果表保留每个阶段的状态、reasoning token 和完整分布。设置最低 token 阈值后，低于阈值的文字阶段标记为降智，缺失 token 时待确认。OpenAI OAuth 探测记录通过阶段响应中的 `X-Codex-Turn-State`；`inject_turn_state` 可独立打开，按账号从网关控制池随机注入。结果表分别显示采集值及注入值，原始值不进入公开页面。
