//go:build unit

package repository

import (
	"errors"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	appaccounts "github.com/DR-lin-eng/sub2api-no2api/internal/application/accounts"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func newQualityProbeRedis(t *testing.T) *redis.Client {
	t.Helper()
	rdb := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}

func TestQualityProbeQueueKeepsOneScheduleUntilAcknowledged(t *testing.T) {
	ctx := t.Context()
	rdb := newQualityProbeRedis(t)
	queue := NewQualityProbeQueue(rdb)
	now := time.UnixMicro(1_800_000_000_123_456).UTC()
	first := appaccounts.QualityProbeDue{AccountID: 9_007_199_254_740_993, DueAt: now.Add(-time.Microsecond)}
	second := appaccounts.QualityProbeDue{AccountID: 7, DueAt: now}
	later := appaccounts.QualityProbeDue{AccountID: 8, DueAt: now.Add(time.Microsecond)}
	require.NoError(t, queue.Schedule(ctx, []appaccounts.QualityProbeDue{later, second, first, second}))
	got, err := queue.Due(ctx, now, 1)
	require.NoError(t, err)
	require.Equal(t, []appaccounts.QualityProbeDue{first}, got)

	// 另一个 Worker 接手时，未完成的任务仍在，尚未到期的任务不可见。
	worker := NewQualityProbeQueue(rdb)
	due, err := worker.Due(ctx, now, 10)
	require.NoError(t, err)
	require.Equal(t, []appaccounts.QualityProbeDue{first, second}, due)
	second.DueAt = now.Add(2 * time.Microsecond)
	require.NoError(t, queue.Schedule(ctx, []appaccounts.QualityProbeDue{second}))
	require.NoError(t, worker.Ack(ctx, due))
	require.NoError(t, worker.Ack(ctx, due))
	got, err = worker.Due(ctx, second.DueAt, 10)
	require.NoError(t, err)
	require.Equal(t, []appaccounts.QualityProbeDue{later, second}, got)
	require.NoError(t, worker.Ack(ctx, got))
	got, err = worker.Due(ctx, second.DueAt, 10)
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestQualityProbeQueueSchedulesOnlyAfterSuccessfulCommit(t *testing.T) {
	for _, outcome := range []string{"commit", "rollback", "commit failed", "redis unavailable"} {
		t.Run(outcome, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
			t.Cleanup(func() { _ = client.Close() })
			mock.ExpectBegin()
			tx, err := client.Tx(t.Context())
			require.NoError(t, err)
			rdb := newQualityProbeRedis(t)
			queue := NewQualityProbeQueue(rdb)
			items := []appaccounts.QualityProbeDue{{AccountID: 7, DueAt: time.Now().UTC().Truncate(time.Microsecond)}}
			require.NoError(t, queue.Schedule(dbent.NewTxContext(t.Context(), tx), items))
			due, err := queue.Due(t.Context(), items[0].DueAt, 1)
			require.NoError(t, err)
			require.Empty(t, due)
			switch outcome {
			case "rollback":
				mock.ExpectRollback()
				require.NoError(t, tx.Rollback())
			case "commit failed":
				fail := errors.New("commit failed")
				mock.ExpectCommit().WillReturnError(fail)
				require.ErrorIs(t, tx.Commit(), fail)
			case "redis unavailable":
				require.NoError(t, rdb.Close())
				mock.ExpectCommit()
				require.NoError(t, tx.Commit())
				require.Error(t, queue.Schedule(t.Context(), items))
			default:
				mock.ExpectCommit()
				require.NoError(t, tx.Commit())
			}
			require.NoError(t, mock.ExpectationsWereMet())
			if outcome == "redis unavailable" {
				return
			}
			due, err = queue.Due(t.Context(), items[0].DueAt, 1)
			require.NoError(t, err)
			if outcome == "commit" {
				require.Equal(t, items, due)
			} else {
				require.Empty(t, due)
			}
		})
	}
}

func TestQualityProbeQueueEmptyBatchesDoNotCallRedis(t *testing.T) {
	rdb := newQualityProbeRedis(t)
	require.NoError(t, rdb.Close())
	queue := NewQualityProbeQueue(rdb)
	require.NoError(t, queue.Schedule(t.Context(), nil))
	require.NoError(t, queue.Ack(t.Context(), nil))
	due, err := queue.Due(t.Context(), time.Now(), 0)
	require.NoError(t, err)
	require.Empty(t, due)
}
