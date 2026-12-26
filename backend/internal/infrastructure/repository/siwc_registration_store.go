package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/ent/setting"
)

// EnsureSIWCRegistrationValue stores candidate only when key is absent, then
// reads back the value that won the race. The unique setting key and the
// database ON CONFLICT clause make concurrent callers converge to one value.
func (r *settingRepository) EnsureSIWCRegistrationValue(ctx context.Context, key, candidate string) (string, error) {
	if r == nil || r.client == nil {
		return "", errors.New("siwc registration setting repository is unavailable")
	}
	if strings.TrimSpace(key) == "" {
		return "", errors.New("siwc registration setting key is empty")
	}
	if ctx == nil {
		return "", errors.New("siwc registration context is nil")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	if err := r.client.Setting.Create().
		SetKey(key).
		SetValue(candidate).
		SetUpdatedAt(time.Now().UTC()).
		OnConflictColumns(setting.FieldKey).
		DoNothing().
		Exec(ctx); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("ensure SIWC registration setting: %w", err)
	}

	value, err := r.GetValue(ctx, key)
	if err != nil {
		return "", fmt.Errorf("read ensured SIWC registration setting: %w", err)
	}
	return value, nil
}

var _ interface {
	EnsureSIWCRegistrationValue(context.Context, string, string) (string, error)
} = (*settingRepository)(nil)
