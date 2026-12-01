package scheduler

import (
	"context"
	"time"
)

type AttentionTimeoutSweeper interface {
	TimeoutExpired(context.Context, int32) (int, error)
}

// AttentionTimeoutJob settles open HITL requests past their deadline: it wakes
// the asking agent to decide for itself and, when configured, notifies the
// escalation target. Each batch is transactionally claimed, so a second server
// passing over the same rows is harmless.
func AttentionTimeoutJob(sweeper AttentionTimeoutSweeper) JobSpec {
	return JobSpec{
		Name: "attention_timeout_sweep", Cadence: time.Minute, CatchUpMode: CatchUpLatestOnly, CatchUpWindow: time.Hour,
		RunTimeout: 30 * time.Second, StaleTimeout: time.Minute, HeartbeatInterval: 10 * time.Second,
		AllowStaleReentry: true, MaxAttempts: 1, Scopes: StaticScopes(ScopeGlobal),
		Handler: func(ctx context.Context, _ HandlerInput) (HandlerResult, error) {
			settled, err := sweeper.TimeoutExpired(ctx, 50)
			return HandlerResult{RowsAffected: int64(settled)}, err
		},
	}
}
