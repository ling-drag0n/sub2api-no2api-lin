package accounts

import (
	"context"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
)

func SetAccountSchedulableManually(ctx context.Context, repo ports.AccountRepository, id int64, schedulable bool) error {
	source := ""
	if !schedulable {
		source = domain.AccountAutoEnableSourceManual
	}
	return gatewayprotocol.SetAccountSchedulableWithReasonAndAutoEnable(ctx, repo, id, schedulable, "", source, nil)
}
