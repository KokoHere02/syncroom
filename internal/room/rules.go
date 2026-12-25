package room

import (
	"context"

	"syncroom/internal/platformconfig"
	"syncroom/internal/room/roomdb"
)

func loadPlatformLimits(ctx context.Context, q *roomdb.Queries) (platformconfig.Rules, error) {
	raw, err := q.PlatformRules(ctx, platformconfig.RulesName)
	if err != nil {
		return platformconfig.Rules{}, err
	}
	return platformconfig.DecodeRules(raw)
}
