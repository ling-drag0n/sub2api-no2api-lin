//go:build integration

package repository

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	appadmin "github.com/DR-lin-eng/sub2api-no2api/internal/application/admin"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

// 不只验证 proxy_id：预热旧的调度快照和 HTTP/WS 连接，等生产 outbox 消费后再发请求，
// 根据实际收包的本地监听器判断出口。整个用例不连接公网或真实代理。
func TestAccountProxyBalanceRefreshesCachedHTTPAndWSRoutes(t *testing.T) {
	for _, engine := range []string{domain.SchedulerEngineLegacy, domain.SchedulerEngineV2} {
		t.Run(engine, func(t *testing.T) {
			checkProxyBalanceCachedRoutes(t, engine)
		})
	}
}

func checkProxyBalanceCachedRoutes(t *testing.T, engine string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	listen := func(name string) *httptest.Server {
		srv := newLocalTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if (name != "direct") != r.URL.IsAbs() {
				http.Error(w, "unexpected request target", http.StatusBadRequest)
				return
			}
			if name == "replacement" {
				auth := &http.Request{Header: make(http.Header)}
				auth.Header.Set("Authorization", r.Header.Get("Proxy-Authorization"))
				user, password, ok := auth.BasicAuth()
				if !ok || user != "local" || (password != "first" && password != "rotated") {
					http.Error(w, "unexpected proxy identity", http.StatusProxyAuthRequired)
					return
				}
				// 以实际收到的认证信息识别同地址的两次握手，不回显凭据。
				if password == "rotated" {
					w.Header().Set("X-Test-Exit", "replacement-v2")
				} else {
					w.Header().Set("X-Test-Exit", "replacement-v1")
				}
			} else {
				w.Header().Set("X-Test-Exit", name)
			}
			if r.URL.Path == "/ws" {
				conn, err := coderws.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer conn.CloseNow()
				// 保持旧连接可复用，以检查更换出口时是否真的重新握手。
				<-conn.CloseRead(r.Context()).Done()
				return
			}
			_, _ = io.WriteString(w, w.Header().Get("X-Test-Exit"))
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	origin := listen("direct")
	repo, accountID, first := seedCommittedProxyBalance(t, ctx)
	_, untouched, second := seedCommittedProxyBalance(t, ctx)
	for id, name := range map[int64]string{first: "first", second: "second"} {
		addr := listen(name).Listener.Addr().(*net.TCPAddr)
		_, err := integrationDB.ExecContext(ctx, `UPDATE proxies SET host=$1, port=$2 WHERE id=$3`, addr.IP.String(), addr.Port, id)
		require.NoError(t, err)
	}
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Security.URLAllowlist.AllowPrivateHosts = true
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.Scheduling.OutboxPollIntervalSeconds = 1
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
	cache := NewSchedulerCache(testRedis(t))
	accounts := NewAccountRepository(testEntClient(t), integrationDB, cache)
	outbox := NewSchedulerOutboxRepository(integrationDB)
	initial, err := outbox.MaxID(ctx)
	require.NoError(t, err)
	require.NoError(t, cache.SetOutboxWatermark(ctx, initial))
	for _, id := range []int64{accountID, untouched} {
		account, err := accounts.GetByID(ctx, id)
		require.NoError(t, err)
		require.NoError(t, cache.SetAccount(ctx, account))
	}
	groups := NewGroupRepository(testEntClient(t), integrationDB)
	snapshots := scheduler.NewSchedulerSnapshotService(cache, outbox, accounts, groups, cfg)
	if engine == domain.SchedulerEngineV2 {
		state := domain.SchedulerEngineState{
			Engine:         engine,
			Status:         domain.SchedulerEngineStatusBuilding,
			CandidateLimit: domain.DefaultSchedulerCandidateFetchLimit,
			ScanLimit:      domain.DefaultSchedulerCandidateScanLimit,
		}
		require.NoError(t, cache.(ports.SchedulerV2Cache).SetSchedulerEngineState(ctx, state))
		snapshots.ConfigureSchedulerEngineState(state)
	}
	snapshots.Start()
	t.Cleanup(snapshots.Stop)
	if engine == domain.SchedulerEngineV2 {
		// 等候启动建索引完成，防止启动重建代替 outbox 刷新而产生假阳性。
		require.Eventually(t, func() bool {
			state := snapshots.SchedulerEngineState(ctx)
			return state.Engine == engine && state.Status == domain.SchedulerEngineStatusActive
		}, 8*time.Second, 50*time.Millisecond)
	}
	upstream := NewHTTPUpstream(cfg, nil).(ports.RoutedHTTPUpstream)
	pool := openaiws.NewOpenAIWSConnPool(cfg)
	t.Cleanup(pool.Close)
	checkRoute := func(id int64, expected string, reused bool) {
		t.Helper()
		require.Equal(t, engine, snapshots.SchedulerEngineState(ctx).Engine)
		cached, err := cache.GetAccount(ctx, id)
		require.NoError(t, err)
		require.NotNil(t, cached, "不能由数据库兜底掩盖 Redis 账号快照缺失")
		account, err := snapshots.GetAccount(ctx, id)
		require.NoError(t, err)
		require.NotNil(t, account)
		require.Equal(t, cached.EgressRoute().CacheKey(), account.EgressRoute().CacheKey())
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin.URL+"/probe", nil)
		require.NoError(t, err)
		resp, err := upstream.DoRoute(req, account.EgressRoute(), id, 1)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, expected, string(body))
		lease, err := pool.Acquire(ctx, openaiws.OpenAIWSAcquireRequest{
			Account:     account,
			WSURL:       "ws" + strings.TrimPrefix(origin.URL, "http") + "/ws",
			Headers:     http.Header{"Authorization": {"Bearer local-test"}},
			EgressRoute: account.EgressRoute(),
		})
		require.NoError(t, err)
		defer lease.Release()
		require.Equal(t, expected, lease.HandshakeHeader("X-Test-Exit"))
		require.Equal(t, reused, lease.Reused())
	}
	waitForRefresh := func() {
		t.Helper()
		target, err := outbox.MaxID(ctx)
		require.NoError(t, err)
		require.Greater(t, target, initial, "变更出口后，未开启计费探测的绑定账号同样需要刷新调度快照")
		require.Eventually(t, func() bool {
			current, err := cache.GetOutboxWatermark(ctx)
			return err == nil && current >= target
		}, 6*time.Second, 50*time.Millisecond)
		initial = target
	}
	checkRoute(accountID, "direct", false)
	checkRoute(untouched, "direct", false)
	svc := appadmin.NewAccountProxyBalanceService(repo, cfg)
	for _, step := range []struct {
		mode, before, after string
		proxyID             int64
	}{
		{"unbound", "direct", "first", first},
		{"rebalance", "first", "second", second},
	} {
		input := appadmin.ProxyBalanceInput{AccountIDs: []int64{accountID}, ProxyIDs: []int64{step.proxyID}, Mode: step.mode}
		p, err := svc.Preview(ctx, input)
		require.NoError(t, err)
		checkRoute(accountID, step.before, true)
		changed, err := svc.Apply(ctx, input, p.PlanToken)
		require.NoError(t, err)
		require.Equal(t, 1, changed)
		waitForRefresh()
		checkRoute(accountID, step.after, false)
		checkRoute(untouched, "direct", true)
	}

	// 已均分的 OAuth 账号没有计费探测快照。原代理 ID 不变时，改地址和只换密码也要换出口。
	node, err := repo.GetByID(ctx, second)
	require.NoError(t, err)
	node.Name = "renamed-only"
	require.NoError(t, repo.Update(ctx, node))
	last, err := outbox.MaxID(ctx)
	require.NoError(t, err)
	require.Equal(t, initial, last)
	addr := listen("replacement").Listener.Addr().(*net.TCPAddr)
	node.Host, node.Port = addr.IP.String(), addr.Port
	node.Username, node.Password = "local", "first"
	require.NoError(t, repo.Update(ctx, node))
	waitForRefresh()
	checkRoute(accountID, "replacement-v1", false)
	node.Password = "rotated"
	require.NoError(t, repo.Update(ctx, node))
	waitForRefresh()
	checkRoute(accountID, "replacement-v2", false)
	checkRoute(untouched, "direct", true)
}
