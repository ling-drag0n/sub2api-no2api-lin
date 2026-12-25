package gateway

import (
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const siwcSuccessfulTerminalKey = "openai_siwc_successful_terminal"

// 记录响应协议中的明确终态，最终调用者还须确认转换、写出及本次尝试均成功。
func observeSIWCSuccessfulTerminal(c *gin.Context, body []byte, stream bool) {
	if c == nil {
		return
	}
	if _, exists := c.Get(siwcCapabilityDispatchKey); !exists {
		return
	}
	response := gjson.ParseBytes(body)
	if stream {
		kind := response.Get("type").Str
		if kind != "response.completed" && kind != "response.done" {
			if kind == "response.failed" || kind == "response.incomplete" || kind == "error" {
				c.Set(siwcSuccessfulTerminalKey, false)
			}
			return
		}
		response = response.Get("response")
	} else if response.Get("status").Str != "completed" {
		return
	}
	success := response.IsObject() && response.Get("error").Type == gjson.Null &&
		(!response.Get("status").Exists() || response.Get("status").Str == "completed")
	c.Set(siwcSuccessfulTerminalKey, success)
}

func finishSIWCCapabilityAttempt(c *gin.Context, account *domain.Account, result *domain.OpenAIForwardResult, err error) {
	if c == nil || account == nil || !account.IsOpenAISIWC() {
		return
	}
	if err == nil && result != nil && !result.ClientDisconnect && !c.IsAborted() && c.GetBool(siwcSuccessfulTerminalKey) &&
		(c.Request == nil || c.Request.Context().Err() == nil) {
		ClearSIWCCapabilitySuccess(c, account)
	}
}
