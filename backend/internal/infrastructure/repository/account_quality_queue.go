package repository

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	appaccounts "github.com/DR-lin-eng/sub2api-no2api/internal/application/accounts"
	"github.com/redis/go-redis/v9"
)

const qualityProbeDueKey = "account-quality:due"

type qualityProbeQueue struct {
	rdb *redis.Client
}

func NewQualityProbeQueue(rdb *redis.Client) appaccounts.QualityProbeQueue {
	return &qualityProbeQueue{rdb: rdb}
}

func (q *qualityProbeQueue) Schedule(ctx context.Context, items []appaccounts.QualityProbeDue) error {
	if len(items) == 0 {
		return nil
	}
	members := make([]redis.Z, len(items))
	for i, item := range items {
		members[i] = redis.Z{Member: item.AccountID, Score: float64(item.DueAt.UnixMicro())}
	}
	save := func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		return q.rdb.ZAdd(ctx, qualityProbeDueKey, members...).Err()
	}
	tx := dbent.TxFromContext(ctx)
	if tx == nil {
		return save(ctx)
	}
	// 导入事务成功后才能让 Worker 读取账号和分组。入队失败由定时全量巡检兜底。
	tx.OnCommit(func(next dbent.Committer) dbent.Committer {
		return dbent.CommitFunc(func(ctx context.Context, tx *dbent.Tx) error {
			if err := next.Commit(ctx, tx); err != nil {
				return err
			}
			if err := save(context.WithoutCancel(ctx)); err != nil {
				slog.Warn("quality_probe_enqueue_after_commit_failed", "count", len(members), "error", err)
			}
			return nil
		})
	})
	return nil
}

func (q *qualityProbeQueue) Due(ctx context.Context, now time.Time, limit int) ([]appaccounts.QualityProbeDue, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := q.rdb.ZRangeByScoreWithScores(ctx, qualityProbeDueKey, &redis.ZRangeBy{
		Min: "-inf", Max: strconv.FormatInt(now.UnixMicro(), 10), Count: int64(limit),
	}).Result()
	if err != nil {
		return nil, err
	}
	due := make([]appaccounts.QualityProbeDue, len(rows))
	for i, row := range rows {
		member, ok := row.Member.(string)
		if !ok {
			return nil, fmt.Errorf("quality probe queue: expected string member, got %T", row.Member)
		}
		id, err := strconv.ParseInt(member, 10, 64)
		if err != nil {
			return nil, err
		}
		due[i] = appaccounts.QualityProbeDue{AccountID: id, DueAt: time.UnixMicro(int64(row.Score)).UTC()}
	}
	return due, nil
}

// 只确认本次读到的排期；在途账号已重新排期时保留新任务。
var ackQualityProbes = redis.NewScript(`
for i = 1, #ARGV, 2 do
    if tonumber(redis.call('ZSCORE', KEYS[1], ARGV[i])) == tonumber(ARGV[i+1]) then
        redis.call('ZREM', KEYS[1], ARGV[i])
    end
end
return 1
`)

func (q *qualityProbeQueue) Ack(ctx context.Context, items []appaccounts.QualityProbeDue) error {
	if len(items) == 0 {
		return nil
	}
	args := make([]any, 0, len(items)*2)
	for _, item := range items {
		args = append(args, item.AccountID, item.DueAt.UnixMicro())
	}
	return ackQualityProbes.Run(ctx, q.rdb, []string{qualityProbeDueKey}, args...).Err()
}
