package usagestats

import (
	"sync"
	"time"
)

const accountTransportMaxObservations = 65_536

// AccountTransportStats contains process-local upstream transport observations
// for one account. It deliberately has no request or credential data.
type AccountTransportStats struct {
	HTTPResponses int64 `json:"http_responses"`
	HTTPErrors    int64 `json:"http_errors"`
	WSTurns       int64 `json:"ws_turns"`
	WSDisconnects int64 `json:"ws_disconnects"`
}

type transportObservationKind uint8

const (
	httpSuccess transportObservationKind = iota
	httpError
	wsTurn
	wsDisconnect
)

type transportObservation struct {
	accountID int64
	unixNano  int64
	kind      transportObservationKind
	next      *transportObservation
}

type transportSeries struct {
	first, last *transportObservation
}

// 全进程共享固定环，不为冷账号预分配一整天的桶。每个账号只串联自身的事件，
// 覆盖时旧槽一定是对应链表的头部；写入 O(1)，遍历全账号只需访问一次各自的样本。
var accountTransportState = struct {
	sync.RWMutex
	accounts map[int64]transportSeries
	ring     [accountTransportMaxObservations]transportObservation
	next     int
}{
	accounts: make(map[int64]transportSeries),
}

func recordTransportObservation(accountID int64, kind transportObservationKind, at time.Time) {
	if accountID <= 0 {
		return
	}
	state := &accountTransportState
	state.Lock()
	defer state.Unlock()
	slot := &state.ring[state.next]
	state.next = (state.next + 1) % len(state.ring)
	if slot.accountID != 0 {
		if slot.next == nil {
			delete(state.accounts, slot.accountID)
		} else {
			old := state.accounts[slot.accountID]
			old.first = slot.next
			state.accounts[slot.accountID] = old
		}
	}
	*slot = transportObservation{accountID: accountID, unixNano: at.UnixNano(), kind: kind}
	series := state.accounts[accountID]
	if series.last == nil {
		series.first = slot
	} else {
		series.last.next = slot
	}
	series.last = slot
	state.accounts[accountID] = series
}

// RecordAccountTransportHTTP records one upstream HTTP response header.
func RecordAccountTransportHTTP(accountID int64, statusCode int, now time.Time) {
	if statusCode < 200 || statusCode > 599 || statusCode == 413 {
		return
	}
	kind := httpSuccess
	if statusCode >= 400 {
		kind = httpError
	}
	recordTransportObservation(accountID, kind, now)
}

// 同一业务轮次只录一条，断连及其分母始终同时进入或离开窗口。
func RecordAccountTransportWSResult(accountID int64, disconnected bool, now time.Time) {
	kind := wsTurn
	if disconnected {
		kind = wsDisconnect
	}
	recordTransportObservation(accountID, kind, now)
}

// SnapshotAccountTransport 保持旧接口包含当前时刻、不包含恰满一小时的观测。
func SnapshotAccountTransport(accountID int64, now time.Time) AccountTransportStats {
	end := now.Add(time.Nanosecond)
	return SnapshotAccountTransportSince(accountID, end.Add(-time.Hour), end)
}

// SnapshotAccountTransportSince 按 [start,end) 统计，与用量 SQL 一致。只使用
// 最近 24 小时内仍在环中的样本；容量淘汰和进程重启均会减少可用样本。
func SnapshotAccountTransportSince(accountID int64, start, end time.Time) AccountTransportStats {
	if accountID <= 0 || !start.Before(end) {
		return AccountTransportStats{}
	}
	lower := max(start.UnixNano(), end.Add(-24*time.Hour).UnixNano())
	upper := end.UnixNano()
	state := &accountTransportState
	state.RLock()
	defer state.RUnlock()
	var total AccountTransportStats
	for sample := state.accounts[accountID].first; sample != nil; sample = sample.next {
		// HTTP 错误可能读完正文后才分类，写入顺序不保证等于收到响应头的顺序。
		if sample.unixNano < lower || sample.unixNano >= upper {
			continue
		}
		switch sample.kind {
		case httpError:
			total.HTTPErrors++
			fallthrough
		case httpSuccess:
			total.HTTPResponses++
		case wsDisconnect:
			total.WSDisconnects++
			fallthrough
		case wsTurn:
			total.WSTurns++
		}
	}
	return total
}
