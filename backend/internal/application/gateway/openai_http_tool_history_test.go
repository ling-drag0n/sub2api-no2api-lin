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

func TestHTTPToolHistoryReuseWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var h httpToolHistory
		var key httpToolScope
		publish := func(scope httpToolScope, ids ...string) *httpToolSnapshot {
			slot, ok := h.begin(scope, nil)
			require.True(t, ok)
			require.NotNil(t, slot)
			calls := make(map[string]string)
			for _, id := range ids {
				calls[id] = "item_" + id
			}
			h.finish(scope, slot, &httpToolSnapshot{calls: calls})
			return h.lookup(scope)
		}

		require.NotNil(t, publish(key, "a"))
		h.invalidate(key)
		require.Nil(t, h.lookup(key))
		require.NotNil(t, publish(httpToolScope{1}, "a"), "IDs belong to one session")
		require.NotNil(t, publish(key, "b"))
		time.Sleep(httpToolHistoryTTL / 2)
		require.Nil(t, publish(key, "a", "c"), "one reused ID invalidates the whole round")
		require.Nil(t, publish(key, "c"), "the rest of an ambiguous round cannot become new IDs")
		require.NotNil(t, publish(key, "d"))
		time.Sleep(httpToolHistoryTTL / 2)
		synctest.Wait()
		require.NotNil(t, h.lookup(key), "an old timer cannot remove a newer snapshot")
		require.NotNil(t, publish(key, "b"), "an unrelated turn must not extend an old ID's deadline")
		require.Nil(t, publish(key, "a"), "repeated IDs restart their own ambiguity window")
		time.Sleep(httpToolHistoryTTL)
		synctest.Wait()
		require.Empty(t, h.slots)
		require.NotNil(t, publish(key, "a"))
	})
}

func TestHTTPToolHistoryOverlappingTurns(t *testing.T) {
	for _, latestFirst := range []bool{false, true} {
		for _, reused := range []bool{false, true} {
			t.Run(fmt.Sprintf("latestFirst=%t/reused=%t", latestFirst, reused), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					var h httpToolHistory
					var key httpToolScope
					first, _ := h.begin(key, nil)
					latest, _ := h.begin(key, nil)
					old := &httpToolSnapshot{calls: map[string]string{"old": "fc_first"}}
					id := "new"
					if reused {
						id = "old"
					}
					current := &httpToolSnapshot{calls: map[string]string{id: "fc_latest"}}
					if latestFirst {
						h.finish(key, latest, current)
						require.Nil(t, h.lookup(key), "another response can still issue the same ID")
						time.Sleep(httpToolHistoryTTL / 2)
						h.finish(key, first, old)
					} else {
						h.finish(key, first, old)
						require.Nil(t, h.lookup(key))
						h.finish(key, latest, current)
					}
					if reused {
						require.Nil(t, h.lookup(key), "neither overlapping call has an unambiguous receipt")
					} else {
						require.Same(t, current, h.lookup(key), "a late response must not supersede the latest turn")
					}
					if latestFirst {
						time.Sleep(httpToolHistoryTTL / 2)
						synctest.Wait()
						require.Nil(t, h.lookup(key), "a late response cannot extend the latest snapshot")
					}
					next, _ := h.begin(key, nil)
					h.finish(key, next, old)
					require.Nil(t, h.lookup(key), "even a superseded response can have late receipts")
				})
			})
		}
	}
}

func TestHTTPToolHistoryWindowCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var h httpToolHistory
		var key httpToolScope
		for i := 0; i < httpToolHistoryItems; i += httpToolHistoryMaxCalls {
			calls := make(map[string]string)
			for j := range httpToolHistoryMaxCalls {
				calls[fmt.Sprint(i+j)] = "fc"
			}
			slot, _ := h.begin(key, nil)
			h.finish(key, slot, &httpToolSnapshot{calls: calls})
			require.NotNil(t, h.lookup(key))
		}
		fresh := &httpToolSnapshot{calls: map[string]string{"fresh": "fc"}}
		slot, _ := h.begin(key, nil)
		h.finish(key, slot, fresh)
		require.Nil(t, h.lookup(key), "do not silently evict live IDs on overflow")
		time.Sleep(httpToolHistoryTTL / 2)
		h.invalidate(key)
		time.Sleep(httpToolHistoryTTL / 2)
		synctest.Wait()
		require.Empty(t, h.slots, "stateless turns must not prolong the window")
		slot, _ = h.begin(key, nil)
		h.finish(key, slot, fresh)
		require.Same(t, fresh, h.lookup(key))
	})
}

func TestHTTPToolHistoryRestoresOnlyExactRounds(t *testing.T) {
	const reasoning = `{"type":"reasoning","id":"rs_1","encrypted_content":"encrypted","summary":[]}`
	const refs = `{"type":"item_reference","id":"fc_123"},{"id":"fc_456"}`
	const results = historyOutB + `,` + historyOutA
	snapshot := buildHTTPToolSnapshot(gjson.Parse(`"first"`), `[`+reasoning+`,`+historyCallA+`,`+historyCallB+`]`)
	require.NotNil(t, snapshot)
	for _, items := range []string{results, refs + `,` + results, `{"id":"rs_1"},` + refs + `,` + results} {
		restored, ids := snapshot.restore([]byte(`{"input":[` + items + `],"extra":1234567890123456789}`))
		require.Equal(t, []string{"call_B", "call_A"}, ids)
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
		got, ids := snapshot.restore(body)
		require.Empty(t, ids, name)
		require.Equal(t, body, got, name)
	}
}

func TestHTTPToolSparseSSERequiresConsistentParallelItems(t *testing.T) {
	var frames httpToolSSEItems
	const created = `{"type":"response.created","response":{"id":"resp_p"}}`
	require.True(t, frames.observe("response.created", []byte(created)))
	frame := func(kind, response string, index int, item string) bool {
		event := "response.output_item." + kind
		data := fmt.Sprintf(`{"type":%q,"response_id":%q,"output_index":%d,"item":%s}`, event, response, index, item)
		return frames.observe(event, []byte(data))
	}
	require.True(t, frame("added", "resp_p", 0, historyCallA))
	require.True(t, frame("added", "resp_p", 1, historyCallB))
	require.False(t, frame("done", "resp_other", 1, historyCallB))
	require.True(t, frame("done", "resp_p", 1, historyCallB))
	require.False(t, frames.complete("resp_p", gjson.Result{}).Exists())
	require.True(t, frame("done", "resp_p", 0, historyCallA))
	want := `[` + historyCallA + `,` + historyCallB + `]`
	require.Equal(t, want, frames.complete("resp_p", gjson.Result{}).Raw)
	require.Equal(t, want, frames.complete("resp_p", gjson.Parse(want)).Raw)
	for _, bad := range []string{
		`[` + historyCallA + `]`,
		`[` + historyCallB + `,` + historyCallA + `]`,
		strings.Replace(want, `"arguments":"{}"`, `"arguments":"[]"`, 1),
		strings.Replace(want, `"arguments":"{}"`, `"arguments":"{}","extra":"`+strings.Repeat("x", httpToolHistoryBytes)+`"`, 1),
	} {
		require.False(t, frames.complete("resp_p", gjson.Parse(bad)).Exists())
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
	_, ok := httpToolSessionScope(c, key, 8, gjson.Parse(base), 1)
	require.False(t, ok)
	headers.Set("Session-Id", "one")
	scope, ok := httpToolSessionScope(c, key, 8, gjson.Parse(base), 1)
	require.True(t, ok)
	require.True(t, canStoreHTTPToolHistory(gjson.Parse(base)))
	switched, ok := httpToolSessionScope(c, key, 8, gjson.Parse(base), 2)
	require.True(t, ok)
	require.NotEqual(t, scope, switched)
	for _, body := range []string{
		`{"model":"m","input":"first"}`, `{"model":"m","store":false}`, `{"model":"m","store":"true"}`,
		`{"model":"m","store":true,"store":false}`, `{"model":"m","store":true,"background":"false"}`,
		`{"model":"m","store":true,"background":true}`, `{"model":"m","store":true,"conversation":null}`,
		`{"model":"m","store":true,"previous_response_id":""}`, `{"model":"m","store":true,"tools":[{"type":"web_search"}]}`,
	} {
		unchanged, valid := httpToolSessionScope(c, key, 8, gjson.Parse(body), 1)
		require.True(t, valid, body)
		require.Equal(t, scope, unchanged, body)
		require.False(t, canStoreHTTPToolHistory(gjson.Parse(body)), body)
	}
	for _, name := range []string{"thread-id", "session_id", CodexProjectIDHeader, "OpenAI-Project", "OpenAI-Organization"} {
		headers.Set(name, "other")
		other, valid := httpToolSessionScope(c, key, 8, gjson.Parse(base), 1)
		require.True(t, valid, name)
		require.NotEqual(t, scope, other, name)
		headers.Add(name, "duplicate")
		_, valid = httpToolSessionScope(c, key, 8, gjson.Parse(base), 1)
		require.False(t, valid, name)
		headers.Del(name)
	}
	headers.Add("session-id", "other")
	_, ok = httpToolSessionScope(c, key, 8, gjson.Parse(base), 1)
	require.False(t, ok)
	headers.Set("Session-Id", "one")
	key.Key = "rotated"
	rotated, ok := httpToolSessionScope(c, key, 8, gjson.Parse(base), 1)
	require.True(t, ok)
	require.NotEqual(t, scope, rotated)
	key.UserID++
	_, ok = httpToolSessionScope(c, key, 8, gjson.Parse(base), 1)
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
	body := []byte(`{"model":"model"}`)
	owner, ok := httpToolPrincipal(nil, a, body)
	require.True(t, ok)
	otherModel, _ := httpToolPrincipal(nil, a, []byte(`{"model":"other"}`))
	require.NotEqual(t, owner, otherModel)
	a.Credentials["base_url"] = "https://other.invalid"
	other, _ := httpToolPrincipal(nil, a, body)
	require.NotEqual(t, owner, other)
	a.Credentials["api_key"] = "rotated"
	rotated, _ := httpToolPrincipal(nil, a, body)
	require.NotEqual(t, other, rotated)
	a.Extra = map[string]any{domain.FeatureKeyOpenAIForceImageAPI: true}
	_, eligible := httpToolPrincipal(nil, a, []byte(`{"model":"gpt-image-1"}`))
	require.False(t, eligible)
	_, eligible = httpToolPrincipal(nil, a, []byte(`{"model":"deepseek-chat","input":[{"type":"additional_tools","tools":[{}]}]}`))
	require.False(t, eligible)
}

func TestHTTPToolPrincipalRejectsSIWCWithStaleCodexContinuation(t *testing.T) {
	a := &domain.Account{
		ID:       2,
		Platform: domain.PlatformOpenAI,
		Type:     domain.AccountTypeOAuth,
		Credentials: map[string]any{
			"auth_mode":          domain.OpenAIAuthModeSIWC,
			"chatgpt_account_id": "acct-siwc",
		},
		Extra: map[string]any{domain.CodexPrewarmContinuationExtraKey: true},
	}

	_, eligible := httpToolPrincipal(nil, a, []byte(`{"model":"gpt-5.4","input":"hello"}`))
	require.False(t, eligible)
}

func BenchmarkHTTPToolInput(b *testing.B) {
	large := strings.Repeat("a", 4<<20)
	for _, tc := range []struct{ name, input string }{
		{"plain", `{"role":"user","content":"hello"}`},
		{"inline", historyCallA + `,` + historyOutA},
		{"large_output", historyCallA + `,` + strings.Replace(historyOutA, "result A", large, 1)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			body := []byte(`{"model":"m","store":false,"input":[` + tc.input + `]}`)
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			for b.Loop() {
				got, _, problem := prepareInlineHTTPToolInput(body)
				if problem != "" || !sameOpenAIRequestBody(got, body) {
					b.Fatal("a self-contained request should reuse its input")
				}
			}
		})
	}
}
