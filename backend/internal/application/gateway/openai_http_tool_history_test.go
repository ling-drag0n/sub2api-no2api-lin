//go:build unit

package gateway

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	historyCallA = `{"type":"function_call","id":"fc_123","call_id":"call_A","name":"read","arguments":"{\"n\":1234567890123456789}"}`
	historyCallB = `{"type":"function_call","id":"fc_456","call_id":"call_B","name":"write","arguments":"{}"}`
	historyOutA  = `{"type":"function_call_output","call_id":"call_A","output":"result A"}`
	historyOutB  = `{"type":"function_call_output","call_id":"call_B","output":"result B"}`
)

func TestHTTPToolHistoryAtomicClaim(t *testing.T) {
	var history httpToolHistory
	var key httpToolScope
	first, _ := history.begin(key, nil)
	second, _ := history.begin(key, nil)
	pending := &httpToolSnapshot{accountID: 7}
	history.finish(key, second, pending)
	history.finish(key, first, &httpToolSnapshot{accountID: 8})
	require.Same(t, pending, history.lookup(key), "a late response must not overwrite the newer turn")

	var wg sync.WaitGroup
	var claims atomic.Int32
	for range 32 {
		wg.Go(func() {
			slot, ok := history.begin(key, pending)
			if ok {
				claims.Add(1)
				history.finish(key, slot, nil)
			}
		})
	}
	wg.Wait()
	require.EqualValues(t, 1, claims.Load())
	require.Nil(t, history.lookup(key))
}

func TestHTTPToolHistoryBoundsAndExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var history httpToolHistory
		pending := &httpToolSnapshot{accountID: 7}
		first, _ := history.begin(httpToolScope{}, nil)
		time.Sleep(httpToolHistoryTTL + time.Second) // 长请求不应消耗用户执行工具的时间
		history.finish(httpToolScope{}, first, pending)
		for i := 1; i < httpToolHistorySessions; i++ {
			key := httpToolScope{byte(i)}
			slot, ok := history.begin(key, nil)
			require.True(t, ok)
			require.NotNil(t, slot)
			history.finish(key, slot, pending)
		}
		slot, allowed := history.begin(httpToolScope{255}, nil)
		require.True(t, allowed, "capacity may disable recording but not a regular request")
		require.Nil(t, slot)
		time.Sleep(httpToolHistoryTTL - time.Nanosecond)
		require.Same(t, pending, history.lookup(httpToolScope{}))
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		require.Empty(t, history.slots)
		_, allowed = history.begin(httpToolScope{}, pending)
		require.False(t, allowed)
	})
}

func TestHTTPToolHistoryRestoresOnlyExactRounds(t *testing.T) {
	const reasoning = `{"type":"reasoning","id":"rs_1","encrypted_content":"encrypted","summary":[]}`
	const refs = `{"type":"item_reference","id":"fc_123"},{"id":"fc_456"}`
	const results = historyOutB + `,` + historyOutA
	snapshot := buildHTTPToolSnapshot(gjson.Parse(`"first"`), `[`+reasoning+`,`+historyCallA+`,`+historyCallB+`]`)
	require.NotNil(t, snapshot)
	for _, items := range []string{results, refs + `,` + results, `{"id":"rs_1"},` + refs + `,` + results} {
		restored, ok := snapshot.restore([]byte(`{"input":[` + items + `],"extra":1234567890123456789}`))
		require.True(t, ok)
		require.Equal(t, `{"input":[{"type":"message","role":"user","content":"first"},`+reasoning+`,`+historyCallA+`,`+historyCallB+`,`+results+`],"extra":1234567890123456789}`, string(restored))
	}
	for name, items := range map[string]string{
		"partial":          historyOutA,
		"unknown":          strings.Replace(results, "call_B", "call_C", 1),
		"duplicate":        results + `,` + historyOutA,
		"duplicate_field":  strings.Replace(results, `"call_B"`, `"call_B","call_id":"call_C"`, 1),
		"duplicate_item":   strings.Replace(results, `"call_B"`, `"call_B","id":"rs_1"`, 1),
		"partial_refs":     `{"id":"fc_123"},` + results,
		"inexact_history":  `{"id":"rs_1"},{"id":"fc_456"},` + results,
		"reordered_items":  refs + `,{"id":"rs_1"},` + results,
		"call_id_as_ref":   strings.Replace(refs, "fc_123", "call_A", 1) + `,` + results,
		"prefix_as_ref":    strings.Replace(refs, "fc_123", "fc_A", 1) + `,` + results,
		"late_ref":         results + `,` + refs,
		"ref_extra_fields": strings.Replace(refs, `"fc_456"`, `"fc_456","role":"user"`, 1) + `,` + results,
		"mixed_history":    `{"role":"user","content":"different"},` + results,
	} {
		body := []byte(`{"input":[` + items + `]}`)
		got, ok := snapshot.restore(body)
		require.False(t, ok, name)
		require.Equal(t, body, got, name)
	}
}

func TestHTTPToolHistoryOnlyCompleteBoundedSnapshots(t *testing.T) {
	const msg = `{"role":"user","content":"hi"}`
	const output = `[` + historyCallA + `]`
	series := func(n int) string {
		items := make([]string, n)
		for i := range items {
			items[i] = fmt.Sprintf(`{"type":"function_call","name":"read","arguments":"{}","call_id":"call_%d"}`, i)
		}
		return `[` + strings.Join(items, ",") + `]`
	}
	input := func(n int) string { return `[` + strings.Repeat(msg+`,`, n-1) + msg + `]` }
	require.NotNil(t, buildHTTPToolSnapshot(gjson.Parse(input(1)), series(httpToolHistoryMaxCalls)))
	require.NotNil(t, buildHTTPToolSnapshot(gjson.Parse(input(httpToolHistoryItems-1)), output))
	require.NotNil(t, buildHTTPToolSnapshot(gjson.Parse(`[`+msg+`,`+historyCallB+`,`+historyOutB+`]`), output))
	text := strings.Replace(historyOutB, `"result B"`, `[{"type":"input_text","text":"result B"}]`, 1)
	require.NotNil(t, buildHTTPToolSnapshot(gjson.Parse(`[`+msg+`,`+historyCallB+`,`+text+`]`), output))
	for _, tc := range []struct{ name, input, output string }{
		{"too_many_items", input(httpToolHistoryItems), output},
		{"too_many_calls", input(1), series(httpToolHistoryMaxCalls + 1)},
		{"too_large", `"` + strings.Repeat("a", httpToolHistoryBytes) + `"`, output},
		{"incomplete", input(1), strings.Replace(output, `"id"`, `"status":"incomplete","id"`, 1)},
		{"duplicate_call", input(1), `[` + historyCallA + `,` + historyCallA + `]`},
		{"duplicate_item_id", input(1), `[` + historyCallA + `,` + strings.Replace(historyCallB, "fc_456", "fc_123", 1) + `]`},
		{"old_pending_call", `[` + historyCallB + `]`, output},
		{"old_orphan", `[` + historyOutB + `]`, output},
		{"old_image", `[` + historyCallB + `,` + strings.Replace(text, "input_text", "input_image", 1) + `]`, output},
		{"reuse_call_id", `[` + historyCallB + `,` + historyOutB + `]`, strings.Replace(output, "call_A", "call_B", 1)},
		{"external_history", `[{"type":"item_reference","id":"fc_456"}]`, output},
		{"hosted_tool", input(1), `[{"type":"web_search_call"},` + historyCallA + `]`},
		{"missing_reasoning", input(1), `[{"type":"reasoning","summary":[]},` + historyCallA + `]`},
		{"ambiguous_item", input(1), strings.Replace(output, `"id"`, `"id":"fc_other","id"`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Nil(t, buildHTTPToolSnapshot(gjson.Parse(tc.input), tc.output))
		})
	}
}

func TestHTTPToolHistoryScope(t *testing.T) {
	const base = `{"model":"m","store":true,"input":"first"}`
	groupID := int64(17)
	key := &domain.APIKey{ID: 7, UserID: 8, User: &domain.User{ID: 8}, GroupID: &groupID,
		Group: &domain.Group{ID: groupID, Platform: domain.PlatformOpenAI}}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	headers := c.Request.Header
	_, ok := httpToolHistoryScope(c, key, 8, gjson.Parse(base))
	require.False(t, ok)
	headers.Set("Session-Id", "one")
	scope, ok := httpToolHistoryScope(c, key, 8, gjson.Parse(base))
	require.True(t, ok)
	for _, body := range []string{
		`{"model":"m","input":"first"}`, `{"model":"m","store":false}`, `{"model":"m","store":"true"}`,
		`{"model":"m","store":true,"store":false}`, `{"model":"m","store":true,"background":"false"}`,
		`{"model":"m","store":true,"background":true}`, `{"model":"m","store":true,"conversation":null}`,
		`{"model":"m","store":true,"previous_response_id":""}`, `{"model":"m","store":true,"tools":[{"type":"web_search"}]}`,
	} {
		_, ok = httpToolHistoryScope(c, key, 8, gjson.Parse(body))
		require.False(t, ok, body)
	}
	for _, name := range []string{"thread-id", "session_id", CodexProjectIDHeader, "OpenAI-Project", "OpenAI-Organization"} {
		headers.Set(name, "other")
		other, valid := httpToolHistoryScope(c, key, 8, gjson.Parse(base))
		require.True(t, valid, name)
		require.NotEqual(t, scope, other, name)
		headers.Add(name, "duplicate")
		_, valid = httpToolHistoryScope(c, key, 8, gjson.Parse(base))
		require.False(t, valid, name)
		headers.Del(name)
	}
	headers.Add("session-id", "other")
	_, ok = httpToolHistoryScope(c, key, 8, gjson.Parse(base))
	require.False(t, ok)
	headers.Set("Session-Id", "one")
	key.Key = "rotated"
	rotated, ok := httpToolHistoryScope(c, key, 8, gjson.Parse(base))
	require.True(t, ok)
	require.NotEqual(t, scope, rotated)
	key.UserID++
	_, ok = httpToolHistoryScope(c, key, 8, gjson.Parse(base))
	require.False(t, ok)
}

func TestHTTPToolTurnKeepsAccountConstraints(t *testing.T) {
	a := &domain.Account{ID: 2, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "fixture", "base_url": "https://first.invalid"}}
	turn := &HTTPToolTurn{previous: &httpToolSnapshot{accountID: a.ID}}
	before := withCodexContinuationSchedulingAffinity(t.Context(), func(a *domain.Account) bool { return a.Name != "blocked" })
	ctx := turn.WithAffinity(before)
	require.True(t, codexContinuationSchedulingMatches(ctx, a))
	require.False(t, codexContinuationSchedulingMatches(ctx, &domain.Account{ID: 1}))
	require.False(t, codexContinuationSchedulingMatches(ctx, &domain.Account{ID: a.ID, Name: "blocked"}))
	owner, ok := httpToolPrincipal(a, "model")
	require.True(t, ok)
	otherModel, _ := httpToolPrincipal(a, "other")
	require.NotEqual(t, owner, otherModel)
	a.Credentials["base_url"] = "https://other.invalid"
	other, _ := httpToolPrincipal(a, "model")
	require.NotEqual(t, owner, other)
	a.Credentials["api_key"] = "rotated"
	rotated, _ := httpToolPrincipal(a, "model")
	require.NotEqual(t, other, rotated)
}

func BenchmarkHTTPToolInput(b *testing.B) {
	large := strings.Repeat("a", 4<<20)
	for _, tc := range []struct{ name, input string }{
		{"plain", `{"role":"user","content":"hello"}`},
		{"inline", historyCallA + `,` + historyOutA},
		{"large_output", historyCallA + `,` + strings.Replace(historyOutA, "result A", large, 1)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			s := &OpenAIGatewayService{}
			body := []byte(`{"model":"m","store":false,"input":[` + tc.input + `]}`)
			// 与入口一致：model、input 类型索引在归一化前已经存在。
			OpenAIRequestBodyMayHaveInputItemType(c, body, "function_call_output")
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			for b.Loop() {
				got, turn, problem := s.PrepareHTTPToolInput(c, nil, 0, body, true)
				if problem != "" || turn != nil || !sameOpenAIRequestBody(got, body) {
					b.Fatal("a self-contained request should reuse its input")
				}
			}
		})
	}
}
