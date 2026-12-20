package gateway

import (
	"bytes"
	"fmt"
	"net/url"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/jsonview"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// 显式断点属于公开 Responses 协议。按本次实际出口判断，避免模型别名、
// SIWC、账号切换和自定义 /v1 中继误用 ChatGPT Codex 的规则。
func isCodexResponsesURL(targetURL string) bool {
	target, err := url.Parse(targetURL)
	if err != nil {
		return false
	}
	path := strings.TrimRight(target.Path, "/")
	return strings.HasSuffix(strings.TrimSuffix(path, "/compact"), "/backend-api/codex/responses")
}

// 只在协议定义的位置删除字段。工具参数、JSON Schema、用户正文及不透明的
// 工具结果均按原始字节保留。每次发送独立构造，绝不原地改写重试用的请求。
func normalizeCodexPromptCache(body []byte, account *domain.Account, targetURL string) ([]byte, error) {
	if account == nil || !account.IsOpenAIOAuth() || account.IsOpenAISIWC() {
		return body, nil
	}
	// 字段名全为 ASCII，Unicode 转义后必然包含 \u00。
	if !bytes.Contains(body, []byte(`"prompt_cache_breakpoint"`)) && !bytes.Contains(body, []byte(`\u00`)) {
		return body, nil
	}
	if !isCodexResponsesURL(targetURL) {
		return body, nil
	}
	if !gjson.ValidBytes(body) {
		return nil, fmt.Errorf("invalid Codex prompt cache request")
	}
	root := jsonview.ParseRaw(body)
	f := codexBreakpointFilter{source: body}
	f.object(root, "input")
	if f.out == nil {
		return body, nil
	}
	body = append(f.out, body[f.cursor:]...)
	// 移除断点后不再请求显式模式。独立的 TTL 和 prompt_cache_key 保持原样。
	options := root.Get("prompt_cache_options")
	if options.Get("mode").String() == "explicit" {
		if len(options.Map()) == 1 {
			return sjson.DeleteBytes(body, "prompt_cache_options")
		}
		return sjson.DeleteBytes(body, "prompt_cache_options.mode")
	}
	return body, nil
}

type codexBreakpointFilter struct {
	source []byte
	out    []byte
	cursor int
}

// 按文档顺序只走 request → input item → content/output part 三层。
// gjson 的键已解转义，Index 仍指向原文。一次拷贝跳过所有断点（含重复键），
// 避免对带大量历史消息的请求为每个断点重写整份 JSON。
func (f *codexBreakpointFilter) object(obj gjson.Result, child string) {
	if !obj.IsObject() {
		return
	}
	prevEnd := 0
	obj.ForEach(func(key, value gjson.Result) bool {
		end := value.Index + len(value.Raw)
		if key.Str == "prompt_cache_breakpoint" {
			start := key.Index
			if prevEnd != 0 {
				start, prevEnd = prevEnd, end // 连同前面的逗号
			} else {
				for end < len(f.source) && f.source[end] <= ' ' {
					end++
				}
				if end < len(f.source) && f.source[end] == ',' {
					end++ // 首字段连同后面的逗号
				}
			}
			if f.out == nil {
				f.out = make([]byte, 0, len(f.source))
			}
			f.out = append(f.out, f.source[f.cursor:start]...)
			f.cursor = end
			return true
		}
		prevEnd = end
		if child == "" || key.Str != child {
			return true
		}
		visit := func(_, item gjson.Result) bool {
			next := ""
			switch child {
			case "input":
				switch item.Get("type").Str {
				case "", "message":
					next = "content"
				case "function_call_output", "custom_tool_call_output":
					next = "output"
				}
			case "output":
				// 只处理 Responses 的工具结果内容块，业务对象内的同名字段不属于协议。
				switch item.Get("type").Str {
				case "input_text", "input_image", "input_file", "input_audio":
				default:
					return true
				}
			}
			f.object(item, next)
			return true
		}
		if value.IsArray() {
			value.ForEach(visit)
		} else if child == "input" && value.IsObject() {
			visit(gjson.Result{}, value)
		}
		return true
	})
}
