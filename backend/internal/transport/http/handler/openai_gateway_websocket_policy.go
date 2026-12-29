package handler

import (
	"context"
	"errors"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/routing"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

// advanceOpenAIWSCyberBlockState permits only the in-flight failover attempt;
// once that logical turn finishes the connection rejects subsequent turns.
func advanceOpenAIWSCyberBlockState(blocked, pending, marked bool, turnErr error) (bool, bool) {
	var failoverErr *domain.UpstreamFailoverError
	isFailover := errors.As(turnErr, &failoverErr)
	if blocked {
		return true, false
	}
	if marked {
		if isFailover {
			return false, true
		}
		return true, false
	}
	if pending && !isFailover {
		return true, false
	}
	return blocked, pending
}

// compositeWSModelSwitchAllowed reports whether a later turn may switch a
// composite connection to model. The target platform and account are chosen per
// connection, so only a model routed to the same platform without a rewrite can
// continue; anything else must reconnect and resolve its route again.
func (h *OpenAIGatewayHandler) compositeWSModelSwitchAllowed(ctx context.Context, apiKey *domain.APIKey, model string) bool {
	if apiKey == nil || apiKey.Group == nil || apiKey.Group.Platform != domain.PlatformComposite {
		return true
	}
	target, ok := routing.ResolvedTargetPlatformFromContext(ctx)
	if !ok {
		return false
	}
	decision, err := h.compositeResolver.Resolve(ctx, apiKey.Group.ID, model, routing.CompositeRouteEndpointResponses)
	return err == nil && decision.Matched && decision.TargetPlatform == target && strings.TrimSpace(decision.UpstreamModel) == model
}
