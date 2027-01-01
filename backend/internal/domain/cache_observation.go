package domain

import "time"

// CacheObservation 只持久化可比摘要和本轮事实。摘要不进入任何管理端或用户端 DTO。
type CacheObservation struct {
	WSFallback   string `json:"ws_fallback,omitempty"`
	Conversation string `json:"conversation,omitempty"`
	Session      string `json:"session,omitempty"`
	Key          string `json:"key,omitempty"`
	Tools        string `json:"tools,omitempty"`
	Prefix       string `json:"prefix,omitempty"`
	Instructions string `json:"instructions,omitempty"`
	Format       string `json:"format,omitempty"`
	// 入站与实际出站分别跨轮比较，协议转换本身不表示前缀变化。
	ClientKey          string                    `json:"client_key,omitempty"`
	ClientPrefix       string                    `json:"client_prefix,omitempty"`
	ClientTools        string                    `json:"client_tools,omitempty"`
	ClientInstructions string                    `json:"client_instructions,omitempty"`
	KeySource          string                    `json:"key_source,omitempty"`
	AffinitySource     string                    `json:"affinity_source,omitempty"`
	StickyHit          string                    `json:"sticky_hit,omitempty"`
	AccountSwitches    int                       `json:"account_switches,omitempty"`
	DispatchAttempts   int                       `json:"dispatch_attempts,omitempty"`
	Mode               string                    `json:"mode,omitempty"`
	Plan               string                    `json:"plan,omitempty"`
	ConnectionReused   *bool                     `json:"connection_reused,omitempty"`
	Upstream           *UpstreamCacheDiagnostics `json:"upstream,omitempty"`
	// 网关实际出站、完成的 Unix 微秒；异步入账时间不参与轮次排序。
	StartedAt   int64  `json:"started_at,omitempty"`
	CompletedAt int64  `json:"completed_at,omitempty"`
	Route       string `json:"route"`
	Transport   string `json:"transport,omitempty"`
	State       string `json:"state"`
}

// CacheComparison 仅包含可展示的上轮信息及差异，不包含任何摘要。
type CacheComparison struct {
	Previous  *PreviousCacheTurn `json:"previous,omitempty"`
	Changed   []string           `json:"changed,omitempty"`
	Unchanged []string           `json:"unchanged,omitempty"`
}

type PreviousCacheTurn struct {
	Route           string    `json:"route,omitempty"`
	Mode            string    `json:"mode,omitempty"`
	KeySource       string    `json:"key_source,omitempty"`
	ServiceTier     *string   `json:"service_tier,omitempty"`
	ReasoningEffort *string   `json:"reasoning_effort,omitempty"`
	CompletedAt     time.Time `json:"completed_at"`
	AccountID       int64     `json:"account_id"`
	Model           string    `json:"model"`
	TotalInput      int64     `json:"total_input"`
	CacheRead       int64     `json:"cache_read"`
	State           string    `json:"state"`
	Transport       string    `json:"transport,omitempty"`
}
