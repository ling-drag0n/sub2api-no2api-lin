//go:build unit

package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const compatChatCall = `{"role":"assistant","content":null,"tool_calls":[{"type":"function","id":"call_fixture","function":{"name":"read","arguments":"{}"}}]}`

func TestHTTPToolCompatSwitch(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		ids        []int64
		enabled    bool
	}{
		{"disabled", "off", nil, false},
		{"shadow", "shadow", nil, false},
		{"other_key", "on", []int64{100}, false},
		{"selected", "on", []int64{12, 99}, true},
		{"all", "on", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := &testutil.HttpUpstreamRecorder{Resp: httpToolResponse(toolRetryCompleted)}
			h, _ := compatHandler(t, u, tc.mode, tc.ids)
			status, wire := httpToolRequest(t, h, false, false, compatChatCall+","+toolRetryResult)
			if !tc.enabled {
				require.Equal(t, 400, status)
				require.Contains(t, wire, "function_call_output requires item_reference ids matching each call_id")
				require.Empty(t, u.Bodies)
			} else {
				require.Equal(t, 200, status, wire)
				require.Len(t, u.Bodies, 1)
				require.Equal(t, "function_call", gjson.GetBytes(u.LastBody, "input.0.type").Str)
				require.Equal(t, 1, strings.Count(string(u.LastBody), "already read once"))
			}
			before := len(u.Bodies)
			status, wire = httpToolRequest(t, h, false, true, toolRetryResult, compatReplace(t,
				`"input":[`, `"previous_response_id":"resp_parent","input":[`))
			require.Equal(t, 400, status)
			require.Contains(t, wire, "previous_response_id is only supported on Responses WebSocket v2")
			require.Len(t, u.Bodies, before)
		})
	}
}

func TestHTTPToolCompatSingleResultRestoresOnlyWhenEnabled(t *testing.T) {
	// item.id 与原生 call_id 是两个不同的标识，恢复后都应原样保留。
	parent := strings.Replace(toolRetryParent, `"id":"fc_fixture"`, `"id":"fc_other_item"`, 1)
	for _, mode := range []string{"off", "shadow", "on"} {
		t.Run(mode, func(t *testing.T) {
			u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{
				httpToolResponse(parent), httpToolResponse(toolRetryCompleted),
			}}
			h, _ := compatHandler(t, u, mode, nil)
			single := compatReplace(t, "["+toolRetryResult+"]", toolRetryResult)
			if mode == "on" {
				status, wire := httpToolRequest(t, h, false, true, toolRetryResult, single)
				require.Equal(t, http.StatusBadRequest, status, wire)
				require.Contains(t, wire, "Missing tool call history")
				require.Empty(t, u.Bodies)
			}
			status, wire := httpToolRequest(t, h, false, true, httpToolFirst)
			require.Equal(t, http.StatusOK, status, wire)
			status, wire = httpToolRequest(t, h, false, true, toolRetryResult, single)
			require.Equal(t, http.StatusOK, status, wire)
			require.Len(t, u.Bodies, 2)
			if mode == "on" {
				items := gjson.GetBytes(u.LastBody, "input")
				require.Len(t, items.Array(), 4)
				require.Equal(t, "read fixture", items.Get("0.content").Str)
				require.Equal(t, "function_call", items.Get("2.type").Str)
				require.Equal(t, "function_call_output", items.Get("3.type").Str)
				require.Equal(t, "fc_other_item", items.Get("2.id").Str)
				require.Equal(t, "call_fixture", items.Get("2.call_id").Str)
				require.Equal(t, items.Get("2.call_id").Str, items.Get("3.call_id").Str)
				require.Equal(t, 1, strings.Count(items.Raw, "already read once"))
				return
			}
			require.NotContains(t, string(u.LastBody), "read fixture")
			require.NotContains(t, string(u.LastBody), "looking now")
		})
	}
}

func TestHTTPToolCompatHotSwitchIsolation(t *testing.T) {
	for _, mode := range []string{"off", "shadow", "other_key", "off_then_on"} {
		t.Run(mode, func(t *testing.T) {
			u := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{
				httpToolResponse(toolRetryParent), httpToolResponse(toolRetryCompleted),
			}}
			h, settings := compatHandler(t, u, "off", nil)
			switch mode {
			case "other_key":
				setCompatMode(t, settings, "on", []int64{100})
			case "off_then_on":
				setCompatMode(t, settings, "on", nil)
			default:
				setCompatMode(t, settings, mode, nil)
			}
			status, wire := httpToolRequest(t, h, false, true, httpToolFirst)
			require.Equal(t, 200, status, wire)
			if mode == "off_then_on" {
				setCompatMode(t, settings, "off", nil)
			}
			setCompatMode(t, settings, "on", nil)
			status, wire = httpToolRequest(t, h, false, true, toolRetryResult)
			require.Equal(t, 400, status, wire)
			require.NotContains(t, wire, "read fixture")
			require.Len(t, u.Bodies, 1)
			setCompatMode(t, settings, "off", nil)
			status, wire = httpToolRequest(t, h, false, false, compatChatCall+","+toolRetryResult)
			require.Equal(t, 400, status)
			require.Contains(t, wire, "function_call_output requires item_reference")
			require.Len(t, u.Bodies, 1)
		})
	}
}

func TestHTTPToolCompatUsesOriginalWireWhenInactive(t *testing.T) {
	for _, stream := range []bool{false, true} {
		var original string
		for _, mode := range []string{"off", "shadow", "other_key"} {
			u := &testutil.HttpUpstreamRecorder{Resp: httpToolResponse(toolRetryCompleted)}
			var ids []int64
			if mode == "other_key" {
				mode, ids = "on", []int64{77}
			}
			h, _ := compatHandler(t, u, mode, ids)
			status, wire := httpToolRequest(t, h, stream, false, toolRetryCall+","+toolRetryResult)
			require.Equal(t, 200, status, wire)
			require.Len(t, u.Bodies, 1)
			if original == "" {
				original = string(u.LastBody)
			} else {
				require.JSONEq(t, original, string(u.LastBody))
			}
		}
	}
}
