package gateway

import (
	"crypto/sha256"
	"fmt"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// 只认客户端声明的线程或会话。内容前缀和 prompt_cache_key 仅参与调度。
func httpWSSessionIdentity(c *gin.Context, body []byte) string {
	seed := codexConversationSeed(c, openAIRequestBodyFieldView(c, body, "client_metadata"), "")
	if seed == "" {
		return ""
	}
	hash, _ := gatewayprotocol.DeriveOpenAISessionHashes(seed)
	return hash
}

func codexConversationSeed(c *gin.Context, metadata gjson.Result, inheritedTurn string) string {
	session, thread, lane := codexClientConversation(c, metadata, inheritedTurn)
	kind, id := "thread", thread
	if id == "" {
		kind, id = "session", session
	}
	if id == "" {
		return ""
	}
	return fmt.Sprintf("%s:%q:%q", kind, id, lane)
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
