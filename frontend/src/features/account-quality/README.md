# Account Quality Share

`/monitor/quality/public` 只读展示公开的质量巡检快照。检测范围、题目、模型和调度策略由[管理端质量巡检](../admin-account-quality/README.md)配置。

- `data/datasources/accountQualityPublicDatasource.ts`：请求公开快照。
- `presentation/pages/AccountQualitySharePage.vue`：汇总、时间线和详情。优先展示历史点的强度，缺失时回退到快照设置；`default` 显示为「跟随模型默认值」，不是实际推理用量。

第二阶段 HTML/SVG 在 sandboxed iframe 中由前端浏览器渲染，历史记录保留 WebP 图片回退。流式回答不完整时仍分析已收到的代码，并在详情显示“输出被中断，分析可能错误”；账号总结果以文字题为准。完全没有回答、ID、匹配或预览的失败记录不展示在公开面板。
