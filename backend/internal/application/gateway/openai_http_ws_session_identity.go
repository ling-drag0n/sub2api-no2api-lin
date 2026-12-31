package gateway

import (
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// 只认客户端声明的线程或会话。内容前缀和 prompt_cache_key 仅参与调度。
func httpWSSessionIdentity(c *gin.Context, body []byte) string {
	flat := gatewayprotocol.OpenAIRequestBodyIndexFor(c, body).Lookup("client_metadata")
	turn := gjson.Parse(flat.Get("x-codex-turn-metadata").String())
	header := gjson.Parse(c.GetHeader(openaiws.OpenAIWSTurnMetadataHeader))
	field := func(key string) string {
		return gatewayprotocol.FirstNonEmptyString(turn.Get(key).Str, flat.Get(key).Str, header.Get(key).Str)
	}
	kind, id := "thread", gatewayprotocol.FirstNonEmptyString(field("thread_id"), c.GetHeader("thread-id"), c.GetHeader("thread_id"))
	if id == "" {
		kind, id = "session", gatewayprotocol.FirstNonEmptyString(field("session_id"), gatewayprotocol.ExplicitOpenAIHeaderSessionID(c))
	}
	if id == "" {
		return ""
	}
	var lane string
	switch requestKind := strings.ToLower(field("request_kind")); requestKind {
	case "", "turn", "prewarm", "compaction":
		if kind == "session" {
			if agent := gatewayprotocol.FirstNonEmptyString(flat.Get("x-openai-subagent").Str, c.GetHeader("x-openai-subagent")); agent != "" {
				lane = "subagent=" + strings.ToLower(agent)
			}
		}
	default:
		lane = "kind=" + requestKind
	}
	hash, _ := gatewayprotocol.DeriveOpenAISessionHashes(fmt.Sprintf("%s:%q:%q", kind, id, lane))
	return hash
}

func httpWSAccountIdentity(account *domain.Account) string {
	if account.IsOpenAISIWC() {
		return fmt.Sprintf("%d:siwc:%q", account.ID, account.GetCredential("siwc_subject"))
	}
	return fmt.Sprintf("%d:%q:%q", account.ID, account.CodexVirtualClientKey(), account.GetCredential("chatgpt_account_id"))
}

// 普通 OAuth 的显式 parent 可由同组同用户的其他 Key 续接。
// SIWC 必须回到原握手，归属与 socket 一样按 Key 隔离。
func httpWSResponseOwner(key *domain.APIKey, account *domain.Account) string {
	if key == nil || key.ID <= 0 {
		return ""
	}
	userID := key.UserID
	if key.User != nil {
		if userID != 0 && userID != key.User.ID {
			return ""
		}
		userID = key.User.ID
	}
	if userID <= 0 {
		return ""
	}
	scope := fmt.Sprintf("%d:%d:%s", gatewayprotocol.DerefGroupID(key.GroupID), userID, httpWSAccountIdentity(account))
	if account.IsOpenAISIWC() {
		scope += fmt.Sprintf(":k%d", key.ID)
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(scope)))
}
