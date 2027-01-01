package domain

import "time"

// CacheObservation 只持久化可比摘要和本轮事实。摘要不进入任何管理端或用户端 DTO。
type CacheObservation struct {
	Conversation string `json:"conversation,omitempty"`
	Session      string `json:"session,omitempty"`
	Key          string `json:"key,omitempty"`
	Tools        string `json:"tools,omitempty"`
	Prefix       string `json:"prefix,omitempty"`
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
	CompletedAt time.Time `json:"completed_at"`
	AccountID   int64     `json:"account_id"`
	Model       string    `json:"model"`
	TotalInput  int64     `json:"total_input"`
	CacheRead   int64     `json:"cache_read"`
	State       string    `json:"state"`
	Transport   string    `json:"transport,omitempty"`
}
