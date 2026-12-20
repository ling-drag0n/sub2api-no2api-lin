# Update

本包拥有本机版本检查、允许的回退版本列表、签名验证、安全下载、归档解包和二进制安装。`wire.go` 注入当前构建信息并提供独立 ProviderSet；仓储与 GitHub 下载端口定义于 `internal/ports`，共享发布值对象在 `internal/domain`。

更新服务将 `releaseRepository` 同时传给 GitHub 客户端和缓存端口，避免复用其他仓库的版本和下载链接。集群发布通过消费方接口调用 `ResolveReleaseVersion` 与 `InstallVersion`，安装完成后的发布状态由 cluster 包管理。二进制安装仍校验签名和摘要，启用条件见[发布说明](../../../../.github/RELEASE_SECURITY.md)。

容器镜像设置 `SUB2API_CONTAINER=true`，启动时映射为 `build_type=docker`。此模式只返回当前版本，不查询二进制 Release；更新和回退由部署端切换镜像，服务端拒绝原地替换二进制，包括集群安装。

验证：在 `backend/` 运行 `go test -race -tags=unit ./internal/application/update/...`；测试使用临时文件和测试签名，不执行真实服务器更新。
